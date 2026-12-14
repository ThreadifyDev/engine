package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

// BacktestRefFilter matches a thread ref key/value pair.
type BacktestRefFilter struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// BacktestThreadSelector filters historical threads for stateless rulebook backtesting.
type BacktestThreadSelector struct {
	Rulebook string              `json:"rulebook,omitempty"`
	Refs     []BacktestRefFilter `json:"refs,omitempty"`
	Step     string              `json:"step,omitempty"`
	Tag      string              `json:"tag,omitempty"`
	Status   string              `json:"status,omitempty"`
	Since    *time.Time          `json:"since,omitempty"`
	Until    *time.Time          `json:"until,omitempty"`
	Limit    int                 `json:"limit,omitempty"`
}

// BacktestThreadData pairs a historical thread with its ordered recorded steps
// and any recorded profile-backed `before` decisions.
type BacktestThreadData struct {
	Thread           *domain.Thread
	Steps            []rulebook.Step
	ProfileDecisions []domain.ProfileDecisionRecord
}

// BacktestRepository reads historical threads and recorded steps from PostgreSQL
// for stateless `rule test` evaluation.
type BacktestRepository struct {
	pool *pgxpool.Pool
}

// NewBacktestRepository creates a BacktestRepository backed by pool.
func NewBacktestRepository(pool *pgxpool.Pool) *BacktestRepository {
	return &BacktestRepository{pool: pool}
}

func clampBacktestLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 500 {
		return 500
	}
	return limit
}

func buildBacktestThreadFilter(ctx context.Context, companyID string, sel BacktestThreadSelector) *threadQueryBuilder {
	b := newThreadQueryBuilder("t.company_id = $1", companyID)
	b.addTeamScope(ctx)
	if sel.Rulebook != "" {
		b.addOptionalFilter("t.rulebook_name = $%d", &sel.Rulebook)
	}
	if sel.Status != "" {
		b.addOptionalFilter("t.status = $%d", &sel.Status)
	}
	if sel.Since != nil {
		b.where += fmt.Sprintf(" AND t.created_at >= $%d", b.argIdx)
		b.args = append(b.args, *sel.Since)
		b.argIdx++
	}
	if sel.Until != nil {
		b.where += fmt.Sprintf(" AND t.created_at <= $%d", b.argIdx)
		b.args = append(b.args, *sel.Until)
		b.argIdx++
	}
	if sel.Tag != "" {
		b.addOptionalTagsFilter([]string{sel.Tag})
	}
	addBacktestRefFilters(b, sel.Refs)
	if sel.Step != "" {
		b.where += fmt.Sprintf(
			" AND EXISTS (SELECT 1 FROM thread_activities ta WHERE ta.thread_id = t.id AND ta.activity_type = 'step_recorded' AND ta.payload->>'step_name' = $%d)",
			b.argIdx,
		)
		b.args = append(b.args, sel.Step)
		b.argIdx++
	}
	return b
}

func addBacktestRefFilters(b *threadQueryBuilder, refs []BacktestRefFilter) {
	for _, ref := range refs {
		if ref.Key == "" || ref.Value == "" {
			continue
		}
		b.where += fmt.Sprintf(
			" AND EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_key = $%d AND tr.ref_value = $%d)",
			b.argIdx, b.argIdx+1,
		)
		b.args = append(b.args, ref.Key, ref.Value)
		b.argIdx += 2
	}
}

type encodedStepActivity struct {
	Actor      string          `json:"actor"`
	Service    string          `json:"service"`
	Payload    json.RawMessage `json:"payload"`
	RecordedAt *time.Time      `json:"recorded_at"`
}

