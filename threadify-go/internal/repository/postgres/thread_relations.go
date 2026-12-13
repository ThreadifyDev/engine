package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

const maxRulebookChildren = 50

// RuleStepLister reads a thread's live step log (implemented by *LiveRuleStepRepository).
type RuleStepLister interface {
	List(ctx context.Context, threadID string) ([]rulebook.Step, error)
}

// ThreadRelationProvider builds a company-scoped RelationResolver for live
// code-rulebook evaluations.
type ThreadRelationProvider struct {
	pool  *pgxpool.Pool
	steps RuleStepLister
}

// NewLiveThreadRelationProvider creates a provider backed by PostgreSQL and the
// live rule-step mirror.
func NewLiveThreadRelationProvider(pool *pgxpool.Pool, steps RuleStepLister) *ThreadRelationProvider {
	if pool == nil {
		return nil
	}
	return &ThreadRelationProvider{pool: pool, steps: steps}
}

// ForCompany returns a RelationResolver scoped strictly to companyID.
func (p *ThreadRelationProvider) ForCompany(companyID string) rulebook.RelationResolver {
	if p == nil || p.pool == nil || companyID == "" {
		return nil
	}
	return &pgRelationResolver{
		pool:      p.pool,
		steps:     p.steps,
		companyID: companyID,
	}
}

// RelationResolver returns a point-in-time RelationResolver for stateless
// backtesting (`rule test`), clamping related threads' steps and status to asOf.
func (r *BacktestRepository) RelationResolver(companyID string, asOf time.Time) rulebook.RelationResolver {
	if r == nil || r.pool == nil || companyID == "" {
		return nil
	}
	return &pgRelationResolver{
		pool:      r.pool,
		companyID: companyID,
		asOf:      asOf.UTC(),
		backtest:  true,
	}
}

type pgRelationResolver struct {
	pool      *pgxpool.Pool
	steps     RuleStepLister
	companyID string
	asOf      time.Time // zero means live state
	backtest  bool
}

func (r *pgRelationResolver) enforceTeamScope() bool {
	return r.backtest || !r.asOf.IsZero()
}

func (r *pgRelationResolver) Parent(ctx context.Context, threadID string, refs map[string]string) (*rulebook.Thread, error) {
	directParent := strings.TrimSpace(refs["linkedThread:parent"])
	if directParent != "" {
		if directParent == threadID {
			return nil, nil
		}
		args := []any{directParent, r.companyID}
		selectCols, useInlineLive := r.relationSelectCols(&args)
		whereExtra := r.appendVisibilityFilters(ctx, "t", "", &args)
		query := `
			SELECT ` + selectCols + `
			FROM threads t
			WHERE t.id = $1
			  AND t.company_id = $2` + whereExtra + `
			LIMIT 1`
		threads, err := r.queryRelationThreads(ctx, query, args, useInlineLive)
		if err != nil || len(threads) == 0 {
			return nil, err
		}
		return &threads[0], nil
	}

	if threadID == "" {
		return nil, nil
	}

	args := []any{threadID, r.companyID}
	ptExtra := r.appendVisibilityFilters(ctx, "pt", "", &args)
	selectCols, useInlineLive := r.relationSelectCols(&args)
	tExtra := r.appendVisibilityFilters(ctx, "t", "", &args)
	query := `
		WITH target AS (
			SELECT tr.thread_id AS id
			FROM thread_refs tr
			JOIN threads pt ON pt.id = tr.thread_id
			WHERE tr.ref_key = 'linkedThread:child'
			  AND tr.ref_value = $1
			  AND pt.company_id = $2` + ptExtra + `
			ORDER BY pt.created_at ASC
			LIMIT 1
		)
		SELECT ` + selectCols + `
		FROM target tgt
		JOIN threads t ON t.id = tgt.id
		WHERE tgt.id <> $1
		  AND t.company_id = $2` + tExtra

	threads, err := r.queryRelationThreads(ctx, query, args, useInlineLive)
	if err != nil || len(threads) == 0 {
		return nil, err
	}
	return &threads[0], nil
}

