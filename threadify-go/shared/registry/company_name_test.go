package registry

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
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

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
