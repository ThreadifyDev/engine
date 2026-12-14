package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

func encodeDecisionParts(rec domain.ProfileDecisionRecord) ([4][]byte, error) {
	if rec.MemberVersions == nil {
		rec.MemberVersions = map[string]int{}
	}
	if rec.StepContext == nil {
		rec.StepContext = map[string]any{}
	}
	if rec.Inputs == nil {
		rec.Inputs = []domain.ResolvedProfileInput{}
	}
	if rec.Verdicts == nil {
		rec.Verdicts = []rulebook.Verdict{}
	}
	var out [4][]byte
	for i, v := range [4]any{rec.MemberVersions, rec.StepContext, rec.Inputs, rec.Verdicts} {
		raw, err := json.Marshal(v)
		if err != nil {
			return out, fmt.Errorf("encode profile decision json: %w", err)
		}
		out[i] = raw
	}
	return out, nil
}

const profileDecisionInsert = `
 INSERT INTO thread_profile_decisions (
  thread_id, invocation_id, step_name, actor, decision, rulebook_name, rulebook_version,
  member_versions, as_of, step_count, step_context, inputs, verdicts, message, profile_team_ids
 )`

// The first four parameters identify the invocation. The fifth is either
// the standalone decision or the grant order for an atomic allowed claim.
const profileDecisionFields = `$6,$7,$8::jsonb,$9,$10,$11::jsonb,$12::jsonb,$13::jsonb,$14,$15::text[]`

func decisionFields(rec domain.ProfileDecisionRecord) ([]any, error) {
	parts, err := encodeDecisionParts(rec)
	if err != nil {
		return nil, err
	}
	asOf := rec.AsOf.UTC()
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	if rec.ProfileTeamIDs == nil {
		rec.ProfileTeamIDs = []string{}
	}
	return []any{rec.RulebookName, rec.RulebookVersion, parts[0], asOf, rec.StepCount, parts[1], parts[2], parts[3], rec.Message, rec.ProfileTeamIDs}, nil
}

// RecordProfileDecision records observed, denied or unavailable outcomes.
// Enforced grants use ClaimProfileGrant to commit the evidence in the same statement.
func (r *LiveRuleStepRepository) RecordProfileDecision(ctx context.Context, rec domain.ProfileDecisionRecord) error {
	if r == nil || r.pool == nil {
		return errors.New("rule step repository pool unavailable")
	}
	fields, err := decisionFields(rec)
	if err != nil {
		return err
	}
	args := append([]any{rec.ThreadID, rec.InvocationID, rec.StepName, rec.Actor, rec.Decision}, fields...)
	_, err = r.pool.Exec(ctx, profileDecisionInsert+` VALUES ($1,$2,$3,$4,$5,`+profileDecisionFields+`) ON CONFLICT DO NOTHING`, args...)
	return err
}

func scanProfileDecisionRow(rows pgx.Rows) (domain.ProfileDecisionRecord, error) {
	var rec domain.ProfileDecisionRecord
	var raw [4][]byte
	if err := rows.Scan(
		&rec.Seq, &rec.ThreadID, &rec.InvocationID, &rec.StepName, &rec.Actor, &rec.Decision,
		&rec.RulebookName, &rec.RulebookVersion, &raw[0], &rec.AsOf,
		&rec.StepCount, &raw[1], &raw[2], &raw[3], &rec.Message, &rec.ProfileTeamIDs,
	); err != nil {
		return rec, fmt.Errorf("scan profile decision: %w", err)
	}
	rec.AsOf, rec.MemberVersions, rec.StepContext = rec.AsOf.UTC(), map[string]int{}, map[string]any{}
	rec.Inputs, rec.Verdicts = []domain.ResolvedProfileInput{}, []rulebook.Verdict{}
	dsts := [4]any{&rec.MemberVersions, &rec.StepContext, &rec.Inputs, &rec.Verdicts}
	for i, b := range raw {
		if len(b) > 0 {
			if err := json.Unmarshal(b, dsts[i]); err != nil {
				return rec, fmt.Errorf("decode profile decision json: %w", err)
			}
		}
	}
	return rec, nil
}

// ListProfileDecisions returns recorded profile decisions for threadID oldest first.
func (r *LiveRuleStepRepository) ListProfileDecisions(ctx context.Context, threadID string) ([]domain.ProfileDecisionRecord, error) {
	if r == nil || r.pool == nil {
		return []domain.ProfileDecisionRecord{}, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT seq, thread_id, invocation_id, step_name, actor, decision,
		       rulebook_name, rulebook_version, member_versions, as_of,
		       step_count, step_context, inputs, verdicts, message, profile_team_ids
		FROM thread_profile_decisions WHERE thread_id = $1 ORDER BY seq ASC`, threadID,
	)
	if err != nil {
		return nil, fmt.Errorf("list profile decisions: %w", err)
	}
	defer rows.Close()
	out := []domain.ProfileDecisionRecord{}
	for rows.Next() {
		rec, err := scanProfileDecisionRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
