package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/auth"
)

// OutboxEvent is one unpublished row of outbox_events.
type OutboxEvent struct {
	ID            int64
	OrgID         uuid.UUID
	Type          string
	AggregateType string
	AggregateID   uuid.UUID
	Payload       json.RawMessage
	CreatedAt     time.Time
}

// Outbox event types written by the evaluator and this package.
const (
	TypeAlertOpened       = "alert.opened"
	TypeAlertEscalated    = "alert.escalated"
	TypeAlertAcknowledged = "alert.acknowledged"
	TypeAlertResolved     = "alert.resolved"
	TypePostCloseData     = "shipment.post_close_data"
)

// Recipient is a member who receives a notification.
type Recipient struct {
	Email string
	Name  string
}

// Notification is one message to send for one outbox event.
type Notification struct {
	EventID   int64
	OrgID     uuid.UUID
	Type      string
	CreatedAt time.Time
	Subject   string
	Body      string
	To        []Recipient
}

// Notifier delivers notifications. Send must be safe to repeat for the
// same EventID: the relay publishes at least once.
type Notifier interface {
	Send(ctx context.Context, n Notification) error
}

// RelayStore is what the relay needs from the database
// (store.AlertStore).
type RelayStore interface {
	// PublishPending locks up to limit unpublished events (oldest first,
	// skipping rows another relay holds), calls handle for each and marks
	// published the ones handle accepted, in one transaction. Events
	// handle refused stay unpublished for the next pass.
	PublishPending(ctx context.Context, limit int, now time.Time, handle func(context.Context, OutboxEvent) error) (int, error)
	// Recipients lists the organization's members holding any of roles
	// (enabled accounts only), ordered by email.
	Recipients(ctx context.Context, orgID uuid.UUID, roles []auth.Role) ([]Recipient, error)
	Get(ctx context.Context, orgID, id uuid.UUID) (Detail, error)
	ShipmentReference(ctx context.Context, orgID, shipmentID uuid.UUID) (string, error)
}

// Relay turns outbox events into notifications.
type Relay struct {
	store    RelayStore
	notifier Notifier
	logger   *slog.Logger
}

// NewRelay returns a relay. logger nil discards.
func NewRelay(s RelayStore, n Notifier, logger *slog.Logger) *Relay {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Relay{store: s, notifier: n, logger: logger}
}

// RunOnce publishes up to limit pending events and returns how many were
// published. Errors of single events are joined; those events are retried
// on the next pass.
func (r *Relay) RunOnce(ctx context.Context, limit int, now time.Time) (int, error) {
	var errs []error
	n, err := r.store.PublishPending(ctx, limit, now, func(ctx context.Context, ev OutboxEvent) error {
		if err := r.handle(ctx, ev); err != nil {
			r.logger.Warn("notification failed; will retry", slog.Int64("event_id", ev.ID), slog.String("type", ev.Type), slog.Any("error", err))
			errs = append(errs, fmt.Errorf("event %d: %w", ev.ID, err))
			return err
		}
		return nil
	})
	if err != nil {
		errs = append(errs, err)
	}
	return n, errors.Join(errs...)
}

func (r *Relay) handle(ctx context.Context, ev OutboxEvent) error {
	n, ok, err := r.compose(ctx, ev)
	if err != nil || !ok {
		return err
	}
	if len(n.To) == 0 {
		r.logger.Warn("notification has no recipients", slog.Int64("event_id", ev.ID), slog.String("type", ev.Type),
			slog.String("org_id", ev.OrgID.String()))
		return nil
	}
	return r.notifier.Send(ctx, n)
}

type alertPayload struct {
	AlertID uuid.UUID `json:"alertId"`
	Level   int       `json:"level"`
}

type postClosePayload struct {
	ShipmentID      uuid.UUID `json:"shipmentId"`
	DeviceID        uuid.UUID `json:"deviceId"`
	FirstReceivedAt time.Time `json:"firstReceivedAt"`
}

