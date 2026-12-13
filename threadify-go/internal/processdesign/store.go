package processdesign

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store keeps both scope identifiers in every operation. Mutate serializes
// concurrent task updates without exposing lost-update windows to the agent.
type Store interface {
	Create(context.Context, string, string, *Process) error
	Get(context.Context, string, string, string) (*Process, error)
	Progress(context.Context, string, string, string) (*Progress, error)
	List(context.Context, string, string) ([]Process, error)
	Mutate(context.Context, string, string, string, func(*Process) error) (*Process, error)
}
type PGStore struct{ Pool *pgxpool.Pool }

const Schema = `CREATE TABLE IF NOT EXISTS agent_process_designs (
 id UUID PRIMARY KEY, company_id TEXT NOT NULL, user_id TEXT NOT NULL,
 body JSONB NOT NULL, updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW());
 CREATE INDEX IF NOT EXISTS agent_process_designs_owner ON agent_process_designs(company_id,user_id,updated_at DESC);`

func (s *PGStore) Create(ctx context.Context, company, user string, p *Process) error {
	b, err := encode(p)
	if err != nil {
		return err
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO agent_process_designs(id,company_id,user_id,body) VALUES ($1,$2,$3,$4)`, p.ID, company, user, b)
	return err
}
func (s *PGStore) Get(ctx context.Context, company, user, id string) (*Process, error) {
	var b []byte
	err := s.Pool.QueryRow(ctx, `SELECT body FROM agent_process_designs WHERE id=$1 AND company_id=$2 AND user_id=$3`, id, company, user).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p Process
	err = json.Unmarshal(b, &p)
	return &p, err
}
func (s *PGStore) List(ctx context.Context, company, user string) ([]Process, error) {
	rows, err := s.Pool.Query(ctx, `SELECT (body - 'intakeQuestion' - 'documents' - 'artifacts' - 'run' - 'understanding' - 'review') ||
 jsonb_build_object('description','','hasUnderstanding',body ? 'understanding',
 'artifactCount',COALESCE(jsonb_array_length(body->'artifacts'),0),
 'run',CASE WHEN body ? 'run' THEN ((body->'run') - 'tasks') || '{"tasks":[]}'::jsonb ELSE NULL END)
 FROM agent_process_designs WHERE company_id=$1 AND user_id=$2 ORDER BY updated_at DESC LIMIT 100`, company, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Process{}
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		var p Process
		if err = json.Unmarshal(b, &p); err != nil {
			return nil, err
		}
		p.Documents = []Document{}
		p.Artifacts = []Artifact{}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PGStore) Progress(ctx context.Context, company, user, id string) (*Progress, error) {
	var b []byte
	err := s.Pool.QueryRow(ctx, `SELECT jsonb_build_object(
 'id',body->'id','revision',body->'revision','updatedAt',body->'updatedAt',
 'run',CASE WHEN body ? 'run' THEN ((body->'run') - 'tasks') || jsonb_build_object('tasks',
 COALESCE((SELECT jsonb_agg((task - 'result') || CASE
 WHEN jsonb_typeof(task->'result'->'review')='string' THEN jsonb_build_object('result',jsonb_build_object('review',task->'result'->'review')) ELSE '{}'::jsonb END)
 FROM jsonb_array_elements(body->'run'->'tasks') AS task),'[]'::jsonb)) ELSE NULL END)
 FROM agent_process_designs WHERE id=$1 AND company_id=$2 AND user_id=$3`, id, company, user).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p Progress
	err = json.Unmarshal(b, &p)
	return &p, err
}
func (s *PGStore) Mutate(ctx context.Context, company, user, id string, fn func(*Process) error) (*Process, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var b []byte
	err = tx.QueryRow(ctx, `SELECT body FROM agent_process_designs WHERE id=$1 AND company_id=$2 AND user_id=$3 FOR UPDATE`, id, company, user).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p Process
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if err = fn(&p); err != nil {
		return nil, err
	}
	b, err = encode(&p)
	if err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE agent_process_designs SET body=$4,updated_at=NOW() WHERE id=$1 AND company_id=$2 AND user_id=$3`, id, company, user, b)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &p, nil
}
func encode(p *Process) ([]byte, error) {
	b, err := json.Marshal(p)
	if err == nil && len(b) > MaxDesignBytes {
		return nil, invalid("Process exceeds the 64 MB storage limit; split it into smaller business processes")
	}
	return b, err
}
