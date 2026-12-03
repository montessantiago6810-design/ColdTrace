//go:build integration

package broker_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// These tests need a Mosquitto 2 broker with the dynamic security plugin:
// COLDTRACE_TEST_MQTT_URL plus a dynsec admin in
// COLDTRACE_TEST_MQTT_ADMIN_USERNAME / COLDTRACE_TEST_MQTT_ADMIN_PASSWORD.
func adminConfig(t *testing.T) broker.MQTTConfig {
	t.Helper()
	url := os.Getenv("COLDTRACE_TEST_MQTT_URL")
	if url == "" {
		t.Skip("COLDTRACE_TEST_MQTT_URL not set")
	}
	return broker.MQTTConfig{
		URL:      url,
		Username: os.Getenv("COLDTRACE_TEST_MQTT_ADMIN_USERNAME"),
		Password: os.Getenv("COLDTRACE_TEST_MQTT_ADMIN_PASSWORD"),
		Timeout:  5 * time.Second,
	}
}

func connect(url, clientID, username, password string) (mqtt.Client, error) {
	opts := mqtt.NewClientOptions().AddBroker(url).SetClientID(clientID).SetUsername(username).SetPassword(password).
		SetCleanSession(true).SetAutoReconnect(false).SetConnectTimeout(3 * time.Second).SetConnectRetry(false)
	c := mqtt.NewClient(opts)
	tok := c.Connect()
	tok.WaitTimeout(3 * time.Second)
	return c, tok.Error()
}

// recorder subscribes as the admin to every ColdTrace topic.
type recorder struct {
	mu     sync.Mutex
	topics []string
}

func (r *recorder) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.topics...)
}

func TestDeviceACLsOnMosquitto(t *testing.T) {
	cfg := adminConfig(t)
	ctx := context.Background()
	tr, err := broker.DialMQTT(cfg)
	if err != nil {
		t.Fatalf("DialMQTT: %v", err)
	}
	defer tr.Close()
	ds := broker.NewDynSec(tr)
	if err := ds.EnsureBaseline(ctx); err != nil {
		t.Fatalf("EnsureBaseline: %v", err)
	}

	org := uuid.New()
	devA := broker.DeviceIdentity{OrgID: org, DeviceID: uuid.New()}
	devB := broker.DeviceIdentity{OrgID: org, DeviceID: uuid.New()}
	if err := ds.ProvisionDevice(ctx, devA, "secret-a-0123456789"); err != nil {
		t.Fatalf("provision A: %v", err)
	}
	t.Cleanup(func() { _ = ds.RemoveDevice(context.Background(), devA) })
	if err := ds.ProvisionDevice(ctx, devB, "secret-b-0123456789"); err != nil {
		t.Fatalf("provision B: %v", err)
	}
	t.Cleanup(func() { _ = ds.RemoveDevice(context.Background(), devB) })
	if err := ds.ProvisionDevice(ctx, devA, "again"); err == nil {
		t.Fatal("provisioning the same device twice succeeded")
	}

	rec := &recorder{}
	watcher, err := connect(cfg.URL, "coldtrace-test-watch-"+uuid.NewString()[:8], cfg.Username, cfg.Password)
	if err != nil {
		t.Fatalf("watcher: %v", err)
	}
	defer watcher.Disconnect(100)
	sub := watcher.Subscribe("coldtrace/#", 1, func(_ mqtt.Client, m mqtt.Message) {
		rec.mu.Lock()
		rec.topics = append(rec.topics, m.Topic())
		rec.mu.Unlock()
	})
	sub.WaitTimeout(3 * time.Second)

	t.Run("wrong password and wrong client id are refused", func(t *testing.T) {
		if c, err := connect(cfg.URL, devA.Username(), devA.Username(), "wrong"); err == nil {
			c.Disconnect(0)
			t.Fatal("wrong password accepted")
		}
		if c, err := connect(cfg.URL, "spoofed-client-id", devA.Username(), "secret-a-0123456789"); err == nil {
			c.Disconnect(0)
			t.Fatal("other client id accepted")
		}
		if c, err := connect(cfg.URL, "anon", "", ""); err == nil {
			c.Disconnect(0)
			t.Fatal("anonymous client accepted")
		}
	})

	a, err := connect(cfg.URL, devA.Username(), devA.Username(), "secret-a-0123456789")
	if err != nil {
		t.Fatalf("device A connect: %v", err)
	}
	defer a.Disconnect(0)

	// A publishes to its own topics, B's topic, another org's topic and a
	// system-looking topic. Only its own topics may reach subscribers.
	other := broker.DeviceIdentity{OrgID: uuid.New(), DeviceID: devA.DeviceID}
	for _, topic := range []string{
		broker.ReadingsTopic(org, devA.DeviceID),
		broker.StatusTopic(org, devA.DeviceID),
		broker.ReadingsTopic(org, devB.DeviceID),
		broker.ReadingsTopic(other.OrgID, other.DeviceID),
		"coldtrace/v1/orgs/" + org.String() + "/alerts",
	} {
		a.Publish(topic, 1, false, `{"seq":1}`).WaitTimeout(3 * time.Second)
	}

	subTok := a.Subscribe(broker.ReadingsTopic(org, devB.DeviceID), 1, nil)
	subTok.WaitTimeout(3 * time.Second)
	if st, ok := subTok.(*mqtt.SubscribeToken); ok {
		for _, code := range st.Result() {
			if code != 0x80 {
				t.Errorf("device subscribe granted with code %#x", code)
			}
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(rec.seen()) < 2 {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // let any forbidden message arrive too
	got := rec.seen()
	want := []string{broker.ReadingsTopic(org, devA.DeviceID), broker.StatusTopic(org, devA.DeviceID)}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("delivered topics %v, want only %v", got, want)
	}

	// Removing the device disconnects it and refuses new connections.
	if err := ds.RemoveDevice(ctx, devA); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && a.IsConnectionOpen() {
		time.Sleep(50 * time.Millisecond)
	}
	if a.IsConnectionOpen() {
		t.Fatal("removed device is still connected")
	}
	if c, err := connect(cfg.URL, devA.Username(), devA.Username(), "secret-a-0123456789"); err == nil {
		c.Disconnect(0)
		t.Fatal("removed device could reconnect")
	} else if !strings.Contains(strings.ToLower(err.Error()), "not authorized") && !strings.Contains(strings.ToLower(err.Error()), "bad user name or password") {
		t.Logf("reconnect refused with: %v", err)
	}
	if err := ds.RemoveDevice(ctx, devA); err != nil {
		t.Fatalf("second RemoveDevice must succeed: %v", err)
	}
}
