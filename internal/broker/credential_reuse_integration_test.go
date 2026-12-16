//go:build integration

package broker_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// connectWatched connects like connect and counts lost connections.
func connectWatched(url, clientID, username, password string, lost *atomic.Int32) (mqtt.Client, error) {
	opts := mqtt.NewClientOptions().AddBroker(url).SetClientID(clientID).SetUsername(username).SetPassword(password).
		SetCleanSession(true).SetAutoReconnect(false).SetConnectTimeout(3 * time.Second).SetConnectRetry(false).
		SetConnectionLostHandler(func(mqtt.Client, error) { lost.Add(1) })
	c := mqtt.NewClient(opts)
	tok := c.Connect()
	tok.WaitTimeout(3 * time.Second)
	return c, tok.Error()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 5s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestCredentialReuseOnMosquitto (D75): a copied device credential cannot
// be used beside the real device, and revoking the device ends every live
// session that holds it.
func TestCredentialReuseOnMosquitto(t *testing.T) {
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
	dev := broker.DeviceIdentity{OrgID: uuid.New(), DeviceID: uuid.New()}
	secret := "secret-" + dev.DeviceID.String()
	if err := ds.ProvisionDevice(ctx, dev, secret); err != nil {
		t.Fatalf("provision: %v", err)
	}
	removed := false
	t.Cleanup(func() {
		if !removed {
			_ = ds.RemoveDevice(context.Background(), dev)
		}
	})

	t.Run("a second session with the same credential takes over", func(t *testing.T) {
		// The client ID is pinned to the username, so a copy can only
		// connect as the same client: MQTT then closes the older session.
		// Device and copy cannot both stay connected unnoticed; the flapping
		// shows up as reconnects in the broker log.
		var realLost, copyLost atomic.Int32
		real, err := connectWatched(cfg.URL, dev.Username(), dev.Username(), secret, &realLost)
		if err != nil {
			t.Fatalf("device connect: %v", err)
		}
		defer real.Disconnect(0)
		dup, err := connectWatched(cfg.URL, dev.Username(), dev.Username(), secret, &copyLost)
		if err != nil {
			t.Fatalf("copy connect: %v", err)
		}
		defer dup.Disconnect(0)
		waitFor(t, "older session closed", func() bool { return realLost.Load() == 1 })
		if copyLost.Load() != 0 || !dup.IsConnectionOpen() {
			t.Fatal("the newer session should be the one left connected")
		}
		// With any other client ID the credential is refused outright.
		if c, err := connect(cfg.URL, dev.Username()+"-2", dev.Username(), secret); err == nil {
			c.Disconnect(0)
			t.Fatal("the credential connected under another client ID")
		}
	})

	t.Run("revocation ends live sessions and refuses the credential", func(t *testing.T) {
		var lost atomic.Int32
		c, err := connectWatched(cfg.URL, dev.Username(), dev.Username(), secret, &lost)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		defer c.Disconnect(0)
		if err := ds.RemoveDevice(ctx, dev); err != nil {
			t.Fatalf("remove: %v", err)
		}
		removed = true
		waitFor(t, "revoked session closed", func() bool { return lost.Load() == 1 })
		if c2, err := connect(cfg.URL, dev.Username(), dev.Username(), secret); err == nil {
			c2.Disconnect(0)
			t.Fatal("a revoked credential connected again")
		}
	})
}
