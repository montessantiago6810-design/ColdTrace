package ingest

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeMessage is an MQTT message as paho hands it to the subscriber.
type fakeMessage struct {
	topic   string
	payload []byte
	acked   atomic.Int32
}

func (m *fakeMessage) Duplicate() bool   { return false }
func (m *fakeMessage) Qos() byte         { return 1 }
func (m *fakeMessage) Retained() bool    { return false }
func (m *fakeMessage) Topic() string     { return m.topic }
func (m *fakeMessage) MessageID() uint16 { return 1 }
func (m *fakeMessage) Payload() []byte   { return m.payload }
func (m *fakeMessage) Ack()              { m.acked.Add(1) }

func readingsTopic(org, dev string) string {
	return "coldtrace/v1/orgs/" + org + "/devices/" + dev + "/readings"
}

// TestSubscriberMalformedMQTT: what reaches the ingestor's subscription
// despite the broker ACLs (a misconfigured broker, a replayed capture) is
// acknowledged and counted, so it is never redelivered forever, but
// nothing of it is stored and no payload or topic text reaches the logs.
func TestSubscriberMalformedMQTT(t *testing.T) {
	const marker = "PAYLOAD-MARKER-7f3a"
	org, dev := orgID.String(), deviceID.String()
	cases := []struct {
		name, topic, payload string
	}{
		{"not json", readingsTopic(org, dev), marker},
		{"duplicate field", readingsTopic(org, dev), `{"seq":1,"seq":2,"measuredAt":"2027-03-04T14:05:00Z","tempCMilli":1,"x":"` + marker + `"}`},
		{"oversized", readingsTopic(org, dev), `{"seq":1,"note":"` + marker + strings.Repeat("x", 2*MaxPayloadBytes) + `"}`},
		{"binary", readingsTopic(org, dev), "\x00\x01\x02" + marker},
		{"empty", readingsTopic(org, dev), ""},
		{"status topic", "coldtrace/v1/orgs/" + org + "/devices/" + dev + "/status", validBody},
		{"upper-case device id", readingsTopic(org, "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"), validBody},
		{"braced device id", readingsTopic(org, "{"+dev+"}"), validBody},
		{"extra level", readingsTopic(org, dev) + "/x", validBody},
		{"other root", "other/v1/orgs/" + org + "/devices/" + dev + "/readings", validBody},
		{"system topic", "$SYS/broker/" + marker, validBody},
		{"marker in a topic level", readingsTopic(org, dev+marker), validBody},
		{"empty levels", "coldtrace/v1/orgs//devices//readings", validBody},
	}

	sink := newMemSink()
	ing := New(sink, Options{BatchSize: 1, FlushInterval: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ing.Run(ctx) }()
	var logs bytes.Buffer
	s := &Subscriber{ing: ing, logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		now: func() time.Time { return received }, ctx: ctx}

	for _, tc := range cases {
		m := &fakeMessage{topic: tc.topic, payload: []byte(tc.payload)}
		s.onMessage(nil, m)
		if m.acked.Load() != 1 {
			t.Errorf("%s: acked %d times, want once", tc.name, m.acked.Load())
		}
	}
	if got := ing.Stats().Rejected; got != int64(len(cases)) {
		t.Errorf("rejected %d, want %d", got, len(cases))
	}

	// A valid reading after the junk is stored and acked only once committed.
	good := &fakeMessage{topic: readingsTopic(org, dev), payload: []byte(validBody)}
	s.onMessage(nil, good)
	eventually(t, func() bool { return good.acked.Load() == 1 })
	if sink.count() != 1 {
		t.Fatalf("stored %d readings, want 1", sink.count())
	}
	if strings.Contains(logs.String(), marker) {
		t.Fatalf("device-chosen text reached the logs:\n%s", logs.String())
	}
}

// TestSubscriberDuringShutdownLeavesMessagesForRedelivery: a message that
// arrives while the ingestor stops is not acknowledged, so the broker
// keeps it for the next ingestor.
func TestSubscriberDuringShutdownLeavesMessagesForRedelivery(t *testing.T) {
	sink := newMemSink()
	sink.block = make(chan struct{}) // the database hangs
	ing := New(sink, Options{BatchSize: 1, FlushInterval: time.Millisecond})
	runCtx, stopRun := context.WithCancel(context.Background())
	go func() { _ = ing.Run(runCtx) }()
	subCtx, stopSub := context.WithCancel(context.Background())
	s := &Subscriber{ing: ing, logger: slog.New(slog.DiscardHandler), now: func() time.Time { return received }, ctx: subCtx}

	// Fill the batch being written plus the queue, then stop.
	msgs := make([]*fakeMessage, 0, 3)
	for seq := range 3 {
		body := strings.Replace(validBody, `"seq":1`, `"seq":`+string(rune('1'+seq)), 1)
		m := &fakeMessage{topic: readingsTopic(orgID.String(), deviceID.String()), payload: []byte(body)}
		msgs = append(msgs, m)
		s.onMessage(nil, m)
	}
	stopSub()
	late := &fakeMessage{topic: readingsTopic(orgID.String(), deviceID.String()), payload: []byte(validBody)}
	for range 6 { // more than the queue (2 × BatchSize) can take
		s.onMessage(nil, late)
	}
	stopRun()
	time.Sleep(20 * time.Millisecond)
	for _, m := range append(msgs, late) {
		if m.acked.Load() != 0 {
			t.Fatal("a message was acknowledged although nothing was stored")
		}
	}
}