func (r *pgRelationResolver) Children(ctx context.Context, threadID string, refs map[string]string, rulebookRec string) ([]rulebook.Thread, error) {
	if threadID == "" {
		return []rulebook.Thread{}, nil
	}
	directChild := strings.TrimSpace(refs["linkedThread:child"])
	if directChild == threadID {
		directChild = ""
	}

	args := []any{threadID, r.companyID, directChild}
	rkExtra := r.appendVisibilityFilters(ctx, "rt", rulebookRec, &args)
	selectCols, useInlineLive := r.relationSelectCols(&args)
	tExtra := r.appendVisibilityFilters(ctx, "t", rulebookRec, &args)

	query := fmt.Sprintf(`
		WITH reverse_kids AS (
			SELECT rt.id
			FROM threads rt
			JOIN thread_refs tr ON tr.thread_id = rt.id
			WHERE tr.ref_key = 'linkedThread:parent'
			  AND tr.ref_value = $1
			  AND rt.company_id = $2%s
			ORDER BY rt.created_at ASC
			LIMIT %d
		),
		candidate_ids AS (
			SELECT id FROM (
				SELECT NULLIF($3::text, '') AS id, 0 AS ord
				UNION ALL
				SELECT rk.id, ROW_NUMBER() OVER () AS ord
				FROM reverse_kids rk
				WHERE rk.id <> $1 AND rk.id <> COALESCE(NULLIF($3::text, ''), '')
			) u
			WHERE u.id IS NOT NULL AND u.id <> $1
			ORDER BY u.ord ASC
			LIMIT %d
		)
		SELECT %s
		FROM threads t
		JOIN candidate_ids c ON c.id = t.id
		WHERE t.company_id = $2%s
		ORDER BY t.created_at ASC`,
		rkExtra, maxRulebookChildren, maxRulebookChildren, selectCols, tExtra,
	)

	return r.queryRelationThreads(ctx, query, args, useInlineLive)
}

func (r *pgRelationResolver) appendVisibilityFilters(ctx context.Context, alias, rulebookFilter string, args *[]any) string {
	var sb strings.Builder
	if rulebookFilter != "" {
		*args = append(*args, rulebookFilter)
		sb.WriteString(fmt.Sprintf(` AND %s.rulebook_name = $%d`, alias, len(*args)))
	}
	if r.enforceTeamScope() {
		if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses(alias, len(*args)+1); ok {
			sb.WriteString(` AND ` + clause)
			*args = append(*args, scopeArgs...)
		}
	}
	if !r.asOf.IsZero() {
		*args = append(*args, r.asOf)
		sb.WriteString(fmt.Sprintf(` AND %s.created_at <= $%d`, alias, len(*args)))
	}
	return sb.String()
}

