package devices_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/devices"
	"github.com/montessantiago6810-design/coldtrace/internal/devices/devicetest"
)

var (
	org   = uuid.New()
	admin = uuid.New()
	today = time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
)

func newService() (*devices.Service, *devicetest.Store, *devicetest.Broker) {
	st, br := devicetest.NewStore(), devicetest.NewBroker()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return devices.NewService(st, br, func() time.Time { return today }, logger), st, br
}

func valid() devices.NewDevice {
	return devices.NewDevice{Serial: "LOG-0001", Kind: "sensor", DisplayName: "Reefer 7 probe", CalibrationDueOn: "2027-06-30"}
}

func TestCalibrationState(t *testing.T) {
	cases := map[string]string{
		"2026-12-02": devices.CalibrationOverdue,
		"2026-12-03": devices.CalibrationDueSoon, // due today: still usable today
		"2027-01-02": devices.CalibrationDueSoon, // exactly 30 days ahead
		"2027-01-03": devices.CalibrationOK,
	}
	for due, want := range cases {
		d, _ := time.Parse(time.DateOnly, due)
		if got := devices.CalibrationState(d, today); got != want {
			t.Errorf("due %s: %s, want %s", due, got, want)
		}
	}
}

func TestRegisterProvisionsBrokerAndHashesSecret(t *testing.T) {
	svc, st, br := newService()
	d, creds, err := svc.Register(context.Background(), org, admin, valid())
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if d.Status != devices.StatusActive || d.OrgID != org || d.CreatedBy != admin {
		t.Fatalf("device %+v", d)
	}
	if len(creds.Password) != 43 || creds.ClientID != creds.Username || len(creds.Topics) != 2 {
		t.Fatalf("credentials %+v", creds)
	}
	if st.CredentialHash(d.ID) != devices.HashSecret(creds.Password) {
		t.Fatal("stored hash does not match the issued secret")
	}
	if c := br.Clients[creds.Username]; c.Password != creds.Password {
		t.Fatal("broker client not created with the issued secret")
	}
}

func TestRegisterValidation(t *testing.T) {
	svc, st, _ := newService()
	in := devices.NewDevice{Serial: "-bad serial", Kind: "thermostat", DisplayName: "  ", CalibrationDueOn: "30/06/2027"}
	_, _, err := svc.Register(context.Background(), org, admin, in)
	var verr *devices.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v", err)
	}
	for _, f := range []string{"serial", "kind", "displayName", "calibrationDueOn"} {
		if verr.Fields[f] == "" {
			t.Errorf("no message for %s", f)
		}
	}
	far := valid()
	far.CalibrationDueOn = "2040-01-01"
	if _, _, err := svc.Register(context.Background(), org, admin, far); !errors.As(err, &verr) {
		t.Fatalf("far future date: err = %v", err)
	}
	past := valid()
	past.CalibrationDueOn = "2026-01-01"
	if _, _, err := svc.Register(context.Background(), org, admin, past); err != nil {
		t.Fatalf("an overdue device can still be registered: %v", err)
	}
	if st.Count() != 1 {
		t.Fatalf("count %d", st.Count())
	}
}

func TestRegisterDuplicateSerialPerOrg(t *testing.T) {
	svc, _, br := newService()
	ctx := context.Background()
	if _, _, err := svc.Register(ctx, org, admin, valid()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Register(ctx, org, admin, valid()); !errors.Is(err, devices.ErrDuplicate) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := svc.Register(ctx, uuid.New(), admin, valid()); err != nil {
		t.Fatalf("same serial in another org: %v", err)
	}
	if len(br.Clients) != 2 {
		t.Fatalf("broker clients %d", len(br.Clients))
	}
}

func TestRegisterBrokerFailureStoresNothing(t *testing.T) {
	svc, st, br := newService()
	br.Fail = errors.New("broker down")
	if _, _, err := svc.Register(context.Background(), org, admin, valid()); !errors.Is(err, devices.ErrBroker) {
		t.Fatalf("err = %v", err)
	}
	if st.Count() != 0 {
		t.Fatal("device stored without broker credentials")
	}
}

func TestRegisterCommitFailureRemovesBrokerClient(t *testing.T) {
	svc, st, br := newService()
	st.FailCommit = errors.New("commit failed")
	if _, _, err := svc.Register(context.Background(), org, admin, valid()); err == nil {
		t.Fatal("expected error")
	}
	if len(br.Clients) != 0 || st.Count() != 0 {
		t.Fatalf("left behind: %d broker clients, %d devices", len(br.Clients), st.Count())
	}
}

func TestRevoke(t *testing.T) {
	svc, _, br := newService()
	ctx := context.Background()
	d, _, _ := svc.Register(ctx, org, admin, valid())

	if _, err := svc.Revoke(ctx, uuid.New(), d.ID, admin); !errors.Is(err, devices.ErrNotFound) {
		t.Fatalf("other org: err = %v", err)
	}

	br.Fail = errors.New("broker down")
	if _, err := svc.Revoke(ctx, org, d.ID, admin); !errors.Is(err, devices.ErrBroker) {
		t.Fatalf("broker down: err = %v", err)
	}
	if got, _ := svc.Get(ctx, org, d.ID); got.Status != devices.StatusActive {
		t.Fatal("registry claims a revocation the broker did not apply")
	}

	br.Fail = nil
	got, err := svc.Revoke(ctx, org, d.ID, admin)
	if err != nil || got.Status != devices.StatusRevoked || got.RevokedAt == nil || *got.RevokedBy != admin {
		t.Fatalf("revoke: %+v, %v", got, err)
	}
	if br.Has(d.Identity()) {
		t.Fatal("broker client still exists")
	}
	if _, err := svc.Revoke(ctx, org, d.ID, admin); !errors.Is(err, devices.ErrAlreadyRevoked) {
		t.Fatalf("second revoke: err = %v", err)
	}
}
