package broker

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// ReadingsSubscription matches every device's readings topic. Only the
// ingestor account may subscribe to it.
const ReadingsSubscription = topicRoot + "/+/devices/+/readings"

// IngestorUsername is the broker account of the ingestor. Its client ID is
// pinned to the same string, so only one ingestor holds the persistent
// session (and the QoS 1 messages queued while it was away).
const IngestorUsername = "coldtrace-ingestor"

// IngestorRoleName holds the ingestor's subscribe-only ACLs.
const IngestorRoleName = "coldtrace-ingestor"

// ErrNotReadingsTopic is returned by ParseReadingsTopic.
var ErrNotReadingsTopic = errors.New("broker: not a device readings topic")

// ParseReadingsTopic returns the organization and device a readings topic
// belongs to. IDs must be in canonical lower-case form, exactly as
// ReadingsTopic writes them.
func ParseReadingsTopic(topic string) (DeviceIdentity, error) {
	rest, ok := strings.CutPrefix(topic, topicRoot+"/")
	if !ok {
		return DeviceIdentity{}, ErrNotReadingsTopic
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[1] != "devices" || parts[3] != "readings" {
		return DeviceIdentity{}, ErrNotReadingsTopic
	}
	org, err1 := canonicalUUID(parts[0])
	dev, err2 := canonicalUUID(parts[2])
	if err1 != nil || err2 != nil {
		return DeviceIdentity{}, ErrNotReadingsTopic
	}
	return DeviceIdentity{OrgID: org, DeviceID: dev}, nil
}

func canonicalUUID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || id.String() != s {
		return uuid.Nil, ErrNotReadingsTopic
	}
	return id, nil
}

// IngestorCommands create the ingestor role (subscribe to and receive
// readings topics only; it can publish nothing) and its client, then set
// the password so a rotated COLDTRACE_INGEST_MQTT_PASSWORD takes effect.
func IngestorCommands(password string) []Command {
	return []Command{
		{
			"command":         "createRole",
			"rolename":        IngestorRoleName,
			"textdescription": "ColdTrace ingestor: receive device readings",
			"acls": []map[string]any{
				{"acltype": "subscribePattern", "topic": ReadingsSubscription, "priority": 0, "allow": true},
				{"acltype": "publishClientReceive", "topic": ReadingsSubscription, "priority": 0, "allow": true},
			},
		},
		{
			"command":  "createClient",
			"username": IngestorUsername,
			"password": password,
			"clientid": IngestorUsername,
			"roles":    []map[string]any{{"rolename": IngestorRoleName, "priority": 0}},
		},
		// createClient fails on an existing client; keep its password in
		// step. (addClientRole is not repeated: Mosquitto answers an error
		// when the client already has the role.)
		{"command": "setClientPassword", "username": IngestorUsername, "password": password},
	}
}

// EnsureIngestor creates or updates the ingestor account. It is idempotent:
// an existing role or client is kept (never deleted, so a connected
// ingestor is not disturbed) and only its password is set.
func (d *DynSec) EnsureIngestor(ctx context.Context, password string) error {
	return d.run(ctx, IngestorCommands(password), alreadyExists)
}

func alreadyExists(msg string) bool {
	return strings.Contains(strings.ToLower(msg), "already exists")
}