func (r *pgRelationResolver) relationSelectCols(args *[]any) (string, bool) {
	_, isLiveStepRepo := r.steps.(*LiveRuleStepRepository)
	useInlineLive := r.asOf.IsZero() && isLiveStepRepo

	asOfClause := ""
	if !r.asOf.IsZero() {
		*args = append(*args, r.asOf.UTC())
		asOfClause = fmt.Sprintf(` AND ta.recorded_at <= $%d`, len(*args))
	}

	actSubquery := fmt.Sprintf(`COALESCE((
		SELECT jsonb_agg(jsonb_build_object(
			'actor', COALESCE(ta.actor, ''),
			'service', COALESCE(ta.actor_service, ''),
			'payload', ta.payload,
			'recorded_at', (ta.recorded_at AT TIME ZONE 'UTC')
		) ORDER BY ta.recorded_at ASC)
		FROM thread_activities ta
		WHERE ta.thread_id = t.id AND ta.activity_type = 'step_recorded'%s
	), '[]'::jsonb)`, asOfClause)

	var stepsCols string
	if useInlineLive {
		stepsCols = fmt.Sprintf(`
			(SELECT jsonb_agg(s.step_json ORDER BY s.seq ASC)
			 FROM (
				SELECT seq, step_json
				FROM thread_live_steps
				WHERE thread_id = t.id
				ORDER BY seq DESC
				LIMIT %d
			 ) s) AS live_steps_json,
			CASE
				WHEN EXISTS (SELECT 1 FROM thread_live_steps tls WHERE tls.thread_id = t.id) THEN '[]'::jsonb
				ELSE %s
			END AS activity_steps_json`, liveMaxRuleSteps, actSubquery)
	} else {
		stepsCols = `NULL::jsonb AS live_steps_json, ` + actSubquery + ` AS activity_steps_json`
	}

	cols := `
		t.id,
		COALESCE(t.rulebook_name, ''),
		COALESCE(t.status, ` + domain.SQLThreadStatusActive + `),
		t.created_at,
		t.completed_at,
		(SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = t.id) AS tags,
		(SELECT COALESCE(jsonb_object_agg(ref_key, ref_value), '{}'::jsonb) FROM thread_refs WHERE thread_id = t.id) AS refs_json,
		` + stepsCols
	return cols, useInlineLive
}

func (r *pgRelationResolver) queryRelationThreads(
	ctx context.Context,
	query string,
	args []any,
	useInlineLive bool,
) ([]rulebook.Thread, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load linked threads: %w", err)
	}
	defer rows.Close()

	return r.scanRelationRows(ctx, rows, useInlineLive)
}

type encodedRelationActivity struct {
	Actor      string          `json:"actor"`
	Service    string          `json:"service"`
	Payload    json.RawMessage `json:"payload"`
	RecordedAt *time.Time      `json:"recorded_at"`
}

type rawRelationRow struct {
	id           string
	rulebookName string
	status       string
	createdAt    time.Time
	completedAt  *time.Time
	tags         []string
	refsRaw      []byte
	liveStepsRaw []byte
	actStepsRaw  []byte
}

func (r *pgRelationResolver) scanRelationRows(
	ctx context.Context,
	rows pgx.Rows,
	useInlineLive bool,
) ([]rulebook.Thread, error) {
	scanned, err := readRawRelationRows(rows)
	if err != nil {
		return nil, err
	}
	if len(scanned) == 0 {
		return []rulebook.Thread{}, nil
	}

	liveRepo, _ := r.steps.(*LiveRuleStepRepository)
	out := make([]rulebook.Thread, 0, len(scanned))
	for _, row := range scanned {
		thread, err := r.buildRelationThread(ctx, row, liveRepo, useInlineLive)
		if err != nil {
			return nil, err
		}
		out = append(out, thread)
	}
	return out, nil
}

