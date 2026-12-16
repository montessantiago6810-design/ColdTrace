// Command changelog writes CHANGELOG.md from the --no-ff merges on main.
//
//	go run ./tools/changelog [-ref main] [-version-file VERSION] [-o CHANGELOG.md]
//
// Merges are grouped under the oldest v* tag containing them; merges no tag
// contains yet are listed under the version in VERSION. Run it from the
// repository root (make changelog). It lives outside cmd/ so it is not built
// into the release images.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/release"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "changelog:", err)
		os.Exit(1)
	}
}

func run() error {
	ref := flag.String("ref", "HEAD", "commit whose first-parent history is listed")
	versionFile := flag.String("version-file", "VERSION", "file holding the next version")
	out := flag.String("o", "", "output file (default stdout)")
	flag.Parse()

	raw, err := os.ReadFile(*versionFile)
	if err != nil {
		return err
	}
	next := strings.TrimSpace(string(raw))
	if next == "" {
		return fmt.Errorf("%s is empty", *versionFile)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	lines, err := git(ctx, "log", "--first-parent", "--merges", "--format=%h%x1f%cs%x1f%s", *ref)
	if err != nil {
		return err
	}
	var merges []release.Merge
	for _, line := range lines {
		m, err := release.ParseMergeLine(line)
		if err != nil {
			return err
		}
		subjects, err := git(ctx, "log", "--reverse", "--no-merges", "--format=%s", m.Hash+"^1.."+m.Hash+"^2")
		if err != nil {
			return err
		}
		m.Commits = subjects
		merges = append(merges, m)
	}

	tagged, err := tagsContaining(ctx)
	if err != nil {
		return err
	}
	text, err := release.Render(release.Group(merges, tagged, next))
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = os.Stdout.WriteString(text)
		return err
	}
	return os.WriteFile(*out, []byte(text), 0o644) //nolint:gosec // a public document
}

// tagsContaining maps each merge hash to the oldest v* tag that contains it.
func tagsContaining(ctx context.Context) (map[string]string, error) {
	tags, err := git(ctx, "tag", "--list", "v*", "--sort=creatordate")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, tag := range tags {
		hashes, err := git(ctx, "log", "--first-parent", "--merges", "--format=%h", tag)
		if err != nil {
			return nil, err
		}
		for _, h := range hashes {
			if _, ok := out[h]; !ok {
				out[h] = tag
			}
		}
	}
	return out, nil
}

// git runs git with args and returns the non-empty output lines.
func git(ctx context.Context, args ...string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // fixed binary; arguments come from git itself
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
		}
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines, nil
}
