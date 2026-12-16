package ingest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Gateway backfill: a gateway that was offline posts its buffered readings
// in one signed HTTP batch instead of replaying them over MQTT. The batch
// goes through the same validation and the same idempotent write as live
// readings; only the age limit differs.

// Backfill limits.
const (
	// MaxBackfillBody bounds the request body (about 1,000 readings).
	MaxBackfillBody = 256 << 10
	// MaxBackfillReadings bounds the readings in one batch.
	MaxBackfillReadings = 1000
	// MaxBackfillAge rejects readings older than this in a backfill batch.
	MaxBackfillAge = 90 * 24 * time.Hour
	// SignatureWindow is how far the signed timestamp may be from the
	// server clock, either way.
	SignatureWindow = 5 * time.Minute
)

// Signature headers.
const (
	HeaderDevice    = "X-ColdTrace-Device"
	HeaderTimestamp = "X-ColdTrace-Timestamp"
	HeaderSignature = "X-ColdTrace-Signature"
	signaturePrefix = "v1="
)

// SigningKey is the HMAC key of a device: the SHA-256 of its secret, which
// is also the credential hash the registry stores. The device computes it
// from the secret it was given at registration.
func SigningKey(secret string) [32]byte { return sha256.Sum256([]byte(secret)) }

// Sign returns the X-ColdTrace-Signature value for a batch:
//
//	v1=hex(HMAC-SHA256(key, "v1:" + deviceID + ":" + unixSeconds + ":" + body))
//
// The device ID and timestamp are part of the signed message, so a
// signature cannot be moved to another device or replayed outside the
// window with a new timestamp.
func Sign(key [32]byte, deviceID uuid.UUID, ts int64, body []byte) string {
	return signaturePrefix + hex.EncodeToString(mac(key, deviceID, ts, body))
}

func mac(key [32]byte, deviceID uuid.UUID, ts int64, body []byte) []byte {
	m := hmac.New(sha256.New, key[:])
	_, _ = fmt.Fprintf(m, "v1:%s:%d:", deviceID, ts)
	_, _ = m.Write(body)
	return m.Sum(nil)
}

// SignedRequest is what a backfill request claims before it is verified.
type SignedRequest struct {
	DeviceID  uuid.UUID
	Timestamp int64
	Signature []byte
}

// ErrBadSignature covers every authentication failure of a backfill
// request: missing or malformed headers, unknown or revoked device, a
// device that is not a gateway, a stale timestamp and a wrong signature.
// Callers answer all of them the same way.
var ErrBadSignature = errors.New("ingest: invalid backfill signature")

// ParseSignedRequest reads the three signature headers.
func ParseSignedRequest(device, timestamp, signature string) (SignedRequest, error) {
	id, err := uuid.Parse(device)
	if err != nil || strings.TrimSpace(device) != device {
		return SignedRequest{}, ErrBadSignature
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || ts <= 0 {
		return SignedRequest{}, ErrBadSignature
	}
	hexSig, ok := strings.CutPrefix(signature, signaturePrefix)
	if !ok || len(hexSig) != 2*sha256.Size {
		return SignedRequest{}, ErrBadSignature
	}
	sig, err := hex.DecodeString(hexSig)
	if err != nil {
		return SignedRequest{}, ErrBadSignature
	}
	return SignedRequest{DeviceID: id, Timestamp: ts, Signature: sig}, nil
}

// Gateway is the signing device as the registry knows it.
type Gateway struct {
	ID     uuid.UUID
	OrgID  uuid.UUID
	Key    [32]byte
	Active bool
	// IsGateway is false for sensors: only gateways may backfill.
	IsGateway bool
}

// dummyKey is used for unknown devices so the HMAC is computed either way.
var dummyKey = sha256.Sum256([]byte("coldtrace-unknown-device"))

// Verify checks the request against the gateway record (found == false for
// an unknown device ID) and the server clock. The HMAC is always computed
// and compared in constant time; the outcome is one error for every cause.
func (s SignedRequest) Verify(gw Gateway, found bool, body []byte, now time.Time) error {
	key := dummyKey
	if found {
		key = gw.Key
	}
	sigOK := hmac.Equal(mac(key, s.DeviceID, s.Timestamp, body), s.Signature)
	skew := now.Sub(time.Unix(s.Timestamp, 0))
	inWindow := skew <= SignatureWindow && skew >= -SignatureWindow
	if !found || !sigOK || !inWindow || !gw.Active || !gw.IsGateway || gw.ID != s.DeviceID {
		return ErrBadSignature
	}
	return nil
}

// BackfillItem is one reading in a batch: the live payload plus the
// device it was measured by (the gateway itself or a device it relays).
type BackfillItem struct {
	DeviceID   *string `json:"deviceId"`
	Seq        *int64  `json:"seq"`
	MeasuredAt *string `json:"measuredAt"`
	TempCMilli *int32  `json:"tempCMilli"`
	DoorOpen   *bool   `json:"doorOpen,omitempty"`
	BatteryPct *int16  `json:"batteryPct,omitempty"`
}

// BackfillRequest is the JSON body of a backfill batch.
type BackfillRequest struct {
	Readings []json.RawMessage `json:"readings"`
}

// CodeUnknownDevice refuses readings of devices the gateway may not write for.
const CodeUnknownDevice = "unknown_device"

// ItemError is a refused reading of a batch.
type ItemError struct {
	Index int    `json:"index"`
	Code  string `json:"code"`
	Field string `json:"field,omitempty"`
}

// ErrBatchShape means the body is not a batch at all (not JSON, wrong
// shape, empty or too many readings). Nothing in it is stored.
type ErrBatchShape struct{ Reason string }

func (e *ErrBatchShape) Error() string { return "ingest: backfill batch: " + e.Reason }

// ParseBackfill decodes a batch for the gateway's organization. Readings
// are validated one by one: valid ones are returned, invalid ones are
// listed with their index, so one bad reading never blocks the rest.
// indexes holds the batch position of each returned reading.
func ParseBackfill(orgID uuid.UUID, body []byte, receivedAt time.Time) ([]Reading, []int, []ItemError, error) {
	if pe := checkKeys(body, backfillBodyKeys); pe != nil {
		return nil, nil, nil, &ErrBatchShape{Reason: "body is not a JSON object with exactly one readings array"}
	}
	var req BackfillRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, nil, nil, &ErrBatchShape{Reason: "body is not a JSON object with a readings array"}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, nil, &ErrBatchShape{Reason: "trailing data after the JSON object"}
	}
	switch n := len(req.Readings); {
	case n == 0:
		return nil, nil, nil, &ErrBatchShape{Reason: "readings is empty"}
	case n > MaxBackfillReadings:
		return nil, nil, nil, &ErrBatchShape{Reason: fmt.Sprintf("more than %d readings", MaxBackfillReadings)}
	}
	readings := make([]Reading, 0, len(req.Readings))
	indexes := make([]int, 0, len(req.Readings))
	var rejected []ItemError
	for i, raw := range req.Readings {
		r, err := decodeItem(orgID, raw, receivedAt)
		if err != nil {
			var pe *PayloadError
			if !errors.As(err, &pe) {
				pe = &PayloadError{Code: CodeMalformed}
			}
			rejected = append(rejected, ItemError{Index: i, Code: pe.Code, Field: pe.Field})
			continue
		}
		readings = append(readings, r)
		indexes = append(indexes, i)
	}
	return readings, indexes, rejected, nil
}