func readRawRelationRows(rows pgx.Rows) ([]rawRelationRow, error) {
	var scanned []rawRelationRow
	for rows.Next() {
		var row rawRelationRow
		if err := rows.Scan(
			&row.id, &row.rulebookName, &row.status, &row.createdAt, &row.completedAt,
			&row.tags, &row.refsRaw, &row.liveStepsRaw, &row.actStepsRaw,
		); err != nil {
			return nil, fmt.Errorf("scan linked thread: %w", err)
		}
		scanned = append(scanned, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate linked threads: %w", err)
	}
	return scanned, nil
}

func (r *pgRelationResolver) buildRelationThread(
	ctx context.Context,
	row rawRelationRow,
	liveRepo *LiveRuleStepRepository,
	useInlineLive bool,
) (rulebook.Thread, error) {
	status := row.status
	if !r.asOf.IsZero() && row.completedAt != nil && row.completedAt.UTC().After(r.asOf) {
		status = string(domain.ThreadStatusActive)
	}
	startedAt := ""
	if !row.createdAt.IsZero() {
		startedAt = row.createdAt.UTC().Format(time.RFC3339Nano)
	}
	refs := make(map[string]string)
	if len(row.refsRaw) > 0 {
		_ = json.Unmarshal(row.refsRaw, &refs)
	}

	steps, err := r.resolveRelationSteps(ctx, row, liveRepo, useInlineLive)
	if err != nil {
		return rulebook.Thread{}, err
	}

	return rulebook.Thread{
		ID:        row.id,
		Rulebook:  row.rulebookName,
		Status:    status,
		StartedAt: startedAt,
		Refs:      refs,
		Tags:      row.tags,
		Steps:     steps,
	}, nil
}

func (r *pgRelationResolver) usesCustomStepLister(useInlineLive bool) bool {
	return r.asOf.IsZero() && r.steps != nil && !useInlineLive
}

func (r *pgRelationResolver) resolveRelationSteps(
	ctx context.Context,
	row rawRelationRow,
	liveRepo *LiveRuleStepRepository,
	useInlineLive bool,
) ([]rulebook.Step, error) {
	var steps []rulebook.Step
	switch {
	case r.usesCustomStepLister(useInlineLive):
		// Custom RuleStepLister (e.g. unit tests) takes precedence before inline activity fallback.
		listed, err := r.steps.List(ctx, row.id)
		if err != nil {
			return nil, err
		}
		if len(listed) > 0 {
			steps = listed
		}
	case useInlineLive:
		steps = resolveInlineLiveRelationSteps(row, liveRepo)
	}

	if len(steps) == 0 {
		steps = decodeRelationActivitySteps(row.actStepsRaw)
	}
	if steps == nil {
		return []rulebook.Step{}, nil
	}
	return steps, nil
}

func resolveInlineLiveRelationSteps(row rawRelationRow, liveRepo *LiveRuleStepRepository) []rulebook.Step {
	if liveRepo != nil && liveRepo.mirror != nil {
		if clean, ok := liveRepo.mirror.GetCleanSteps(row.id); ok && len(clean) > 0 {
			return clean
		}
	}
	if len(row.liveStepsRaw) > 0 && string(row.liveStepsRaw) != "null" {
		var steps []rulebook.Step
		_ = json.Unmarshal(row.liveStepsRaw, &steps)
		return steps
	}
	return nil
}

func decodeRelationActivitySteps(actStepsRaw []byte) []rulebook.Step {
	if len(actStepsRaw) == 0 {
		return nil
	}
	var rawActs []encodedRelationActivity
	_ = json.Unmarshal(actStepsRaw, &rawActs)
	retryCounts := make(map[string]int)
	var steps []rulebook.Step
	for _, act := range rawActs {
		if step, ok := decodeRelationActivityStep(act, retryCounts); ok {
			steps = append(steps, step)
		}
	}
	return steps
}

func decodeRelationActivityStep(act encodedRelationActivity, retryCounts map[string]int) (rulebook.Step, bool) {
	var data map[string]any
	if len(act.Payload) > 0 {
		_ = json.Unmarshal(act.Payload, &data)
	}
	if data == nil {
		data = map[string]any{}
	}
	stepName := stringField(data, "step_name")
	if stepName == "" {
		return rulebook.Step{}, false
	}
	st := firstNonEmpty(stringField(data, "status"), "success")
	at := stringField(data, "timestamp")
	if at == "" && act.RecordedAt != nil {
		at = act.RecordedAt.UTC().Format(time.RFC3339Nano)
	}
	retries := retryCounts[stepName]
	if st != "success" {
		retryCounts[stepName] = retries + 1
	}
	return rulebook.Step{
		Name:    stepName,
		Status:  st,
		Context: parseActivityContext(data["context"]),
		Actor:   firstNonEmpty(act.Actor, stringField(data, "actor")),
		Service: firstNonEmpty(act.Service, stringField(data, "actorService")),
		At:      at,
		Retries: retries,
	}, true
}
