package broker

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseReadingsTopic(t *testing.T) {
	got, err := ParseReadingsTopic(ReadingsTopic(dev.OrgID, dev.DeviceID))
	if err != nil || got != dev {
		t.Fatalf("round trip = %+v, %v", got, err)
	}

	org, id := dev.OrgID.String(), dev.DeviceID.String()
	bad := []string{
		"",
		StatusTopic(dev.OrgID, dev.DeviceID),
		"coldtrace/v2/orgs/" + org + "/devices/" + id + "/readings",
		"coldtrace/v1/orgs/" + org + "/devices/" + id + "/readings/extra",
		"coldtrace/v1/orgs/" + org + "/sensors/" + id + "/readings",
		"coldtrace/v1/orgs/" + org + "/devices/ABCDEF01-2222-4222-8222-222222222222/readings",
		"coldtrace/v1/orgs/{" + org + "}/devices/" + id + "/readings",
		"coldtrace/v1/orgs/" + org + "/devices/urn:uuid:" + id + "/readings",
		"coldtrace/v1/orgs/+/devices/+/readings",
		"/coldtrace/v1/orgs/" + org + "/devices/" + id + "/readings",
	}
	for _, topic := range bad {
		if _, err := ParseReadingsTopic(topic); !errors.Is(err, ErrNotReadingsTopic) {
			t.Errorf("ParseReadingsTopic(%q) err = %v", topic, err)
		}
	}
}

// TestIngestorCommandsAreSubscribeOnly: the ingestor may receive readings
// and nothing else; it gets no publish ACL at all.
func TestIngestorCommandsAreSubscribeOnly(t *testing.T) {
	cmds := IngestorCommands("pw-ingest-123456")
	role := cmds[0]
	if role["command"] != "createRole" || role["rolename"] != IngestorRoleName {
		t.Fatalf("first command %v", role)
	}
	for _, acl := range role["acls"].([]map[string]any) {
		if acl["topic"] != ReadingsSubscription || acl["allow"] != true {
			t.Errorf("acl %v", acl)
		}
		if typ := acl["acltype"]; typ != "subscribePattern" && typ != "publishClientReceive" {
			t.Errorf("unexpected acl type %v", typ)
		}
	}
	client := cmds[1]
	if client["clientid"] != IngestorUsername || client["username"] != IngestorUsername {
		t.Fatalf("client %v", client)
	}
}

func TestEnsureIngestorIsIdempotent(t *testing.T) {
	ft := &fakeTransport{answers: func(cmds []Command) []Response {
		return []Response{
			{Command: "createRole", Error: "Role already exists"},
			{Command: "createClient", Error: "Client already exists"},
			{Command: "setClientPassword"},
		}
	}}
	if err := NewDynSec(ft).EnsureIngestor(context.Background(), "pw-ingest-123456"); err != nil {
		t.Fatalf("EnsureIngestor on an existing account: %v", err)
	}
	for _, c := range ft.sent[0] {
		if strings.HasPrefix(c["command"].(string), "delete") {
			t.Fatalf("EnsureIngestor must never delete: %v", c)
		}
	}

	ft.answers = func(cmds []Command) []Response {
		out := make([]Response, len(cmds))
		for i, c := range cmds {
			out[i] = Response{Command: c["command"].(string)}
		}
		out[2].Error = "Client not found"
		return out
	}
	err := NewDynSec(ft).EnsureIngestor(context.Background(), "pw-ingest-123456")
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Command != "setClientPassword" {
		t.Fatalf("err = %v, want setClientPassword failure", err)
	}
}
