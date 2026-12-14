package registry

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"threadify-go/shared/teams"
)

func TestCompanyNamesUseTheSignupName(t *testing.T) {
	for _, tc := range []struct{ workspace, want string }{
		{"Acme Logistics Workspace", "Acme Logistics"},
		{"  Acme  Workspace ", "Acme"},
		{"Acme", "Acme"},                  // no suffix: use as given
		{"", "Threadify owner@acme.test"}, // no signup name: keep the old placeholder
	} {
		name, placeholder := companyNames(Snapshot{WorkspaceName: tc.workspace, Email: "owner@acme.test"})
		if name != tc.want || placeholder != "Threadify owner@acme.test" {
			t.Errorf("companyNames(%q) = %q, %q; want %q", tc.workspace, name, placeholder, tc.want)
		}
	}
}

type recordedExec struct {
	sql  string
	args []any
}

func (r *recordedExec) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.sql, r.args = sql, args
	return pgconn.CommandTag{}, nil
}

func TestRenamePlaceholderOnlyReplacesThePlaceholder(t *testing.T) {
	var db recordedExec
	if err := renamePlaceholderCompany(context.Background(), &db, "co", "Acme", "Threadify owner@acme.test"); err != nil {
		t.Fatal(err)
	}
	if db.sql == "" || db.args[0] != "co" || db.args[1] != "Acme" || db.args[2] != "Threadify owner@acme.test" {
		t.Fatalf("unexpected update: %q %v", db.sql, db.args)
	}
	// The WHERE clause is what protects a name an administrator set.
	if want := "WHERE id=$1 AND name=$3"; !contains(db.sql, want) {
		t.Fatalf("update must be guarded by %q: %s", want, db.sql)
	}
	db = recordedExec{}
	if err := renamePlaceholderCompany(context.Background(), &db, "co", "Threadify owner@acme.test", "Threadify owner@acme.test"); err != nil || db.sql != "" {
		t.Fatalf("no signup name should not touch the database: %q %v", db.sql, err)
	}
}

func createTeamsTable(t *testing.T, db execer) {
	t.Helper()
	_, err := db.Exec(context.Background(), `
		CREATE TABLE teams (
			id VARCHAR(255) PRIMARY KEY,
			company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
			name VARCHAR(255) NOT NULL,
			slug VARCHAR(255) NOT NULL,
			description TEXT,
			is_default BOOLEAN NOT NULL DEFAULT false,
			created_by VARCHAR(255),
			deleted_at TIMESTAMP,
			deleted_by VARCHAR(255),
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE UNIQUE INDEX idx_teams_slug_active ON teams(slug) WHERE deleted_at IS NULL;
		CREATE UNIQUE INDEX idx_teams_one_default ON teams((true)) WHERE is_default;
	`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestInitializeStoreCreatesDefaultTeamWhenTeamsTableExists(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	createTeamsTable(t, pool)
	s := testSnapshot()
	s.WorkspaceName = "Acme Logistics Workspace"
	r := &Runtime{cfg: Config{CompanyID: "company", InstallationID: newID()}, accountID: s.AccountID, pool: pool, snapshot: s, verified: time.Now()}
	if err := r.initializeStore(ctx); err != nil {
		t.Fatalf("first initializeStore failed: %v", err)
	}
	firstID, err := teams.DefaultID(ctx, pool, "company")
	if err != nil || firstID == "" {
		t.Fatalf("expected default team after initializeStore: id=%q err=%v", firstID, err)
	}
	defaultTeam, err := teams.Get(ctx, pool, "company", firstID, false)
	if err != nil || defaultTeam.Name != "Acme Logistics" || defaultTeam.Slug != "default" {
		t.Fatalf("expected default team named after company: got %+v err=%v", defaultTeam, err)
	}
	if err := r.initializeStore(ctx); err != nil {
		t.Fatalf("second initializeStore failed: %v", err)
	}
	secondID, err := teams.DefaultID(ctx, pool, "company")
	if err != nil || secondID != firstID {
		t.Fatalf("default team changed across idempotent initializeStore: %q vs %q (err=%v)", firstID, secondID, err)
	}
}

func TestDefaultTeamNameWithoutSignupName(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	createTeamsTable(t, pool)
	s := testSnapshot()
	r := &Runtime{cfg: Config{CompanyID: "company", InstallationID: newID()}, accountID: s.AccountID, pool: pool, snapshot: s, verified: time.Now()}
	if err := r.initializeStore(ctx); err != nil {
		t.Fatal(err)
	}
	checkName := func(want string) {
		t.Helper()
		team, err := teams.Get(ctx, pool, "company", "default", false)
		if err != nil || team.Name != want {
			t.Fatalf("expected default team %q, got %+v err=%v", want, team, err)
		}
	}
	checkName("Default")
	for _, tc := range []struct{ workspace, want string }{
		{"", "Default"},
		{"owner@example.test Workspace", "Default"},
		{"Acme Workspace", "Acme"},
	} {
		r.snapshot.WorkspaceName = tc.workspace
		if err := r.reconcileCompanyName(ctx); err != nil {
			t.Fatal(err)
		}
		checkName(tc.want)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