func decodeItem(orgID uuid.UUID, raw json.RawMessage, receivedAt time.Time) (Reading, error) {
	if len(raw) > MaxPayloadBytes {
		return Reading{}, &PayloadError{Code: CodeTooLarge}
	}
	if pe := checkKeys(raw, backfillItemKeys); pe != nil {
		return Reading{}, pe
	}
	var it BackfillItem
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&it); err != nil {
		return Reading{}, jsonError(err)
	}
	if it.DeviceID == nil {
		return Reading{}, &PayloadError{Code: CodeMissingField, Field: "deviceId"}
	}
	id, err := uuid.Parse(*it.DeviceID)
	if err != nil {
		return Reading{}, &PayloadError{Code: CodeUnknownDevice, Field: "deviceId"}
	}
	p := Payload{Seq: it.Seq, MeasuredAt: it.MeasuredAt, TempCMilli: it.TempCMilli, DoorOpen: it.DoorOpen, BatteryPct: it.BatteryPct}
	return p.Validate(orgID, id, receivedAt, SourceBackfill)
}

// BackfillStore is what the backfill endpoint needs from the database.
type BackfillStore interface {
	Sink
	// Gateway returns the device by ID in any organization; found is false
	// when no such device exists.
	Gateway(ctx context.Context, id uuid.UUID) (gw Gateway, found bool, err error)
	// ActiveDevices returns which of ids are active devices of orgID.
	ActiveDevices(ctx context.Context, orgID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error)
}

// BackfillResult is the outcome of a stored batch.
type BackfillResult struct {
	Received   int `json:"received"`
	Inserted   int `json:"inserted"`
	Duplicates int `json:"duplicates"`
	// DroppedRevoked counts readings of a device revoked between the
	// ownership check and the write; the write drops them.
	DroppedRevoked int         `json:"droppedRevoked"`
	Rejected       []ItemError `json:"rejected"`
}

// StoreBackfill checks device ownership for the parsed readings and writes
// the remaining ones in one idempotent transaction. Readings of devices
// that are not active in the gateway's organization are rejected with
// CodeUnknownDevice. A device revoked between the check and the write is
// still dropped by the write and reported the same way.
func StoreBackfill(ctx context.Context, st BackfillStore, orgID uuid.UUID, total int, readings []Reading, indexes []int, rejected []ItemError) (BackfillResult, error) {
	res := BackfillResult{Received: total, Rejected: rejected}
	if len(readings) > 0 {
		seen := map[uuid.UUID]bool{}
		var ids []uuid.UUID
		for _, r := range readings {
			if !seen[r.DeviceID] {
				seen[r.DeviceID] = true
				ids = append(ids, r.DeviceID)
			}
		}
		active, err := st.ActiveDevices(ctx, orgID, ids)
		if err != nil {
			return BackfillResult{}, err
		}
		keep := readings[:0:0]
		for k, r := range readings {
			if active[r.DeviceID] {
				keep = append(keep, r)
				continue
			}
			res.Rejected = append(res.Rejected, ItemError{Index: indexes[k], Code: CodeUnknownDevice, Field: "deviceId"})
		}
		if len(keep) > 0 {
			w, err := st.WriteBatch(ctx, keep)
			if err != nil {
				return BackfillResult{}, err
			}
			res.Inserted, res.Duplicates = w.Inserted, w.Duplicates
			res.DroppedRevoked = w.UnknownDevice
		}
	}
	sortItemErrors(res.Rejected)
	if res.Rejected == nil {
		res.Rejected = []ItemError{}
	}
	return res, nil
}

func sortItemErrors(es []ItemError) {
	// Insertion sort: batches are small and mostly ordered already.
	for i := 1; i < len(es); i++ {
		for j := i; j > 0 && es[j].Index < es[j-1].Index; j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
}
