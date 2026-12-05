package postgres

import (
	"context"
	"fmt"
	"time"
)

// RulebookResultCounts splits the threads one rulebook version checked into
// three groups that don't overlap, plus how many ended failed.
type RulebookResultCounts struct {
	Total    int `json:"total"`
	Violated int `json:"violated"` // broke at least one rule
	Clean    int `json:"clean"`    // finished without breaking a rule
	Running  int `json:"running"`  // still active, nothing broken yet
	Failed   int `json:"failed"`   // ended failed, with or without a broken rule
}

// RulebookRuleCount is how often one rule was broken.
type RulebookRuleCount struct {
	Rule       string    `json:"rule"`
	Severity   string    `json:"severity,omitempty"`
	Violations int       `json:"violations"`
	Threads    int       `json:"threads"`
	LastAt     time.Time `json:"lastAt"`
}

// RulebookRecentViolation is one broken rule on one thread.
type RulebookRecentViolation struct {
	ThreadID    string    `json:"threadId"`
	ThreadLabel string    `json:"threadLabel,omitempty"`
	StepName    string    `json:"stepName"`
	Rule        string    `json:"rule"`
	Severity    string    `json:"severity,omitempty"`
	Message     string    `json:"message"`
	At          time.Time `json:"at"`
}

// RulebookResults is what one rulebook version caught since a point in time.
type RulebookResults struct {
	Threads RulebookResultCounts      `json:"threads"`
	Rules   []RulebookRuleCount       `json:"rules"`
	Recent  []RulebookRecentViolation `json:"recent"`
}

// Threads checked by one version: $1 company, $2 rulebook name, $3 version, $4 since.
const rulebookResultThreads = `
	SELECT t.id, t.status, t.label FROM threads t
	WHERE t.company_id = $1 AND t.contract_name = $2 AND t.contract_version = $3
	  AND t.created_at >= ($4::timestamptz AT TIME ZONE 'UTC')`

// Every violation recorded on a thread, whether a rule, a timeout or a rule that couldn't run.
const rulebookViolationFilter = `n.notification_type LIKE 'rule.violated%'`

// The rule's name when the rulebook gave one, otherwise the kind of violation.
const rulebookRuleName = `COALESCE(NULLIF(n.details->>'rule', ''), NULLIF(n.violation_type, ''), n.notification_type)`

const rulebookSeverityRank = `CASE n.severity WHEN 'critical' THEN 0 WHEN 'major' THEN 1 WHEN 'warning' THEN 2 WHEN 'minor' THEN 3 ELSE 4 END`

// VersionResults counts how the threads checked by one rulebook version
// turned out, which rules they broke most, and the latest violations.
func (r *BacktestRepository) VersionResults(ctx context.Context, companyID, name string, version int, since time.Time, recent int) (*RulebookResults, error) {
	if recent <= 0 || recent > 100 {
		recent = 20
	}
	args := []any{companyID, name, version, since.UTC()}
	checkedThreads := rulebookResultThreads
	if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", len(args)+1); ok {
		checkedThreads += " AND " + clause
		args = append(args, arg)
	}
	out := &RulebookResults{Rules: []RulebookRuleCount{}, Recent: []RulebookRecentViolation{}}

	counts := `WITH checked AS (` + checkedThreads + `),
	flagged AS (
		SELECT DISTINCT n.thread_id FROM thread_notifications n
		JOIN checked c ON c.id = n.thread_id
		WHERE ` + rulebookViolationFilter + `
	)
	SELECT count(*),
		count(*) FILTER (WHERE f.thread_id IS NOT NULL),
		count(*) FILTER (WHERE f.thread_id IS NULL AND COALESCE(c.status, 'active') <> 'active'),
		count(*) FILTER (WHERE f.thread_id IS NULL AND COALESCE(c.status, 'active') = 'active'),
		count(*) FILTER (WHERE c.status = 'failed')
	FROM checked c LEFT JOIN flagged f ON f.thread_id = c.id`
	c := &out.Threads
	if err := r.pool.QueryRow(ctx, counts, args...).Scan(&c.Total, &c.Violated, &c.Clean, &c.Running, &c.Failed); err != nil {
		return nil, fmt.Errorf("count rulebook results: %w", err)
	}
	if c.Violated == 0 {
		return out, nil
	}

	rules := `WITH checked AS (` + checkedThreads + `)
	SELECT ` + rulebookRuleName + ` AS rule,
		COALESCE((array_agg(n.severity ORDER BY ` + rulebookSeverityRank + `))[1], ''),
		count(*), count(DISTINCT n.thread_id), max(n.timestamp)
	FROM thread_notifications n JOIN checked c ON c.id = n.thread_id
	WHERE ` + rulebookViolationFilter + `
	GROUP BY 1
	ORDER BY count(DISTINCT n.thread_id) DESC, count(*) DESC, 1
	LIMIT 50`
	rows, err := r.pool.Query(ctx, rules, args...)
	if err != nil {
		return nil, fmt.Errorf("count rulebook violations by rule: %w", err)
	}
	for rows.Next() {
		var rc RulebookRuleCount
		if err := rows.Scan(&rc.Rule, &rc.Severity, &rc.Violations, &rc.Threads, &rc.LastAt); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read rulebook violations by rule: %w", err)
		}
		out.Rules = append(out.Rules, rc)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read rulebook violations by rule: %w", err)
	}

	latest := fmt.Sprintf(`WITH checked AS (`+checkedThreads+`)
	SELECT n.thread_id, COALESCE(c.label, ''), n.step_name, `+rulebookRuleName+`,
		COALESCE(n.severity, ''), n.message, n.timestamp
	FROM thread_notifications n JOIN checked c ON c.id = n.thread_id
	WHERE `+rulebookViolationFilter+`
	ORDER BY n.timestamp DESC, n.notification_id
	LIMIT $%d`, len(args)+1)
	rows, err = r.pool.Query(ctx, latest, append(args, recent)...)
	if err != nil {
		return nil, fmt.Errorf("list recent rulebook violations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v RulebookRecentViolation
		if err := rows.Scan(&v.ThreadID, &v.ThreadLabel, &v.StepName, &v.Rule, &v.Severity, &v.Message, &v.At); err != nil {
			return nil, fmt.Errorf("read recent rulebook violations: %w", err)
		}
		out.Recent = append(out.Recent, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recent rulebook violations: %w", err)
	}
	return out, nil
}