// QueryThreads selects historical threads matching sel and loads their tags, refs,
// and recorded steps (oldest first) in a single bounded SQL query.
func (r *BacktestRepository) QueryThreads(ctx context.Context, companyID string, sel BacktestThreadSelector) ([]BacktestThreadData, error) {
	limit := clampBacktestLimit(sel.Limit)
	b := buildBacktestThreadFilter(ctx, companyID, sel)

	args := append(b.args, limit)
	query := fmt.Sprintf(`
		WITH page AS (
			SELECT `+threadSelectCols+`
			FROM threads t
			WHERE %s
			ORDER BY t.created_at DESC
			LIMIT $%d
		)
		SELECT p.id, p.label, p.rulebook_id, p.rulebook_name, p.rulebook_version,
		       p.owner_id, p.company_id, p.status, p.error, p.last_hash, p.integrity_seal,
		       p.created_at, p.updated_at, p.completed_at, p.tags,
		       COALESCE((
		           SELECT jsonb_object_agg(tr.ref_key, tr.ref_value)
		           FROM thread_refs tr
		           WHERE tr.thread_id = p.id
		       ), '{}'::jsonb) AS refs_json,
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'actor', COALESCE(ta.actor, ''),
		               'service', COALESCE(ta.actor_service, ''),
		               'payload', ta.payload,
		               'recorded_at', (ta.recorded_at AT TIME ZONE 'UTC')
		           ) ORDER BY ta.recorded_at ASC)
		           FROM thread_activities ta
		           WHERE ta.thread_id = p.id AND ta.activity_type = 'step_recorded'
		       ), '[]'::jsonb) AS steps_json,
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'seq', d.seq, 'threadId', d.thread_id, 'invocationId', d.invocation_id,
		               'stepName', d.step_name, 'actor', d.actor, 'decision', d.decision,
		               'rulebookName', d.rulebook_name, 'rulebookVersion', d.rulebook_version,
		               'memberVersions', d.member_versions, 'asOf', d.as_of, 'stepCount', d.step_count,
		               'stepContext', d.step_context, 'profileTeamIds', d.profile_team_ids,
		               'inputs', d.inputs, 'verdicts', d.verdicts, 'message', d.message
		           ) ORDER BY d.seq ASC)
		           FROM thread_profile_decisions d WHERE d.thread_id = p.id
		       ), '[]'::jsonb) AS profile_decisions_json
		FROM page p
		ORDER BY p.created_at DESC`,
		b.where, b.argIdx,
	)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query backtest threads: %w", err)
	}
	defer rows.Close()

	var out []BacktestThreadData
	for rows.Next() {
		item, err := scanBacktestThreadRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backtest threads: %w", err)
	}
	return out, nil
}

func scanBacktestThreadRow(rows pgx.Rows) (BacktestThreadData, error) {
	var thread domain.Thread
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var rulebookID, rulebookName *string
	var rulebookVersion *int
	var ownerID, lastHash sql.NullString
	var status, errorMsg, label *string
	var integritySeal []byte
	var tags []string
	var refsRaw, stepsRaw, decisionsRaw []byte

	if err := rows.Scan(
		&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
		&ownerID, &thread.CompanyID, &status, &errorMsg, &lastHash, &integritySeal,
		&createdAt, &updatedAt, &completedAt, &tags, &refsRaw, &stepsRaw, &decisionsRaw,
	); err != nil {
		return BacktestThreadData{}, fmt.Errorf("scan backtest thread: %w", err)
	}

	populateBacktestThreadFields(&thread, backtestThreadScanFields{
		label: label, rulebookID: rulebookID, rulebookName: rulebookName, rulebookVersion: rulebookVersion,
		ownerID: ownerID.String, status: status, errorMsg: errorMsg, lastHash: lastHash.String,
		integritySeal: integritySeal, createdAt: createdAt, completedAt: completedAt, tags: tags, refsRaw: refsRaw,
	})
	return BacktestThreadData{
		Thread:           &thread,
		Steps:            decodeBacktestSteps(stepsRaw),
		ProfileDecisions: decodeBacktestProfileDecisions(decisionsRaw),
	}, nil
}

type backtestThreadScanFields struct {
	label           *string
	rulebookID      *string
	rulebookName    *string
	rulebookVersion *int
	ownerID         string
	status          *string
	errorMsg        *string
	lastHash        string
	integritySeal   []byte
	createdAt       time.Time
	completedAt     *time.Time
	tags            []string
	refsRaw         []byte
}

func populateBacktestThreadFields(thread *domain.Thread, f backtestThreadScanFields) {
	thread.Tags = f.tags
	thread.OwnerID = f.ownerID
	thread.LastHash = f.lastHash
	thread.IntegritySeal = f.integritySeal
	thread.RulebookID = f.rulebookID
	thread.RulebookVersion = f.rulebookVersion
	thread.StartedAt = f.createdAt
	thread.CompletedAt = f.completedAt
	if f.label != nil {
		thread.Label = *f.label
	}
	if f.rulebookName != nil {
		thread.RulebookName = *f.rulebookName
	}
	if f.status != nil {
		thread.Status = domain.NormalizeThreadStatus(*f.status)
	} else {
		thread.Status = domain.ThreadStatusActive
	}
	if f.errorMsg != nil {
		thread.Error = *f.errorMsg
	}
	thread.Refs = make(map[string]string)
	if len(f.refsRaw) > 0 {
		_ = json.Unmarshal(f.refsRaw, &thread.Refs)
	}
}