// compose builds the notification of an event; ok is false for events
// that notify nobody (acknowledged, resolved, unknown types).
func (r *Relay) compose(ctx context.Context, ev OutboxEvent) (Notification, bool, error) {
	n := Notification{EventID: ev.ID, OrgID: ev.OrgID, Type: ev.Type, CreatedAt: ev.CreatedAt}
	var roles []auth.Role
	switch ev.Type {
	case TypeAlertOpened, TypeAlertEscalated:
		var p alertPayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil || p.AlertID == uuid.Nil {
			return n, false, fmt.Errorf("decode %s payload: %w", ev.Type, errors.Join(err, errors.New("alertId missing")))
		}
		a, err := r.store.Get(ctx, ev.OrgID, p.AlertID)
		if err != nil {
			return n, false, fmt.Errorf("load alert: %w", err)
		}
		if ev.Type == TypeAlertEscalated && a.Status != StatusOpen {
			// Acknowledged between the escalation and its delivery: the
			// people it would wake up are no longer needed.
			r.logger.Info("escalation not sent: alert no longer open", slog.Int64("event_id", ev.ID),
				slog.String("alert_id", a.ID.String()), slog.String("status", string(a.Status)))
			return n, false, nil
		}
		level := 0
		if ev.Type == TypeAlertEscalated {
			level = p.Level
		}
		roles = RolesFor(level)
		n.Subject, n.Body = alertMessage(a.Alert, ev.Type, level)
	case TypePostCloseData:
		var p postClosePayload
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return n, false, fmt.Errorf("decode %s payload: %w", ev.Type, err)
		}
		ref, err := r.store.ShipmentReference(ctx, ev.OrgID, p.ShipmentID)
		if err != nil {
			return n, false, fmt.Errorf("load shipment: %w", err)
		}
		roles = []auth.Role{auth.RoleQualityReviewer}
		n.Subject = "[ColdTrace] Readings arrived after shipment " + ref + " was closed"
		n.Body = strings.Join([]string{
			"Readings measured during shipment " + ref + " arrived after it was closed.",
			"They were not part of its final evaluation. Review them before relying on the closed record.",
			"",
			"Shipment: " + ref + " (" + p.ShipmentID.String() + ")",
			"Device: " + p.DeviceID.String(),
			"First late reading received: " + p.FirstReceivedAt.UTC().Format(time.RFC3339),
		}, "\n")
	default:
		return n, false, nil
	}
	to, err := r.store.Recipients(ctx, ev.OrgID, roles)
	if err != nil {
		return n, false, fmt.Errorf("recipients: %w", err)
	}
	n.To = to
	return n, true, nil
}

// RuleText describes an alert's rule in words.
func RuleText(a Alert) string {
	switch a.Rule {
	case "excursion_duration":
		if a.Direction == "low" {
			return "temperature below range for too long"
		}
		return "temperature above range for too long"
	case "cumulative_duration":
		return "too much total time out of range"
	case "data_gap":
		return "sensor data missing"
	case "mean_kinetic_temperature":
		return "mean kinetic temperature over the limit"
	}
	return a.Rule
}

func alertMessage(a Alert, typ string, level int) (subject, body string) {
	what := RuleText(a)
	subject = "[ColdTrace] Alert: " + what + " on " + a.ShipmentReference
	lead := "A new alert was opened and needs someone to acknowledge it."
	if typ == TypeAlertEscalated {
		subject = "[ColdTrace] Escalated (level " + strconv.Itoa(level) + "): " + what + " on " + a.ShipmentReference
		lead = "Nobody has acknowledged this alert since " + a.OpenedAt.UTC().Format(time.RFC3339) +
			". You are receiving it because it reached escalation level " + strconv.Itoa(level) + "."
	}
	lines := []string{
		lead,
		"",
		"Rule: " + a.RuleID + " (" + what + ")",
		"Shipment: " + a.ShipmentReference + " (" + a.ShipmentID.String() + ")",
		"Device: " + a.DeviceSerial + " (" + a.DeviceID.String() + ")",
		"Episode: " + a.EpisodeStart.UTC().Format(time.RFC3339) + " to " + a.EpisodeEnd.UTC().Format(time.RFC3339),
	}
	if a.ObservedMs != nil && a.LimitMs != nil {
		lines = append(lines, "Observed: "+minutes(*a.ObservedMs)+" (limit "+minutes(*a.LimitMs)+")")
	}
	if a.MKTCMilli != nil {
		lines = append(lines, "Mean kinetic temperature: "+milliC(*a.MKTCMilli))
	}
	lines = append(lines, "Alert: "+a.ID.String(), "", "Acknowledge it in ColdTrace to stop further escalation.")
	return subject, strings.Join(lines, "\n")
}

