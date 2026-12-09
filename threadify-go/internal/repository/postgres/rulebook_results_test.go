package postgres

import (
	"strings"
	"testing"
)

func TestBuildVersionResultsQueryPreservesLikeWildcard(t *testing.T) {
	q := buildVersionResultsQuery(rulebookResultThreads, 5)
	if !strings.Contains(q, `LIKE 'rule.violated%'`) {
		t.Fatalf("expected LIKE wildcard preserved, got:\n%s", q)
	}
	if !strings.Contains(q, `LIMIT $5`) {
		t.Fatalf("expected LIMIT $5, got:\n%s", q)
	}
	if strings.Contains(q, `%!`) {
		t.Fatalf("unexpected fmt.Sprintf artifact in query:\n%s", q)
	}
}
