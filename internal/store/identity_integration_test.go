//go:build integration

package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
	"github.com/montessantiago6810-design/coldtrace/internal/broker"
	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/devices/devicetest"
	"github.com/montessantiago6810-design/coldtrace/internal/store"
	"github.com/montessantiago6810-design/coldtrace/internal/store/db"
)

var fastParams = auth.PasswordParams{MemoryKiB: 64, Time: 1, Threads: 1}

const demoPassword = "demo password 2026"

func seeded(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, _ := migratedPool(t)
	if err := store.SeedDemo(context.Background(), pool, demoPassword, fastParams); err != nil {
		t.Fatalf("SeedDemo: %v", err)
	}
	return pool
}

func wantConstraint(t *testing.T, err error, name string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || (pgErr.ConstraintName != name && name != "") {
		t.Fatalf("err = %v, want violation of %q", err, name)
	}
}

func TestSeedDemoIsIdempotent(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	if err := store.SeedDemo(ctx, pool, "another demo password", fastParams); err != nil {
		t.Fatalf("second SeedDemo: %v", err)
	}
	var users, members, orgs int
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&users)
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM memberships").Scan(&members)
	_ = pool.QueryRow(ctx, "SELECT count(*) FROM organizations").Scan(&orgs)
	if users != len(store.DemoUsers) || members != len(store.DemoUsers) || orgs != len(store.DemoOrgs) {
		t.Fatalf("users=%d members=%d orgs=%d", users, members, orgs)
	}
	svc := auth.NewService(store.NewAuthStore(pool), auth.DefaultPolicy, fastParams, nil)
	if _, err := svc.Login(ctx, "dana@nordic-pharma.example", demoPassword); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := svc.Login(ctx, "dana@nordic-pharma.example", "another demo password"); err != nil {
		t.Fatalf("new password: %v", err)
	}
}

func TestSessionsOnPostgres(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	now := time.Now()
	clock := func() time.Time { return now }
	authStore := store.NewAuthStore(pool)
	svc := auth.NewService(authStore, auth.Policy{MaxAge: 12 * time.Hour, IdleTimeout: 2 * time.Hour, TouchInterval: time.Minute}, fastParams, clock)

	issued, err := svc.Login(ctx, "Devi@Nordic-Pharma.example", demoPassword)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	var stored []byte
	if err := pool.QueryRow(ctx, "SELECT token_hash FROM sessions").Scan(&stored); err != nil || len(stored) != 32 {
		t.Fatalf("stored token hash: %x, %v", stored, err)
	}
	if string(stored) == issued.Token {
		t.Fatal("raw token stored")
	}

	now = now.Add(90 * time.Minute)
	p, err := svc.Authenticate(ctx, issued.Token)
	if err != nil || !p.CheckCSRF(issued.CSRFToken) {
		t.Fatalf("Authenticate: %v", err)
	}
	now = now.Add(90 * time.Minute) // touched 90 min ago: still live
	if _, err := svc.Authenticate(ctx, issued.Token); err != nil {
		t.Fatalf("touch did not extend the idle window: %v", err)
	}
	now = now.Add(2*time.Hour + time.Second)
	if _, err := svc.Authenticate(ctx, issued.Token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("idle session: %v", err)
	}

	issued2, _ := svc.Login(ctx, "devi@nordic-pharma.example", demoPassword)
	p2, _ := svc.Authenticate(ctx, issued2.Token)
	if err := svc.Logout(ctx, p2); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, issued2.Token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("revoked session: %v", err)
	}

	issued3, _ := svc.Login(ctx, "devi@nordic-pharma.example", demoPassword)
	if _, err := pool.Exec(ctx, "UPDATE users SET disabled_at = now() WHERE email = 'devi@nordic-pharma.example'"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, issued3.Token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("disabled user's session: %v", err)
	}
}

