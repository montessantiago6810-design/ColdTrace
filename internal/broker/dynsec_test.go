package broker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

var dev = DeviceIdentity{
	OrgID:    uuid.MustParse("11111111-1111-4111-8111-111111111111"),
	DeviceID: uuid.MustParse("22222222-2222-4222-8222-222222222222"),
}

type fakeTransport struct {
	sent    [][]Command
	answers func(cmds []Command) []Response
	err     error
}

func (f *fakeTransport) Do(_ context.Context, cmds []Command) ([]Response, error) {
	f.sent = append(f.sent, cmds)
	if f.err != nil {
		return nil, f.err
	}
	if f.answers != nil {
		return f.answers(cmds), nil
	}
	out := make([]Response, len(cmds))
	for i, c := range cmds {
		out[i] = Response{Command: c["command"].(string)}
	}
	return out, nil
}

func TestTopics(t *testing.T) {
	want := []string{
		"coldtrace/v1/orgs/11111111-1111-4111-8111-111111111111/devices/22222222-2222-4222-8222-222222222222/readings",
		"coldtrace/v1/orgs/11111111-1111-4111-8111-111111111111/devices/22222222-2222-4222-8222-222222222222/status",
	}
	got := dev.Topics()
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("topics %v", got)
	}
	if dev.Username() != "device-22222222-2222-4222-8222-222222222222" {
		t.Fatalf("username %q", dev.Username())
	}
}

// TestProvisionCommandsAreLeastPrivilege checks the exact ACLs: publish to
// the device's own two topics, no subscribe, no wildcard, client ID pinned.
func TestProvisionCommandsAreLeastPrivilege(t *testing.T) {
	cmds := ProvisionCommands(dev, "s3cret")
	raw, _ := json.Marshal(cmds)
	var decoded []struct {
		Command  string `json:"command"`
		Rolename string `json:"rolename"`
		Username string `json:"username"`
		ClientID string `json:"clientid"`
		Password string `json:"password"`
		ACLs     []struct {
			ACLType string `json:"acltype"`
			Topic   string `json:"topic"`
			Allow   bool   `json:"allow"`
		} `json:"acls"`
		Roles []struct {
			Rolename string `json:"rolename"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 2 || decoded[0].Command != "createRole" || decoded[1].Command != "createClient" {
		t.Fatalf("commands %s", raw)
	}
	role := decoded[0]
	if role.Rolename != dev.RoleName() || len(role.ACLs) != 2 {
		t.Fatalf("role %+v", role)
	}
	for i, acl := range role.ACLs {
		if acl.ACLType != "publishClientSend" || !acl.Allow || acl.Topic != dev.Topics()[i] {
			t.Errorf("acl %d = %+v", i, acl)
		}
		if strings.ContainsAny(acl.Topic, "+#") {
			t.Errorf("wildcard in device ACL %q", acl.Topic)
		}
	}
	client := decoded[1]
	if client.Username != dev.Username() || client.ClientID != dev.Username() || client.Password != "s3cret" ||
		len(client.Roles) != 1 || client.Roles[0].Rolename != dev.RoleName() {
		t.Fatalf("client %+v", client)
	}
}

func TestBaselineDeniesByDefault(t *testing.T) {
	cmds := BaselineCommands()
	acls := cmds[0]["acls"].([]map[string]any)
	for _, a := range acls {
		allow := a["allow"].(bool)
		if a["acltype"] == "unsubscribe" {
			continue
		}
		if allow {
			t.Errorf("default %v allowed", a["acltype"])
		}
	}
}

func TestProvisionFailureRemovesRole(t *testing.T) {
	ft := &fakeTransport{answers: func(cmds []Command) []Response {
		out := make([]Response, len(cmds))
		for i, c := range cmds {
			out[i] = Response{Command: c["command"].(string)}
			if c["command"] == "createClient" {
				out[i].Error = "Client already exists"
			}
		}
		return out
	}}
	err := NewDynSec(ft).ProvisionDevice(context.Background(), dev, "pw")
	var cmdErr *CommandError
	if !errors.As(err, &cmdErr) || cmdErr.Command != "createClient" {
		t.Fatalf("err = %v", err)
	}
	if len(ft.sent) != 2 || ft.sent[1][0]["command"] != "deleteRole" {
		t.Fatalf("no cleanup sent: %v", ft.sent)
	}
}

// A device that is already provisioned keeps its role when a second
// provisioning attempt fails.
func TestProvisionFailureKeepsExistingRole(t *testing.T) {
	ft := &fakeTransport{answers: func(cmds []Command) []Response {
		return []Response{{Command: "createRole", Error: "Role already exists"}, {Command: "createClient", Error: "Client already exists"}}
	}}
	if err := NewDynSec(ft).ProvisionDevice(context.Background(), dev, "pw"); err == nil {
		t.Fatal("expected error")
	}
	if len(ft.sent) != 1 {
		t.Fatalf("cleanup deleted an existing role: %v", ft.sent)
	}
}

func TestRemoveIgnoresNotFound(t *testing.T) {
	ft := &fakeTransport{answers: func(cmds []Command) []Response {
		return []Response{{Command: "deleteClient", Error: "Client not found"}, {Command: "deleteRole", Error: "Role not found"}}
	}}
	if err := NewDynSec(ft).RemoveDevice(context.Background(), dev); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if ft.sent[0][0]["command"] != "deleteClient" || ft.sent[0][1]["command"] != "deleteRole" {
		t.Fatalf("order: %v", ft.sent[0])
	}
}

func TestTransportErrors(t *testing.T) {
	ft := &fakeTransport{err: errors.New("connection lost")}
	if err := NewDynSec(ft).RemoveDevice(context.Background(), dev); err == nil || !strings.Contains(err.Error(), "connection lost") {
		t.Fatalf("err = %v", err)
	}
	short := &fakeTransport{answers: func([]Command) []Response { return nil }}
	if err := NewDynSec(short).EnsureBaseline(context.Background()); err == nil {
		t.Fatal("missing responses accepted")
	}
	if err := (Disabled{}).ProvisionDevice(context.Background(), dev, "x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Disabled: %v", err)
	}
}
