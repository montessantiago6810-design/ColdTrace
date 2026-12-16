// Package ingest turns device messages into stored readings: it decodes
// and validates payloads, batches them, writes each batch idempotently and
// acknowledges the MQTT messages only after the batch is committed.
package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Source says how a reading arrived.
type Source string

// Sources.
const (
	SourceMQTT     Source = "mqtt"
	SourceBackfill Source = "backfill"
)

// Limits on a single reading. The database repeats the range checks.
const (
	MaxPayloadBytes = 1024
	MinTempCMilli   = -100_000
	MaxTempCMilli   = 100_000
	// MaxFutureSkew rejects device clocks that are hopelessly ahead of the
	// server. Smaller skews are stored; skew = measured_at - received_at.
	MaxFutureSkew = 24 * time.Hour
	// MaxAge rejects readings older than this on live MQTT delivery.
	// Older buffered data goes through the gateway backfill endpoint,
	// which accepts up to MaxBackfillAge.
	MaxAge = 30 * 24 * time.Hour
)

// Reading is one validated sensor reading.
type Reading struct {
	OrgID      uuid.UUID
	DeviceID   uuid.UUID
	Seq        int64
	MeasuredAt time.Time
	ReceivedAt time.Time
	TempCMilli int32
	DoorOpen   *bool
	BatteryPct *int16
	Source     Source
}

// Payload is the JSON a device publishes on its readings topic:
//
//	{"seq": 18234, "measuredAt": "2027-03-04T14:05:00Z", "tempCMilli": 8420, "doorOpen": true, "batteryPct": 71}
//
// seq, measuredAt and tempCMilli are required; doorOpen and batteryPct
// are optional. Unknown fields are refused.
type Payload struct {
	Seq        *int64  `json:"seq"`
	MeasuredAt *string `json:"measuredAt"`
	TempCMilli *int32  `json:"tempCMilli"`
	DoorOpen   *bool   `json:"doorOpen,omitempty"`
	BatteryPct *int16  `json:"batteryPct,omitempty"`
}

// Rejection codes, used in logs and counters (never the payload itself).
const (
	CodeTooLarge     = "too_large"
	CodeMalformed    = "malformed_json"
	CodeMissingField = "missing_field"
	CodeOutOfRange   = "out_of_range"
	CodeInvalidTime  = "invalid_time"
)

// PayloadError explains why a payload was refused.
type PayloadError struct {
	Code  string
	Field string
}

func (e *PayloadError) Error() string {
	if e.Field == "" {
		return "ingest: " + e.Code
	}
	return fmt.Sprintf("ingest: %s: %s", e.Code, e.Field)
}

// Decode parses and validates one payload received at receivedAt from the
// device identified by the topic. Numbers must be integers of the right
// size (8.4 or 1e3 are refused), times must be RFC 3339 with an offset.
// Field names must be spelled exactly and appear once (see checkKeys).
// measuredAt is truncated to microseconds, the database's precision, so a
// resent reading has exactly the same key.
func Decode(orgID, deviceID uuid.UUID, body []byte, receivedAt time.Time, source Source) (Reading, error) {
	if len(body) > MaxPayloadBytes {
		return Reading{}, &PayloadError{Code: CodeTooLarge}
	}
	if pe := checkKeys(body, payloadKeys); pe != nil {
		return Reading{}, pe
	}
	var p Payload
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Reading{}, jsonError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Reading{}, &PayloadError{Code: CodeMalformed}
	}
	return p.Validate(orgID, deviceID, receivedAt, source)
}

// Validate checks a decoded payload and returns the reading.
func (p Payload) Validate(orgID, deviceID uuid.UUID, receivedAt time.Time, source Source) (Reading, error) {
	switch {
	case p.Seq == nil:
		return Reading{}, &PayloadError{Code: CodeMissingField, Field: "seq"}
	case p.MeasuredAt == nil:
		return Reading{}, &PayloadError{Code: CodeMissingField, Field: "measuredAt"}
	case p.TempCMilli == nil:
		return Reading{}, &PayloadError{Code: CodeMissingField, Field: "tempCMilli"}
	}
	if *p.Seq < 0 {
		return Reading{}, &PayloadError{Code: CodeOutOfRange, Field: "seq"}
	}
	if *p.TempCMilli < MinTempCMilli || *p.TempCMilli > MaxTempCMilli {
		return Reading{}, &PayloadError{Code: CodeOutOfRange, Field: "tempCMilli"}
	}
	if p.BatteryPct != nil && (*p.BatteryPct < 0 || *p.BatteryPct > 100) {
		return Reading{}, &PayloadError{Code: CodeOutOfRange, Field: "batteryPct"}
	}
	measured, err := time.Parse(time.RFC3339Nano, *p.MeasuredAt)
	if err != nil {
		return Reading{}, &PayloadError{Code: CodeInvalidTime, Field: "measuredAt"}
	}
	measured = measured.UTC().Truncate(time.Microsecond)
	receivedAt = receivedAt.UTC().Truncate(time.Microsecond)
	if measured.After(receivedAt.Add(MaxFutureSkew)) {
		return Reading{}, &PayloadError{Code: CodeOutOfRange, Field: "measuredAt"}
	}
	maxAge := MaxAge
	if source == SourceBackfill {
		maxAge = MaxBackfillAge
	}
	if measured.Before(receivedAt.Add(-maxAge)) {
		return Reading{}, &PayloadError{Code: CodeOutOfRange, Field: "measuredAt"}
	}
	return Reading{
		OrgID: orgID, DeviceID: deviceID, Seq: *p.Seq, MeasuredAt: measured, ReceivedAt: receivedAt,
		TempCMilli: *p.TempCMilli, DoorOpen: p.DoorOpen, BatteryPct: p.BatteryPct, Source: source,
	}, nil
}

// jsonError maps decoder errors to a code and, where known, the field.
func jsonError(err error) error {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		return &PayloadError{Code: CodeOutOfRange, Field: typeErr.Field}
	}
	if msg := err.Error(); strings.HasPrefix(msg, "json: unknown field ") {
		return &PayloadError{Code: CodeMalformed, Field: strings.Trim(strings.TrimPrefix(msg, "json: unknown field "), `"`)}
	}
	return &PayloadError{Code: CodeMalformed}
}
