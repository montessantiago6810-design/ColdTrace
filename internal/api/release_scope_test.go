package api

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const scopeDoc = "../../docs/release/v1-scope.md"

// v1Routes lists every route of the v1 API: the identity group with every
// optional part enabled, plus the two routes registered outside it.
func v1Routes(t *testing.T) []string {
	t.Helper()
	_, patterns := auditEnv(t)
	routes := append([]string{"GET /api/v1/health", "POST /api/v1/ingest/backfill"}, patterns...)
	slices.Sort(routes)
	return slices.Compact(routes)
}

// TestReleaseScopeListsEveryRoute keeps the frozen route list in
// docs/release/v1-scope.md equal to the routes the API registers. A route
// added or removed after the freeze fails here until the scope document is
// changed on purpose (RELEASE_SCOPE_WRITE=1 rewrites the list).
func TestReleaseScopeListsEveryRoute(t *testing.T) {
	raw, err := os.ReadFile(scopeDoc)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	const start, end = "<!-- routes:start -->\n", "<!-- routes:end -->"
	i, j := strings.Index(doc, start), strings.Index(doc, end)
	if i < 0 || j < i {
		t.Fatalf("%s: routes markers missing", scopeDoc)
	}

	var b strings.Builder
	for _, r := range v1Routes(t) {
		b.WriteString("- `" + r + "`\n")
	}
	want := b.String()
	got := doc[i+len(start) : j]

	if os.Getenv("RELEASE_SCOPE_WRITE") == "1" {
		if err := os.WriteFile(scopeDoc, []byte(doc[:i+len(start)]+want+doc[j:]), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got != want {
		t.Fatalf("frozen v1 routes in %s differ from the API.\nIn the document:\n%s\nRegistered:\n%s\nChange the scope on purpose, then rerun with RELEASE_SCOPE_WRITE=1.", scopeDoc, got, want)
	}
}