func decodeBacktestSteps(stepsRaw []byte) []rulebook.Step {
	if len(stepsRaw) == 0 {
		return nil
	}
	var rawActs []encodedStepActivity
	_ = json.Unmarshal(stepsRaw, &rawActs)
	var steps []rulebook.Step
	retryCounts := make(map[string]int)
	for _, act := range rawActs {
		if step, ok := buildBacktestStep(act.Actor, act.Service, act.RecordedAt, parseStepPayload(act.Payload), retryCounts); ok {
			steps = append(steps, step)
		}
	}
	return steps
}

func decodeBacktestProfileDecisions(raw []byte) []domain.ProfileDecisionRecord {
	if len(raw) == 0 {
		return nil
	}
	var out []domain.ProfileDecisionRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	for i := range out {
		out[i].AsOf = out[i].AsOf.UTC()
	}
	return out
}

func parseStepPayload(raw []byte) map[string]any {
	var data map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &data)
	}
	if data == nil {
		return map[string]any{}
	}
	return data
}

func buildBacktestStep(actor, service string, recordedAt *time.Time, data map[string]any, retryCounts map[string]int) (rulebook.Step, bool) {
	stepName := stringField(data, "step_name")
	if stepName == "" {
		return rulebook.Step{}, false
	}
	st := firstNonEmpty(stringField(data, "status"), "success")
	actorVal := firstNonEmpty(actor, stringField(data, "actor"))
	serviceVal := firstNonEmpty(service, stringField(data, "actorService"))
	at := stringField(data, "timestamp")
	if at == "" && recordedAt != nil {
		at = recordedAt.UTC().Format(time.RFC3339Nano)
	}
	retries := retryCounts[stepName]
	if st != "success" {
		retryCounts[stepName] = retries + 1
	}
	return rulebook.Step{
		Name:    stepName,
		Status:  st,
		Context: parseActivityContext(data["context"]),
		Actor:   actorVal,
		Service: serviceVal,
		At:      at,
		Retries: retries,
	}, true
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (r *BacktestRepository) loadStepsBatchBefore(ctx context.Context, threadIDs []string, asOf time.Time) (map[string][]rulebook.Step, error) {
	query := `
		SELECT thread_id, actor, actor_service, payload, recorded_at
		FROM thread_activities
		WHERE thread_id = ANY($1) AND activity_type = 'step_recorded'`
	args := []any{threadIDs}
	if !asOf.IsZero() {
		query += ` AND recorded_at <= $2`
		args = append(args, asOf.UTC())
	}
	query += ` ORDER BY thread_id, recorded_at ASC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query backtest step activities: %w", err)
	}
	defer rows.Close()

	result := make(map[string][]rulebook.Step, len(threadIDs))
	retryCounts := make(map[string]map[string]int, len(threadIDs))

	for rows.Next() {
		threadID, step, ok, err := scanBacktestStepRow(rows, retryCounts)
		if err != nil {
			return nil, err
		}
		if ok {
			result[threadID] = append(result[threadID], step)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backtest step activities: %w", err)
	}
	return result, nil
}

func scanBacktestStepRow(rows pgx.Rows, retryCounts map[string]map[string]int) (string, rulebook.Step, bool, error) {
	var threadID string
	var actor, actorService, payload sql.NullString
	var recordedAt sql.NullTime
	if err := rows.Scan(&threadID, &actor, &actorService, &payload, &recordedAt); err != nil {
		return "", rulebook.Step{}, false, fmt.Errorf("scan backtest activity: %w", err)
	}

	var rawPayload []byte
	if payload.Valid && strings.TrimSpace(payload.String) != "" {
		rawPayload = []byte(payload.String)
	}
	var recPtr *time.Time
	if recordedAt.Valid {
		t := recordedAt.Time
		recPtr = &t
	}
	if retryCounts[threadID] == nil {
		retryCounts[threadID] = map[string]int{}
	}
	step, ok := buildBacktestStep(actor.String, actorService.String, recPtr, parseStepPayload(rawPayload), retryCounts[threadID])
	return threadID, step, ok, nil
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func parseActivityContext(raw any) map[string]any {
	if raw == nil {
		return map[string]any{}
	}
	switch v := raw.(type) {
	case map[string]any:
		return v
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" || trimmed == "{}" {
			return map[string]any{}
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(trimmed), &out); err == nil && out != nil {
			return out
		}
		return map[string]any{}
	default:
		return map[string]any{}
	}
}
