package rules

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The rule catalog is the specification of the engine. These checks keep
// its engine version, rule table and fixture references in step with the
// code.
func TestCatalogMatchesEngine(t *testing.T) {
	raw, err := os.ReadFile("../../docs/rules/catalog.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)

	if want := "Engine version: **`" + EngineVersion + "`**"; !strings.Contains(doc, want) {
		t.Errorf("catalog does not state %s", want)
	}
	if want := "currently `" + EngineVersion + "`"; !strings.Contains(doc, want) {
		t.Errorf("Versioning section does not state %s", want)
	}

	var ids []string
	for _, m := range regexp.MustCompile("(?m)^\\| `(R-[A-Z-]+(?:\\{n\\})?)` \\|").FindAllStringSubmatch(doc, -1) {
		ids = append(ids, m[1])
	}
	want := []string{"R-THR", "R-EXC-DUR-{n}", "R-EXC-CUM-{n}", "R-GAP-{n}", "R-MKT"}
	if !slices.Equal(ids, want) {
		t.Errorf("rule table IDs %v, want %v", ids, want)
	}

	refs := regexp.MustCompile("`(\\d{2}-[a-z0-9-]+\\.json)`").FindAllStringSubmatch(doc, -1)
	if len(refs) == 0 {
		t.Error("catalog cites no golden fixtures")
	}
	for _, m := range refs {
		if _, err := os.Stat("testdata/golden/" + m[1]); err != nil {
			t.Errorf("catalog cites %s: %v", m[1], err)
		}
	}
}
