// Command seed loads the fictional demo organizations and accounts.
//
// The password for every demo account comes from COLDTRACE_DEMO_PASSWORD
// (12+ characters). Seeding is refused in production, and in staging unless
// -allow-staging is given: the staging demo runs on the same fictional
// organizations, but nobody should get them there by accident.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/platform/config"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "coldtrace seed:", err)
		os.Exit(1)
	}
}

func run() error {
	allowStaging := flag.Bool("allow-staging", false, "also seed when COLDTRACE_ENV is staging (never production)")
	flag.Parse()

	cfg, err := config.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	if err := seedAllowed(cfg.Env, *allowStaging); err != nil {
		return err
	}
	if err := cfg.RequireDatabase(); err != nil {
		return err
	}
	password := os.Getenv("COLDTRACE_DEMO_PASSWORD")
	if password == "" {
		return errors.New("COLDTRACE_DEMO_PASSWORD: required (12+ characters, used for every demo account)")
	}
	if err := auth.ValidatePassword(password); err != nil {
		return fmt.Errorf("COLDTRACE_DEMO_PASSWORD: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := store.OpenPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := store.SeedDemo(ctx, pool, password, auth.DefaultPasswordParams); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	for _, u := range store.DemoUsers {
		for slug, roles := range u.Roles {
			fmt.Printf("%-30s %-14s %v\n", u.Email, slug, roles)
		}
	}
	return nil
}

// seedAllowed decides whether demo accounts may be created in env.
func seedAllowed(env string, allowStaging bool) error {
	switch {
	case env == "local" || env == "test":
		return nil
	case env == "staging" && allowStaging:
		return nil
	case env == "staging":
		return errors.New("demo accounts are seeded in staging only with -allow-staging")
	default:
		return fmt.Errorf("demo accounts are never seeded when COLDTRACE_ENV is %s", env)
	}
}