// minutes renders a duration in minutes with at most one decimal.
func minutes(ms int64) string {
	return strings.TrimSuffix(strconv.FormatFloat(float64(ms)/60000, 'f', 1, 64), ".0") + " min"
}

func milliC(v int32) string {
	return strconv.FormatFloat(float64(v)/1000, 'f', 3, 64) + " °C"
}

// LogNotifier writes one log line per notification. It is the default
// adapter: nothing leaves the process. Addresses are not logged.
type LogNotifier struct {
	Logger *slog.Logger
}

// Send implements Notifier.
func (l LogNotifier) Send(_ context.Context, n Notification) error {
	l.Logger.Info("notification", slog.Int64("event_id", n.EventID), slog.String("type", n.Type),
		slog.String("org_id", n.OrgID.String()), slog.String("subject", n.Subject), slog.Int("recipients", len(n.To)))
	return nil
}

// Mailbox is an email sandbox: every notification becomes one RFC 5322
// message file <event id>.eml in Dir instead of being sent. A repeated
// delivery of the same event replaces the same file.
type Mailbox struct {
	Dir  string
	From string
}

// NewMailbox creates dir (0700) and returns the sandbox.
func NewMailbox(dir string) (*Mailbox, error) {
	if dir == "" {
		return nil, errors.New("alerts: mailbox directory required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("alerts: mailbox directory: %w", err)
	}
	return &Mailbox{Dir: dir, From: "ColdTrace <alerts@coldtrace.invalid>"}, nil
}

// Send implements Notifier.
func (m *Mailbox) Send(_ context.Context, n Notification) error {
	name := filepath.Join(m.Dir, strconv.FormatInt(n.EventID, 10)+".eml")
	tmp, err := os.CreateTemp(m.Dir, ".tmp-*.eml")
	if err != nil {
		return fmt.Errorf("mailbox: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(Message(n, m.From)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mailbox: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("mailbox: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("mailbox: %w", err)
	}
	if err := os.Rename(tmp.Name(), name); err != nil {
		return fmt.Errorf("mailbox: %w", err)
	}
	return nil
}

// Message renders n as a plain-text email with CRLF line endings. The
// Message-ID is derived from the event, so a repeated delivery is the same
// message. Header values never contain line breaks.
func Message(n Notification, from string) string {
	to := make([]string, len(n.To))
	for i, r := range n.To {
		to[i] = (&mail.Address{Name: oneLine(r.Name), Address: oneLine(r.Email)}).String()
	}
	headers := []string{
		"From: " + oneLine(from),
		"To: " + strings.Join(to, ", "),
		"Subject: " + mime.QEncoding.Encode("utf-8", oneLine(n.Subject)),
		"Date: " + n.CreatedAt.UTC().Format(time.RFC1123Z),
		"Message-ID: <coldtrace-event-" + strconv.FormatInt(n.EventID, 10) + "@coldtrace.invalid>",
		"X-ColdTrace-Event: " + oneLine(n.Type),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"Content-Transfer-Encoding: 8bit",
	}
	body := strings.ReplaceAll(strings.ReplaceAll(n.Body, "\r\n", "\n"), "\n", "\r\n")
	return strings.Join(headers, "\r\n") + "\r\n\r\n" + body + "\r\n"
}

func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}
		return r
	}, s)
}
