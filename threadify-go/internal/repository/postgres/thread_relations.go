package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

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
	parentID := strings.TrimSpace(refs["linkedThread:parent"])
	if parentID == "" && threadID != "" {
		query := `
			SELECT tr.thread_id
			FROM thread_refs tr
			JOIN threads t ON t.id = tr.thread_id
			WHERE tr.ref_key = 'linkedThread:child'
			  AND tr.ref_value = $1
			  AND t.company_id = $2`
		args := []any{threadID, r.companyID}
		if r.enforceTeamScope() {
			if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", len(args)+1); ok {
				query += ` AND ` + clause
				args = append(args, arg)
			}
		}
		query += ` ORDER BY t.created_at ASC LIMIT 1`
		var found string
		err := r.pool.QueryRow(ctx, query, args...).Scan(&found)
		if err == nil {
			parentID = strings.TrimSpace(found)
		}
	}
	if parentID == "" || parentID == threadID {
		return nil, nil
	}
	threads, err := r.loadThreads(ctx, []string{parentID}, "")
	if err != nil || len(threads) == 0 {
		return nil, err
	}
	return &threads[0], nil
}

func (r *pgRelationResolver) Children(ctx context.Context, threadID string, refs map[string]string, contract string) ([]rulebook.Thread, error) {
	if threadID == "" {
		return []rulebook.Thread{}, nil
	}
	var ids []string
	seen := map[string]bool{threadID: true}
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || len(ids) >= maxRulebookChildren {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if directChild := refs["linkedThread:child"]; directChild != "" {
		addID(directChild)
	}

	query := `
		SELECT t.id
		FROM threads t
		JOIN thread_refs tr ON tr.thread_id = t.id
		WHERE tr.ref_key = 'linkedThread:parent'
		  AND tr.ref_value = $1
		  AND t.company_id = $2`
	args := []any{threadID, r.companyID}
	if contract != "" {
		query += fmt.Sprintf(` AND t.contract_name = $%d`, len(args)+1)
		args = append(args, contract)
	}
	if r.enforceTeamScope() {
		if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", len(args)+1); ok {
			query += ` AND ` + clause
			args = append(args, arg)
		}
	}
	query += fmt.Sprintf(` ORDER BY t.created_at ASC LIMIT %d`, maxRulebookChildren)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query child threads: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var childID string
		if err := rows.Scan(&childID); err != nil {
			return nil, fmt.Errorf("scan child thread id: %w", err)
		}
		addID(childID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate child threads: %w", err)
	}
	if len(ids) == 0 {
		return []rulebook.Thread{}, nil
	}
	return r.loadThreads(ctx, ids, contract)
}

func (r *pgRelationResolver) loadThreads(ctx context.Context, ids []string, contractFilter string) ([]rulebook.Thread, error) {
	query := `SELECT ` + threadSelectCols + ` FROM threads t WHERE t.id = ANY($1) AND t.company_id = $2`
	args := []any{ids, r.companyID}
	if contractFilter != "" {
		query += fmt.Sprintf(` AND t.contract_name = $%d`, len(args)+1)
		args = append(args, contractFilter)
	}
	if r.enforceTeamScope() {
		if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", len(args)+1); ok {
			query += ` AND ` + clause
			args = append(args, arg)
		}
	}
	query += ` ORDER BY t.created_at ASC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load linked threads: %w", err)
	}
	defer rows.Close()
	domainThreads, err := scanThreadRows(rows)
	if err != nil {
		return nil, err
	}
	if len(domainThreads) == 0 {
		return []rulebook.Thread{}, nil
	}

	foundIDs := make([]string, len(domainThreads))
	for i, th := range domainThreads {
		foundIDs[i] = th.ID
	}
	refsByThread, err := NewThreadRefsRepository(r.pool).GetRefsBatch(ctx, foundIDs)
	if err != nil {
		return nil, fmt.Errorf("load linked thread refs: %w", err)
	}

	stepsByThread, err := r.loadStepsForThreads(ctx, foundIDs)
	if err != nil {
		return nil, err
	}

	out := make([]rulebook.Thread, 0, len(domainThreads))
	for _, th := range domainThreads {
		if !r.asOf.IsZero() && !th.StartedAt.IsZero() && th.StartedAt.UTC().After(r.asOf) {
			continue
		}
		status := string(th.Status)
		if !r.asOf.IsZero() && th.CompletedAt != nil && th.CompletedAt.UTC().After(r.asOf) {
			status = string(domain.ThreadStatusActive)
		}
		startedAt := ""
		if !th.StartedAt.IsZero() {
			startedAt = th.StartedAt.UTC().Format(time.RFC3339Nano)
		}
		refs := refsByThread[th.ID]
		if refs == nil {
			refs = map[string]string{}
		}
		steps := stepsByThread[th.ID]
		if steps == nil {
			steps = []rulebook.Step{}
		}
		out = append(out, rulebook.Thread{
			ID:        th.ID,
			Contract:  th.ContractName,
			Status:    status,
			StartedAt: startedAt,
			Refs:      refs,
			Tags:      th.Tags,
			Steps:     steps,
		})
	}
	return out, nil
}

func (r *pgRelationResolver) loadStepsForThreads(ctx context.Context, ids []string) (map[string][]rulebook.Step, error) {
	// Live evaluation: read from LiveRuleStepRepository (mirror-cached), falling
	// back to thread_activities for threads that weren't recorded under a code rulebook.
	if r.asOf.IsZero() && r.steps != nil {
		out := make(map[string][]rulebook.Step, len(ids))
		var fallbackIDs []string
		for _, id := range ids {
			list, err := r.steps.List(ctx, id)
			if err != nil {
				return nil, err
			}
			if len(list) > 0 {
				out[id] = list
			} else {
				fallbackIDs = append(fallbackIDs, id)
			}
		}
		if len(fallbackIDs) > 0 {
			fallback, err := (&BacktestRepository{pool: r.pool}).loadStepsBatch(ctx, fallbackIDs)
			if err != nil {
				return nil, err
			}
			for id, list := range fallback {
				out[id] = list
			}
		}
		return out, nil
	}

	rawSteps, err := (&BacktestRepository{pool: r.pool}).loadStepsBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	if r.asOf.IsZero() {
		return rawSteps, nil
	}
	filtered := make(map[string][]rulebook.Step, len(rawSteps))
	for id, list := range rawSteps {
		var kept []rulebook.Step
		for _, st := range list {
			at, ok := parseRFC3339(st.At)
			if !ok || !at.After(r.asOf) {
				kept = append(kept, st)
			}
		}
		filtered[id] = kept
	}
	return filtered, nil
}

func parseRFC3339(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}
