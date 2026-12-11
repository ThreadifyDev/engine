package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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

// BacktestThreadData pairs a historical thread with its ordered recorded steps.
type BacktestThreadData struct {
	Thread *domain.Thread
	Steps  []rulebook.Step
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

// QueryThreads selects historical threads matching sel and loads their tags, refs,
// and recorded steps (oldest first) in a single bounded SQL query.
func (r *BacktestRepository) QueryThreads(ctx context.Context, companyID string, sel BacktestThreadSelector) ([]BacktestThreadData, error) {
	limit := sel.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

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
	for _, ref := range sel.Refs {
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
	if sel.Step != "" {
		b.where += fmt.Sprintf(
			" AND EXISTS (SELECT 1 FROM thread_activities ta WHERE ta.thread_id = t.id AND ta.activity_type = 'step_recorded' AND ta.payload->>'step_name' = $%d)",
			b.argIdx,
		)
		b.args = append(b.args, sel.Step)
		b.argIdx++
	}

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
		       ), '[]'::jsonb) AS steps_json
		FROM page p
		ORDER BY p.created_at DESC`,
		b.where, b.argIdx,
	)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query backtest threads: %w", err)
	}
	defer rows.Close()

	type encodedStepActivity struct {
		Actor      string          `json:"actor"`
		Service    string          `json:"service"`
		Payload    json.RawMessage `json:"payload"`
		RecordedAt *time.Time      `json:"recorded_at"`
	}

	var out []BacktestThreadData
	for rows.Next() {
		var thread domain.Thread
		var createdAt, updatedAt time.Time
		var completedAt *time.Time
		var rulebookID, rulebookName *string
		var rulebookVersion *int
		var ownerID sql.NullString
		var status, errorMsg, label *string
		var lastHash sql.NullString
		var integritySeal []byte
		var tags []string
		var refsRaw, stepsRaw []byte

		if err := rows.Scan(
			&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
			&ownerID, &thread.CompanyID, &status, &errorMsg, &lastHash, &integritySeal,
			&createdAt, &updatedAt, &completedAt, &tags, &refsRaw, &stepsRaw,
		); err != nil {
			return nil, fmt.Errorf("scan backtest thread: %w", err)
		}

		thread.Tags = tags
		thread.OwnerID = ownerID.String
		thread.LastHash = lastHash.String
		thread.IntegritySeal = integritySeal
		if label != nil {
			thread.Label = *label
		}
		if rulebookID != nil {
			thread.RulebookID = rulebookID
		}
		if rulebookName != nil {
			thread.RulebookName = *rulebookName
		}
		if rulebookVersion != nil {
			thread.RulebookVersion = rulebookVersion
		}
		if status != nil {
			thread.Status = domain.NormalizeThreadStatus(*status)
		} else {
			thread.Status = domain.ThreadStatusActive
		}
		if errorMsg != nil {
			thread.Error = *errorMsg
		}
		thread.StartedAt = createdAt
		thread.CompletedAt = completedAt
		thread.Refs = make(map[string]string)
		if len(refsRaw) > 0 {
			_ = json.Unmarshal(refsRaw, &thread.Refs)
		}

		var rawActs []encodedStepActivity
		if len(stepsRaw) > 0 {
			_ = json.Unmarshal(stepsRaw, &rawActs)
		}
		var steps []rulebook.Step
		retryCounts := make(map[string]int)
		for _, act := range rawActs {
			var data map[string]any
			if len(act.Payload) > 0 {
				_ = json.Unmarshal(act.Payload, &data)
			}
			if data == nil {
				data = map[string]any{}
			}
			stepName := stringField(data, "step_name")
			if stepName == "" {
				continue
			}
			st := stringField(data, "status")
			if st == "" {
				st = "success"
			}
			actorVal := act.Actor
			if actorVal == "" {
				actorVal = stringField(data, "actor")
			}
			serviceVal := act.Service
			if serviceVal == "" {
				serviceVal = stringField(data, "actorService")
			}
			at := stringField(data, "timestamp")
			if at == "" && act.RecordedAt != nil {
				at = act.RecordedAt.UTC().Format(time.RFC3339Nano)
			}
			ctxMap := parseActivityContext(data["context"])
			retries := retryCounts[stepName]
			if st != "success" {
				retryCounts[stepName] = retries + 1
			}
			steps = append(steps, rulebook.Step{
				Name:    stepName,
				Status:  st,
				Context: ctxMap,
				Actor:   actorVal,
				Service: serviceVal,
				At:      at,
				Retries: retries,
			})
		}

		out = append(out, BacktestThreadData{
			Thread: &thread,
			Steps:  steps,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backtest threads: %w", err)
	}
	return out, nil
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
		var threadID string
		var actor, actorService, payload sql.NullString
		var recordedAt sql.NullTime
		if err := rows.Scan(&threadID, &actor, &actorService, &payload, &recordedAt); err != nil {
			return nil, fmt.Errorf("scan backtest activity: %w", err)
		}

		var data map[string]any
		if payload.Valid && strings.TrimSpace(payload.String) != "" {
			_ = json.Unmarshal([]byte(payload.String), &data)
		}
		if data == nil {
			data = map[string]any{}
		}

		stepName := stringField(data, "step_name")
		if stepName == "" {
			continue
		}
		status := stringField(data, "status")
		if status == "" {
			status = "success"
		}
		actorVal := actor.String
		if actorVal == "" {
			actorVal = stringField(data, "actor")
		}
		serviceVal := actorService.String
		if serviceVal == "" {
			serviceVal = stringField(data, "actorService")
		}
		at := stringField(data, "timestamp")
		if at == "" && recordedAt.Valid {
			at = recordedAt.Time.UTC().Format(time.RFC3339Nano)
		}

		ctxMap := parseActivityContext(data["context"])
		if retryCounts[threadID] == nil {
			retryCounts[threadID] = map[string]int{}
		}
		retries := retryCounts[threadID][stepName]
		if status != "success" {
			retryCounts[threadID][stepName] = retries + 1
		}

		result[threadID] = append(result[threadID], rulebook.Step{
			Name:    stepName,
			Status:  status,
			Context: ctxMap,
			Actor:   actorVal,
			Service: serviceVal,
			At:      at,
			Retries: retries,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backtest step activities: %w", err)
	}
	return result, nil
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
