package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/montessantiago6810-design/coldtrace/internal/broker"
)

// SubscriberConfig is the ingestor's broker connection.
type SubscriberConfig struct {
	URL      string
	Password string
	// ConnectTimeout bounds the first connection (default 10s).
	ConnectTimeout time.Duration
}

// Subscriber receives readings over MQTT and feeds an Ingestor.
//
// It connects as broker.IngestorUsername with a persistent session
// (clean session off), subscribes with QoS 1 and turns automatic acks off:
// a PUBACK is sent only after the reading's batch is committed. If the
// ingestor stops or the database is down, the broker keeps the messages and
// delivers them again, and the unique key drops the copies.
type Subscriber struct {
	client mqtt.Client
	ing    *Ingestor
	logger *slog.Logger
	now    func() time.Time
	ctx    context.Context //nolint:containedctx // bounds Submit for paho's callback goroutines
}

// Subscribe connects and starts delivering readings to ing until ctx ends.
// Close disconnects.
func Subscribe(ctx context.Context, cfg SubscriberConfig, ing *Ingestor, logger *slog.Logger) (*Subscriber, error) {
	if cfg.ConnectTimeout <= 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	s := &Subscriber{ing: ing, logger: logger, now: time.Now, ctx: ctx}

	opts := mqtt.NewClientOptions().
		AddBroker(cfg.URL).
		SetClientID(broker.IngestorUsername).
		SetUsername(broker.IngestorUsername).
		SetPassword(cfg.Password).
		SetCleanSession(false).
		SetAutoAckDisabled(true).
		SetOrderMatters(false).
		SetConnectTimeout(cfg.ConnectTimeout).
		SetAutoReconnect(true).
		SetMaxReconnectInterval(30 * time.Second).
		SetResumeSubs(true).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			logger.Warn("broker connection lost; reconnecting", slog.Any("error", err))
		}).
		SetOnConnectHandler(func(c mqtt.Client) {
			// The session is persistent, but subscribing again is harmless
			// and covers a broker that lost its state.
			tok := c.Subscribe(broker.ReadingsSubscription, 1, s.onMessage)
			if tok.WaitTimeout(cfg.ConnectTimeout) && tok.Error() == nil {
				logger.Info("subscribed", slog.String("topic", broker.ReadingsSubscription))
			} else {
				logger.Error("subscribe failed", slog.Any("error", tok.Error()))
			}
		})
	s.client = mqtt.NewClient(opts)

	tok := s.client.Connect()
	if !tok.WaitTimeout(cfg.ConnectTimeout) {
		s.client.Disconnect(0)
		return nil, errors.New("ingest: connect to broker timed out")
	}
	if err := tok.Error(); err != nil {
		return nil, fmt.Errorf("ingest: connect to broker: %w", err)
	}
	return s, nil
}

// Close disconnects without acknowledging anything still in flight.
func (s *Subscriber) Close() { s.client.Disconnect(250) }

func (s *Subscriber) onMessage(_ mqtt.Client, msg mqtt.Message) {
	received := s.now()
	id, err := broker.ParseReadingsTopic(msg.Topic())
	if err != nil {
		// The ACLs make this impossible; drop it rather than retry forever.
		s.ing.Reject()
		// The topic is not logged as text: whoever published it chose it.
		sum := sha256.Sum256([]byte(msg.Topic()))
		s.logger.Warn("message on an unexpected topic dropped",
			slog.Int("topic_bytes", len(msg.Topic())), slog.String("topic_sha256", hex.EncodeToString(sum[:8])))
		msg.Ack()
		return
	}
	r, err := Decode(id.OrgID, id.DeviceID, msg.Payload(), received, SourceMQTT)
	if err != nil {
		s.ing.Reject()
		var pe *PayloadError
		if errors.As(err, &pe) {
			// Payloads are never logged: they come from devices.
			s.logger.Info("reading rejected",
				slog.String("device_id", id.DeviceID.String()), slog.String("code", pe.Code), slog.String("field", pe.Field))
		}
		msg.Ack()
		return
	}
	if err := s.ing.Submit(s.ctx, Message{Reading: r, Ack: msg.Ack}); err != nil {
		// Shutting down: leave it unacknowledged for redelivery.
		return
	}
}
