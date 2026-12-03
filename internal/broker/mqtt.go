package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	controlTopic  = "$CONTROL/dynamic-security/v1"
	responseTopic = controlTopic + "/response"
)

// MQTTConfig is the admin connection to the broker.
type MQTTConfig struct {
	// URL such as tcp://127.0.0.1:1883 or ssl://broker:8883.
	URL      string
	Username string
	Password string
	// ClientID defaults to a random "coldtrace-admin-…" ID.
	ClientID string
	// Timeout bounds connecting and each command round trip.
	Timeout time.Duration
}

// MQTTTransport sends dynamic security commands over an MQTT connection
// and matches responses by correlation data.
type MQTTTransport struct {
	client  mqtt.Client
	timeout time.Duration

	mu      sync.Mutex
	waiting map[string]chan Response
}

// DialMQTT connects with the admin credentials and subscribes to the
// plugin's response topic.
func DialMQTT(cfg MQTTConfig) (*MQTTTransport, error) {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.ClientID == "" {
		cfg.ClientID = "coldtrace-admin-" + randomHex(6)
	}
	t := &MQTTTransport{timeout: cfg.Timeout, waiting: map[string]chan Response{}}

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.URL).
		SetClientID(cfg.ClientID).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetCleanSession(true).
		SetConnectTimeout(cfg.Timeout).
		SetAutoReconnect(true).
		SetOrderMatters(false).
		SetOnConnectHandler(func(c mqtt.Client) {
			// (Re)subscribe after every connect; the session is clean.
			c.Subscribe(responseTopic, 1, t.onResponse)
		})
	t.client = mqtt.NewClient(opts)

	tok := t.client.Connect()
	if !tok.WaitTimeout(cfg.Timeout) {
		t.client.Disconnect(0)
		return nil, errors.New("broker: connect timed out")
	}
	if err := tok.Error(); err != nil {
		return nil, fmt.Errorf("broker: connect: %w", err)
	}
	// Make sure the subscription is in place before the first command.
	sub := t.client.Subscribe(responseTopic, 1, t.onResponse)
	if !sub.WaitTimeout(cfg.Timeout) || sub.Error() != nil {
		t.client.Disconnect(0)
		return nil, fmt.Errorf("broker: subscribe to %s failed: %w", responseTopic, sub.Error())
	}
	return t, nil
}

// Close disconnects from the broker.
func (t *MQTTTransport) Close() {
	t.client.Disconnect(250)
}

// Do implements Transport.
func (t *MQTTTransport) Do(ctx context.Context, cmds []Command) ([]Response, error) {
	prefix := randomHex(8)
	chans := make([]chan Response, len(cmds))
	payload := struct {
		Commands []Command `json:"commands"`
	}{Commands: make([]Command, len(cmds))}

	t.mu.Lock()
	for i, c := range cmds {
		id := fmt.Sprintf("%s-%d", prefix, i)
		cmd := Command{}
		for k, v := range c {
			cmd[k] = v
		}
		cmd["correlationData"] = id
		payload.Commands[i] = cmd
		chans[i] = make(chan Response, 1)
		t.waiting[id] = chans[i]
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		for i := range cmds {
			delete(t.waiting, fmt.Sprintf("%s-%d", prefix, i))
		}
		t.mu.Unlock()
	}()

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode commands: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	pub := t.client.Publish(controlTopic, 1, false, body)
	select {
	case <-pub.Done():
		if err := pub.Error(); err != nil {
			return nil, fmt.Errorf("publish: %w", err)
		}
	case <-ctx.Done():
		return nil, fmt.Errorf("publish: %w", ctx.Err())
	}

	out := make([]Response, len(cmds))
	for i, ch := range chans {
		select {
		case r := <-ch:
			out[i] = r
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for %v response: %w", cmds[i]["command"], ctx.Err())
		}
	}
	return out, nil
}

func (t *MQTTTransport) onResponse(_ mqtt.Client, msg mqtt.Message) {
	var body struct {
		Responses []Response `json:"responses"`
	}
	if err := json.Unmarshal(msg.Payload(), &body); err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range body.Responses {
		if ch, ok := t.waiting[r.CorrelationData]; ok {
			select {
			case ch <- r:
			default:
			}
		}
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
