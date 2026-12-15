package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/auth/authtest"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func setup(t *testing.T) (*auth.Service, *authtest.Store, *clock) {
	t.Helper()
	st := authtest.NewStore()
	st.AddOrg("nordic-pharma", "Nordic Pharma")
	st.AddUser("dana@example.test", "Dana", "correct horse battery", map[string][]auth.Role{"nordic-pharma": {auth.RoleDispatcher}})
	c := &clock{t: time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)}
	policy := auth.Policy{MaxAge: 12 * time.Hour, IdleTimeout: 2 * time.Hour, TouchInterval: time.Minute}
	return auth.NewService(st, policy, authtest.FastParams, c.now), st, c
}

func TestLoginAndAuthenticate(t *testing.T) {
	svc, _, _ := setup(t)
	ctx := context.Background()

	issued, err := svc.Login(ctx, "  Dana@Example.TEST ", "correct horse battery")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if len(issued.Token) != 43 || len(issued.CSRFToken) != 43 || issued.Token == issued.CSRFToken {
		t.Fatalf("tokens: %q / %q", issued.Token, issued.CSRFToken)
	}
	p, err := svc.Authenticate(ctx, issued.Token)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if p.Email != "dana@example.test" || !p.CheckCSRF(issued.CSRFToken) || p.CheckCSRF(issued.Token) || p.CheckCSRF("") {
		t.Fatalf("principal %+v", p)
	}
}

func TestLoginFailuresLookAlike(t *testing.T) {
	svc, st, _ := setup(t)
	ctx := context.Background()
	st.AddUser("off@example.test", "Off", "correct horse battery", nil)
	st.Disable("off@example.test")

	for name, c := range map[string][2]string{
		"wrong password": {"dana@example.test", "wrong horse battery"},
		"unknown email":  {"nobody@example.test", "correct horse battery"},
		"disabled user":  {"off@example.test", "correct horse battery"},
		"huge password":  {"dana@example.test", strings.Repeat("x", 10_000)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.Login(ctx, c[0], c[1]); !errors.Is(err, auth.ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials", err)
			}
		})
	}
	if st.SessionCount() != 0 {
		t.Fatal("a failed login created a session")
	}
}

func TestSessionExpiry(t *testing.T) {
	ctx := context.Background()

	t.Run("idle timeout", func(t *testing.T) {
		svc, _, c := setup(t)
		issued, _ := svc.Login(ctx, "dana@example.test", "correct horse battery")
		c.advance(90 * time.Minute)
		if _, err := svc.Authenticate(ctx, issued.Token); err != nil {
			t.Fatalf("within idle window: %v", err)
		}
		c.advance(90 * time.Minute) // 90 min after the last use
		if _, err := svc.Authenticate(ctx, issued.Token); err != nil {
			t.Fatalf("use refreshed the idle window: %v", err)
		}
		c.advance(2 * time.Hour)
		if _, err := svc.Authenticate(ctx, issued.Token); !errors.Is(err, auth.ErrNoSession) {
			t.Fatalf("idle session: err = %v", err)
		}
	})

	t.Run("absolute expiry", func(t *testing.T) {
		svc, _, c := setup(t)
		issued, _ := svc.Login(ctx, "dana@example.test", "correct horse battery")
		for range 12 {
			c.advance(time.Hour)
			_, _ = svc.Authenticate(ctx, issued.Token)
		}
		if _, err := svc.Authenticate(ctx, issued.Token); !errors.Is(err, auth.ErrNoSession) {
			t.Fatalf("12 h old session: err = %v", err)
		}
	})

	t.Run("logout", func(t *testing.T) {
		svc, _, _ := setup(t)
		issued, _ := svc.Login(ctx, "dana@example.test", "correct horse battery")
		p, _ := svc.Authenticate(ctx, issued.Token)
		if err := svc.Logout(ctx, p); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Authenticate(ctx, issued.Token); !errors.Is(err, auth.ErrNoSession) {
			t.Fatalf("after logout: err = %v", err)
		}
	})

	t.Run("disabled after login", func(t *testing.T) {
		svc, st, _ := setup(t)
		issued, _ := svc.Login(ctx, "dana@example.test", "correct horse battery")
		st.Disable("dana@example.test")
		if _, err := svc.Authenticate(ctx, issued.Token); !errors.Is(err, auth.ErrNoSession) {
			t.Fatalf("disabled user: err = %v", err)
		}
	})
}

func TestAuthenticateRejectsMalformedTokens(t *testing.T) {
	svc, _, _ := setup(t)
	for _, tok := range []string{"", "abc", strings.Repeat("A", 43), strings.Repeat("!", 43), strings.Repeat("A", 44)} {
		if _, err := svc.Authenticate(context.Background(), tok); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("token %q: err = %v", tok, err)
		}
	}
}

func TestMembership(t *testing.T) {
	svc, st, _ := setup(t)
	st.AddOrg("fresh-fleet", "Fresh Fleet")
	ctx := context.Background()
	issued, _ := svc.Login(ctx, "dana@example.test", "correct horse battery")

	m, err := svc.Membership(ctx, issued.Principal, "nordic-pharma")
	if err != nil || m.Roles[0] != auth.RoleDispatcher {
		t.Fatalf("member: %+v, %v", m, err)
	}
	for _, slug := range []string{"fresh-fleet", "no-such-org"} {
		if _, err := svc.Membership(ctx, issued.Principal, slug); !errors.Is(err, auth.ErrNotMember) {
			t.Errorf("%s: err = %v, want ErrNotMember", slug, err)
		}
	}
}

func TestReauthenticate(t *testing.T) {
	svc, st, _ := setup(t)
	ctx := context.Background()
	issued, err := svc.Login(ctx, "dana@example.test", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	p := issued.Principal
	if err := svc.Reauthenticate(ctx, p, "correct horse battery"); err != nil {
		t.Fatalf("right password: %v", err)
	}
	for name, pw := range map[string]string{
		"wrong password": "wrong horse battery",
		"empty":          "",
		"huge password":  strings.Repeat("x", 10_000),
	} {
		t.Run(name, func(t *testing.T) {
			if err := svc.Reauthenticate(ctx, p, pw); !errors.Is(err, auth.ErrInvalidCredentials) {
				t.Fatalf("err = %v, want ErrInvalidCredentials", err)
			}
		})
	}
	t.Run("zero principal", func(t *testing.T) {
		if err := svc.Reauthenticate(ctx, auth.Principal{Email: p.Email}, "correct horse battery"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("disabled since sign-in", func(t *testing.T) {
		st.Disable("dana@example.test")
		if err := svc.Reauthenticate(ctx, p, "correct horse battery"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Fatalf("err = %v", err)
		}
	})
}
