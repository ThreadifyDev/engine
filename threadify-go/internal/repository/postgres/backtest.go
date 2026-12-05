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
	Contract string              `json:"contract,omitempty"`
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

// QueryThreads selects historical threads matching sel and loads their refs and
// recorded steps (oldest first) in three bounded queries.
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
	if sel.Contract != "" {
		b.addOptionalFilter("t.contract_name = $%d", &sel.Contract)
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

	orderLimit := fmt.Sprintf(" ORDER BY t.created_at DESC LIMIT $%d", b.argIdx)
	args := append(b.args, limit)

	rows, err := r.pool.Query(ctx, b.buildSelect(threadSelectCols, "threads t", orderLimit), args...)
	if err != nil {
		return nil, fmt.Errorf("query backtest threads: %w", err)
	}
	defer rows.Close()

	threads, err := scanThreadRows(rows)
	if err != nil {
		return nil, fmt.Errorf("scan backtest threads: %w", err)
	}
	if len(threads) == 0 {
		return nil, nil
	}

	ids := make([]string, len(threads))
	for i, th := range threads {
		ids[i] = th.ID
	}

	refsRepo := NewThreadRefsRepository(r.pool)
	refsByThread, err := refsRepo.GetRefsBatch(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load backtest refs: %w", err)
	}

	stepsByThread, err := r.loadStepsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}

	out := make([]BacktestThreadData, len(threads))
	for i, th := range threads {
		if refs := refsByThread[th.ID]; refs != nil {
			th.Refs = refs
		}
		out[i] = BacktestThreadData{
			Thread: th,
			Steps:  stepsByThread[th.ID],
		}
	}
	return out, nil
}

func (r *BacktestRepository) loadStepsBatch(ctx context.Context, threadIDs []string) (map[string][]rulebook.Step, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT thread_id, actor, actor_service, payload, recorded_at
		FROM thread_activities
		WHERE thread_id = ANY($1) AND activity_type = 'step_recorded'
		ORDER BY thread_id, recorded_at ASC`,
		threadIDs,
	)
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