func TestMembershipsOnPostgres(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	st := store.NewAuthStore(pool)
	felix, err := st.UserByEmail(ctx, "felix@fresh-fleet.example")
	if err != nil {
		t.Fatal(err)
	}
	mems, err := st.Memberships(ctx, felix.ID)
	if err != nil || len(mems) != 1 || mems[0].OrgSlug != "fresh-fleet" || len(mems[0].Roles) != 2 {
		t.Fatalf("memberships %+v, %v", mems, err)
	}
	if _, err := st.Membership(ctx, felix.ID, "nordic-pharma"); !errors.Is(err, auth.ErrNotMember) {
		t.Fatalf("cross-org membership: %v", err)
	}
	members, err := st.OrgMembers(ctx, mems[0].OrgID)
	if err != nil || len(members) != 1 || members[0].Email != "felix@fresh-fleet.example" {
		t.Fatalf("members %+v, %v", members, err)
	}
}

func TestIdentityConstraints(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	q := db.New(pool)
	hash, _ := auth.HashPassword(demoPassword, fastParams)
	org, _ := q.GetOrganizationBySlug(ctx, "nordic-pharma")
	user, _ := q.GetUserByEmail(ctx, "dana@nordic-pharma.example")

	_, err := q.CreateUser(ctx, db.CreateUserParams{Email: "Mixed@Case.example", DisplayName: "X", PasswordHash: hash})
	wantConstraint(t, err, "users_email_format")
	_, err = q.CreateUser(ctx, db.CreateUserParams{Email: "dana@nordic-pharma.example", DisplayName: "X", PasswordHash: hash})
	wantConstraint(t, err, "users_email_key")
	_, err = q.CreateUser(ctx, db.CreateUserParams{Email: "plain@x.example", DisplayName: "X", PasswordHash: "plaintext"})
	wantConstraint(t, err, "users_password_hash_format")

	for _, roles := range [][]string{{}, {"admin"}, {"dispatcher", "root"}} {
		_, err = q.UpsertMembership(ctx, db.UpsertMembershipParams{OrgID: org.ID, UserID: user.ID, Roles: roles})
		wantConstraint(t, err, "memberships_roles_known")
	}

	err = q.CreateSession(ctx, db.CreateSessionParams{TokenHash: []byte("short"), UserID: user.ID, CsrfHash: make([]byte, 32), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)})
	wantConstraint(t, err, "sessions_token_hash_len")
	err = q.CreateSession(ctx, db.CreateSessionParams{TokenHash: make([]byte, 32), UserID: user.ID, CsrfHash: make([]byte, 32), CreatedAt: time.Now(), ExpiresAt: time.Now().Add(-time.Hour)})
	wantConstraint(t, err, "sessions_expiry_after_start")
}

func newDeviceService(pool *pgxpool.Pool, prov broker.Provisioner) *devices.Service {
	return devices.NewService(store.NewDeviceStore(pool), prov, nil, nil)
}

