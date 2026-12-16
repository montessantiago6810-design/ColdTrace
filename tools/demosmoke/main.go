// Command demosmoke checks a deployed ColdTrace dashboard from the outside
// (internal/demosmoke): liveness, security headers, API health and version,
// demo sign-in, the board and its change stream, live ingestion, sign-out.
//
//	DEMO_WEB_URL=https://demo.example DEMO_SMOKE_PASSWORD=… go run ./tools/demosmoke [-json]
//
// Settings come from flags or the environment: DEMO_WEB_URL, DEMO_SMOKE_EMAIL
// (default the demo dispatcher), DEMO_SMOKE_PASSWORD, DEMO_EXPECT_VERSION.
// Exit status: 0 every check passed, 1 a check failed, 2 bad configuration.
// The password is never printed. It lives outside cmd/ so it is not built
// into the release images.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/demosmoke"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("demosmoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	email := getenv("DEMO_SMOKE_EMAIL")
	if email == "" {
		email = demosmoke.DefaultEmail
	}
	cfg := demosmoke.Config{Password: getenv("DEMO_SMOKE_PASSWORD")}
	fs.StringVar(&cfg.WebURL, "url", getenv("DEMO_WEB_URL"), "dashboard origin (DEMO_WEB_URL)")
	fs.StringVar(&cfg.Email, "email", email, "demo account with shipments:read and pipeline:read (DEMO_SMOKE_EMAIL)")
	fs.StringVar(&cfg.ExpectVersion, "expect-version", getenv("DEMO_EXPECT_VERSION"), "version the API must report (DEMO_EXPECT_VERSION)")
	fs.BoolVar(&cfg.AllowHTTP, "allow-http", false, "allow a plain http:// origin (local runs)")
	fs.BoolVar(&cfg.AllowIdleIngest, "allow-idle-ingest", false, "pass when no readings are arriving")
	fs.DurationVar(&cfg.Timeout, "timeout", 20*time.Second, "per-request timeout")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	report, err := demosmoke.Run(ctx, cfg, http.DefaultTransport)
	if err != nil {
		fmt.Fprintln(stderr, "demosmoke:", err)
		if errors.Is(err, demosmoke.ErrConfig) {
			return 2
		}
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		for _, c := range report.Checks {
			mark := "ok  "
			if !c.OK {
				mark = "FAIL"
			}
			fmt.Fprintf(stdout, "%s %-16s %s\n", mark, c.Name, c.Detail)
		}
	}
	if !report.OK {
		return 1
	}
	return 0
}
