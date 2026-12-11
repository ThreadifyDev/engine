package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/threadify/engine/internal/domain"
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
	WHERE t.company_id = $1 AND t.rulebook_name = $2 AND t.rulebook_version = $3
	  AND t.created_at >= ($4::timestamptz AT TIME ZONE 'UTC')`

// Every violation recorded on a thread, whether a rule, a timeout or a rule that couldn't run.
const rulebookViolationFilter = `n.notification_type LIKE 'rule.violated%'`

// The rule's name when the rulebook gave one, otherwise the kind of violation.
const rulebookRuleName = `COALESCE(NULLIF(n.details->>'rule', ''), NULLIF(n.violation_type, ''), n.notification_type)`

const rulebookSeverityRank = `CASE n.severity WHEN 'critical' THEN 0 WHEN 'major' THEN 1 WHEN 'warning' THEN 2 WHEN 'minor' THEN 3 ELSE 4 END`

// VersionResults counts how the threads checked by one rulebook version
// turned out, which rules they broke most, and the latest violations in 1 SQL CTE.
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
	recentIdx := len(args) + 1
	args = append(args, recent)

	out := &RulebookResults{Rules: []RulebookRuleCount{}, Recent: []RulebookRecentViolation{}}
	query := buildVersionResultsQuery(checkedThreads, recentIdx)

	var rulesRaw, recentRaw []byte
	c := &out.Threads
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&c.Total, &c.Violated, &c.Clean, &c.Running, &c.Failed, &rulesRaw, &recentRaw,
	); err != nil {
		return nil, fmt.Errorf("count rulebook results: %w", err)
	}
	if c.Violated == 0 {
		return out, nil
	}
	if len(rulesRaw) > 0 {
		if err := json.Unmarshal(rulesRaw, &out.Rules); err != nil {
			return nil, fmt.Errorf("read rulebook violations by rule: %w", err)
		}
	}
	if len(recentRaw) > 0 {
		if err := json.Unmarshal(recentRaw, &out.Recent); err != nil {
			return nil, fmt.Errorf("read recent rulebook violations: %w", err)
		}
	}
	return out, nil
}

func buildVersionResultsQuery(checkedThreads string, recentIdx int) string {
	return `
		WITH checked AS MATERIALIZED (
			` + checkedThreads + `
		),
		viols AS MATERIALIZED (
			SELECT n.notification_id,
			       n.thread_id,
			       COALESCE(c.label, '') AS thread_label,
			       n.step_name,
			       ` + rulebookRuleName + ` AS rule,
			       COALESCE(n.severity, '') AS severity,
			       ` + rulebookSeverityRank + ` AS sev_rank,
			       n.message,
			       n.timestamp
			  FROM thread_notifications n
			  JOIN checked c ON c.id = n.thread_id
			 WHERE ` + rulebookViolationFilter + `
		),
		flagged AS (
			SELECT DISTINCT thread_id FROM viols
		),
		counts AS (
			SELECT count(*) AS total,
			       count(*) FILTER (WHERE f.thread_id IS NOT NULL) AS violated,
			       count(*) FILTER (WHERE f.thread_id IS NULL AND COALESCE(c.status, ` + domain.SQLThreadStatusActive + `) IN (` + domain.SQLThreadStatusTerminalList + `)) AS clean,
			       count(*) FILTER (WHERE f.thread_id IS NULL AND COALESCE(c.status, ` + domain.SQLThreadStatusActive + `) NOT IN (` + domain.SQLThreadStatusTerminalList + `)) AS running,
			       count(*) FILTER (WHERE c.status = ` + domain.SQLThreadStatusFailed + `) AS failed
			  FROM checked c
			  LEFT JOIN flagged f ON f.thread_id = c.id
		),
		top_rules AS (
			SELECT v.rule,
			       COALESCE((array_agg(v.severity ORDER BY v.sev_rank))[1], '') AS severity,
			       count(*) AS violations,
			       count(DISTINCT v.thread_id) AS threads,
			       max(v.timestamp) AS last_at
			  FROM viols v
			 GROUP BY v.rule
			 ORDER BY count(DISTINCT v.thread_id) DESC, count(*) DESC, v.rule
			 LIMIT 50
		),
		recent_viols AS (
			SELECT v.thread_id, v.thread_label, v.step_name, v.rule, v.severity, v.message, v.timestamp
			  FROM viols v
			 ORDER BY v.timestamp DESC, v.notification_id
			 LIMIT $` + strconv.Itoa(recentIdx) + `
		)
		SELECT cnt.total,
		       cnt.violated,
		       cnt.clean,
		       cnt.running,
		       cnt.failed,
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'rule', tr.rule,
		               'severity', tr.severity,
		               'violations', tr.violations,
		               'threads', tr.threads,
		               'lastAt', (tr.last_at AT TIME ZONE 'UTC')
		           ))
		           FROM top_rules tr
		       ), '[]'::jsonb),
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'threadId', rv.thread_id,
		               'threadLabel', rv.thread_label,
		               'stepName', rv.step_name,
		               'rule', rv.rule,
		               'severity', rv.severity,
		               'message', rv.message,
		               'at', (rv.timestamp AT TIME ZONE 'UTC')
		           ))
		           FROM recent_viols rv
		       ), '[]'::jsonb)
		  FROM counts cnt`
}
