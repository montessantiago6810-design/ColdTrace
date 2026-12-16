package release

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/montessantiago6810-design/coldtrace/internal/ai"
	"github.com/montessantiago6810-design/coldtrace/internal/cases"
	"github.com/montessantiago6810-design/coldtrace/internal/rules"
)

const root = "../.."

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func version(t *testing.T) string {
	t.Helper()
	v := strings.TrimSpace(read(t, "VERSION"))
	if !regexp.MustCompile(`^\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$`).MatchString(v) {
		t.Fatalf("VERSION %q is not MAJOR.MINOR.PATCH[-rc.N]", v)
	}
	return v
}

func TestVersionsAgree(t *testing.T) {
	v := version(t)

	var pkg struct{ Version string }
	if err := json.Unmarshal([]byte(read(t, "web/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != v {
		t.Errorf("web/package.json version %q, VERSION %q", pkg.Version, v)
	}
	if want := "Version: `" + v + "`"; !strings.Contains(read(t, "docs/release/v1-scope.md"), want) {
		t.Errorf("docs/release/v1-scope.md does not say %s", want)
	}
	if !regexp.MustCompile(`(?m)^## ` + regexp.QuoteMeta(v) + ` — \d{4}-\d{2}-\d{2}$`).MatchString(read(t, "CHANGELOG.md")) {
		t.Errorf("CHANGELOG.md has no section for %s (run make changelog)", v)
	}
	// Images report the version: the Go build stamps main.version from VERSION.
	if !strings.Contains(read(t, "Dockerfile"), "-X main.version=") {
		t.Error("Dockerfile does not stamp main.version")
	}
}

// section returns the text between <!-- name:start --> and <!-- name:end -->.
func section(t *testing.T, doc, name string) (before, body, after string) {
	t.Helper()
	start, end := "<!-- "+name+":start -->\n", "<!-- "+name+":end -->"
	i, j := strings.Index(doc, start), strings.Index(doc, end)
	if i < 0 || j < i {
		t.Fatalf("v1-scope.md: %s markers missing", name)
	}
	return doc[:i+len(start)], doc[i+len(start) : j], doc[j:]
}

func dirNames(t *testing.T, dir string, keep func(os.DirEntry) bool) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if keep(e) {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out
}

// TestScopeListsMatchTheCode keeps the binaries, latest migration and
// versioned formats in docs/release/v1-scope.md equal to the repository.
// RELEASE_SCOPE_WRITE=1 rewrites the lists.
func TestScopeListsMatchTheCode(t *testing.T) {
	var binaries strings.Builder
	for _, name := range dirNames(t, "cmd", os.DirEntry.IsDir) {
		binaries.WriteString("- `coldtrace-" + name + "` (`cmd/" + name + "`)\n")
	}

	migrations := dirNames(t, "internal/store/migrations", func(e os.DirEntry) bool {
		return !e.IsDir() && strings.HasSuffix(e.Name(), ".sql")
	})
	if len(migrations) == 0 {
		t.Fatal("no migrations")
	}
	migration := "- `" + migrations[len(migrations)-1] + "`\n"

	formats := "" +
		"- rule engine `" + rules.EngineVersion + "`\n" +
		"- case facts envelope `" + ai.EnvelopeFormat + "`\n" +
		"- incident summary prompt `" + ai.PromptVersion + "`\n" +
		"- shipment filter prompt `" + ai.FilterPromptVersion + "`\n" +
		"- disposition record `" + cases.DispositionRecordFormat + "`\n"

	const path = "docs/release/v1-scope.md"
	doc := read(t, path)
	for _, s := range []struct{ name, want string }{
		{"binaries", binaries.String()},
		{"migration", migration},
		{"formats", formats},
	} {
		before, got, after := section(t, doc, s.name)
		if os.Getenv("RELEASE_SCOPE_WRITE") == "1" {
			doc = before + s.want + after
			continue
		}
		if got != s.want {
			t.Errorf("%s in %s differ from the code.\nIn the document:\n%s\nIn the code:\n%s", s.name, path, got, s.want)
		}
	}
	if os.Getenv("RELEASE_SCOPE_WRITE") == "1" {
		if err := os.WriteFile(filepath.Join(root, path), []byte(doc), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