func TestDeviceRegistryOnPostgres(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	q := db.New(pool)
	nordic, _ := q.GetOrganizationBySlug(ctx, "nordic-pharma")
	fresh, _ := q.GetOrganizationBySlug(ctx, "fresh-fleet")
	devi, _ := q.GetUserByEmail(ctx, "devi@nordic-pharma.example")
	br := devicetest.NewBroker()
	svc := newDeviceService(pool, br)

	in := devices.NewDevice{Serial: "LOG-0001", Kind: "sensor", DisplayName: "Reefer 7 probe", CalibrationDueOn: "2027-06-30"}
	d, creds, err := svc.Register(ctx, nordic.ID, devi.ID, in)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if d.CalibrationDueOn.Format(time.DateOnly) != "2027-06-30" {
		t.Fatalf("due date round trip: %v", d.CalibrationDueOn)
	}
	var hash []byte
	_ = pool.QueryRow(ctx, "SELECT credential_hash FROM devices WHERE id = $1", d.ID).Scan(&hash)
	if want := devices.HashSecret(creds.Password); string(hash) != string(want[:]) {
		t.Fatal("stored credential hash does not match")
	}

	if _, _, err := svc.Register(ctx, nordic.ID, devi.ID, in); !errors.Is(err, devices.ErrDuplicate) {
		t.Fatalf("duplicate serial: %v", err)
	}
	if _, err := svc.Get(ctx, fresh.ID, d.ID); !errors.Is(err, devices.ErrNotFound) {
		t.Fatalf("cross-org get: %v", err)
	}
	if _, err := svc.Revoke(ctx, fresh.ID, d.ID, devi.ID); !errors.Is(err, devices.ErrNotFound) {
		t.Fatalf("cross-org revoke: %v", err)
	}

	// Broker failure rolls the registration back.
	br.Fail = errors.New("broker down")
	in2 := in
	in2.Serial = "LOG-0002"
	if _, _, err := svc.Register(ctx, nordic.ID, devi.ID, in2); !errors.Is(err, devices.ErrBroker) {
		t.Fatalf("broker down: %v", err)
	}
	if list, _ := svc.List(ctx, nordic.ID); len(list) != 1 {
		t.Fatalf("devices after failed registration: %d", len(list))
	}
	if _, err := svc.Revoke(ctx, nordic.ID, d.ID, devi.ID); !errors.Is(err, devices.ErrBroker) {
		t.Fatalf("revoke with broker down: %v", err)
	}
	if got, _ := svc.Get(ctx, nordic.ID, d.ID); got.Status != devices.StatusActive {
		t.Fatal("revocation committed although the broker refused")
	}
	br.Fail = nil

	// Concurrent revocations: exactly one wins.
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Revoke(ctx, nordic.ID, d.ID, devi.ID)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok, already := 0, 0
	for err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, devices.ErrAlreadyRevoked):
			already++
		default:
			t.Errorf("unexpected: %v", err)
		}
	}
	if ok != 1 || already != 7 {
		t.Fatalf("ok=%d already=%d", ok, already)
	}
}

func TestDeviceGuardTrigger(t *testing.T) {
	pool := seeded(t)
	ctx := context.Background()
	q := db.New(pool)
	nordic, _ := q.GetOrganizationBySlug(ctx, "nordic-pharma")
	fresh, _ := q.GetOrganizationBySlug(ctx, "fresh-fleet")
	devi, _ := q.GetUserByEmail(ctx, "devi@nordic-pharma.example")
	svc := newDeviceService(pool, devicetest.NewBroker())
	d, _, err := svc.Register(ctx, nordic.ID, devi.ID, devices.NewDevice{Serial: "GW-1", Kind: "gateway", DisplayName: "Truck 12", CalibrationDueOn: "2027-01-31"})
	if err != nil {
		t.Fatal(err)
	}

	_, err = pool.Exec(ctx, "UPDATE devices SET org_id = $1 WHERE id = $2", fresh.ID, d.ID)
	wantConstraint(t, err, "")
	_, err = pool.Exec(ctx, "UPDATE devices SET serial = 'GW-2' WHERE id = $1", d.ID)
	wantConstraint(t, err, "")
	_, err = pool.Exec(ctx, "UPDATE devices SET status = 'revoked' WHERE id = $1", d.ID)
	wantConstraint(t, err, "devices_revocation_consistent")
	_, err = pool.Exec(ctx, "UPDATE devices SET credential_hash = 'x' WHERE id = $1", d.ID)
	wantConstraint(t, err, "devices_credential_hash_len")

	if _, err := svc.Revoke(ctx, nordic.ID, d.ID, devi.ID); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, "UPDATE devices SET status = 'active', revoked_at = NULL, revoked_by = NULL WHERE id = $1", d.ID)
	wantConstraint(t, err, "")
	_, err = pool.Exec(ctx, "UPDATE devices SET display_name = 'renamed' WHERE id = $1", d.ID)
	wantConstraint(t, err, "")

	for _, bad := range []struct{ serial, kind, constraint string }{
		{"-x", "sensor", "devices_serial_format"},
		{"OK-1", "thermostat", "devices_kind_known"},
	} {
		_, err := q.CreateDevice(ctx, db.CreateDeviceParams{
			OrgID: nordic.ID, Serial: bad.serial, Kind: bad.kind, DisplayName: "x",
			CalibrationDueOn: time.Now(), CredentialHash: make([]byte, 32), CreatedBy: devi.ID,
		})
		wantConstraint(t, err, bad.constraint)
	}
}
