// Package broker provisions per-device MQTT credentials and topic ACLs
// through the Mosquitto dynamic security plugin, and owns the topic layout
// devices publish to.
package broker

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Topic layout. Every device publishes only below its own prefix:
//
//	coldtrace/v1/orgs/<org-id>/devices/<device-id>/readings
//	coldtrace/v1/orgs/<org-id>/devices/<device-id>/status
const topicRoot = "coldtrace/v1/orgs"

// ReadingsTopic is where a device publishes readings.
func ReadingsTopic(orgID, deviceID uuid.UUID) string {
	return fmt.Sprintf("%s/%s/devices/%s/readings", topicRoot, orgID, deviceID)
}

// StatusTopic is where a device publishes battery and connectivity status.
func StatusTopic(orgID, deviceID uuid.UUID) string {
	return fmt.Sprintf("%s/%s/devices/%s/status", topicRoot, orgID, deviceID)
}

// DeviceIdentity is what the broker knows about a device.
type DeviceIdentity struct {
	OrgID    uuid.UUID
	DeviceID uuid.UUID
}

// Username is the broker username of a device. The MQTT client ID must be
// the same string: the broker refuses other client IDs for it.
func (d DeviceIdentity) Username() string { return "device-" + d.DeviceID.String() }

// RoleName is the per-device dynamic security role holding its ACLs.
func (d DeviceIdentity) RoleName() string { return "device-" + d.DeviceID.String() }

// Topics returns the topics the device may publish to.
func (d DeviceIdentity) Topics() []string {
	return []string{ReadingsTopic(d.OrgID, d.DeviceID), StatusTopic(d.OrgID, d.DeviceID)}
}

// Provisioner creates and removes device credentials on the broker.
type Provisioner interface {
	// ProvisionDevice creates a broker client for the device with the given
	// password and an ACL role that allows publishing to its own topics only.
	ProvisionDevice(ctx context.Context, d DeviceIdentity, password string) error
	// RemoveDevice deletes the client (disconnecting it if connected) and
	// its role. Removing a device that is not on the broker succeeds.
	RemoveDevice(ctx context.Context, d DeviceIdentity) error
}

// ErrNotConfigured is returned by Disabled.
var ErrNotConfigured = errors.New("broker: MQTT admin connection is not configured")

// Disabled is the Provisioner used when no broker admin connection is
// configured. Every call fails, so no device is registered without
// broker credentials.
type Disabled struct{}

// ProvisionDevice implements Provisioner.
func (Disabled) ProvisionDevice(context.Context, DeviceIdentity, string) error {
	return ErrNotConfigured
}

// RemoveDevice implements Provisioner.
func (Disabled) RemoveDevice(context.Context, DeviceIdentity) error { return ErrNotConfigured }

// Command is one dynamic security plugin command.
type Command map[string]any

// Response is the plugin's answer to one command.
type Response struct {
	Command         string `json:"command"`
	Error           string `json:"error,omitempty"`
	CorrelationData string `json:"correlationData,omitempty"`
}

// Transport sends commands to $CONTROL/dynamic-security/v1 and returns one
// response per command, in order.
type Transport interface {
	Do(ctx context.Context, cmds []Command) ([]Response, error)
}

// DynSec implements Provisioner over a Transport.
type DynSec struct {
	t Transport
}

// NewDynSec returns a Provisioner that talks to the dynamic security plugin.
func NewDynSec(t Transport) *DynSec { return &DynSec{t: t} }

// CommandError is a failed plugin command.
type CommandError struct {
	Command string
	Message string
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("broker: %s: %s", e.Command, e.Message)
}

// BaselineCommands deny everything that is not granted by a role: clients
// without a matching ACL can neither publish nor subscribe.
func BaselineCommands() []Command {
	return []Command{{
		"command": "setDefaultACLAccess",
		"acls": []map[string]any{
			{"acltype": "publishClientSend", "allow": false},
			{"acltype": "publishClientReceive", "allow": false},
			{"acltype": "subscribe", "allow": false},
			{"acltype": "unsubscribe", "allow": true},
		},
	}}
}

// EnsureBaseline applies BaselineCommands. It is idempotent.
func (d *DynSec) EnsureBaseline(ctx context.Context) error {
	return d.run(ctx, BaselineCommands(), nil)
}

// ProvisionCommands creates the device role (publish to its own topics,
// nothing else) and a client bound to that role and to its own client ID.
func ProvisionCommands(dev DeviceIdentity, password string) []Command {
	acls := []map[string]any{}
	for _, topic := range dev.Topics() {
		acls = append(acls, map[string]any{"acltype": "publishClientSend", "topic": topic, "priority": 0, "allow": true})
	}
	return []Command{
		{"command": "createRole", "rolename": dev.RoleName(), "textdescription": "ColdTrace device publish ACL", "acls": acls},
		{
			"command":  "createClient",
			"username": dev.Username(),
			"password": password,
			"clientid": dev.Username(),
			"roles":    []map[string]any{{"rolename": dev.RoleName(), "priority": 0}},
		},
	}
}

// ProvisionDevice implements Provisioner. If the client cannot be created
// and this call created the role, the role is removed again; a role that
// already existed (for example a live device provisioned twice) is kept.
func (d *DynSec) ProvisionDevice(ctx context.Context, dev DeviceIdentity, password string) error {
	resps, err := d.send(ctx, ProvisionCommands(dev, password))
	if err != nil {
		return err
	}
	roleCreated := resps[0].Error == ""
	if err := commandErrors(ProvisionCommands(dev, ""), resps, nil); err != nil {
		if roleCreated {
			// The role alone grants nothing, but it would block a retry
			// with "Role already exists".
			_ = d.run(context.WithoutCancel(ctx), []Command{{"command": "deleteRole", "rolename": dev.RoleName()}}, notFound)
		}
		return err
	}
	return nil
}

// RemoveCommands delete the client first (the broker disconnects it) and
// then its role.
func RemoveCommands(dev DeviceIdentity) []Command {
	return []Command{
		{"command": "deleteClient", "username": dev.Username()},
		{"command": "deleteRole", "rolename": dev.RoleName()},
	}
}

// RemoveDevice implements Provisioner.
func (d *DynSec) RemoveDevice(ctx context.Context, dev DeviceIdentity) error {
	return d.run(ctx, RemoveCommands(dev), notFound)
}

// notFound reports plugin errors that mean "already gone".
func notFound(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "not found")
}

func (d *DynSec) send(ctx context.Context, cmds []Command) ([]Response, error) {
	resps, err := d.t.Do(ctx, cmds)
	if err != nil {
		return nil, fmt.Errorf("broker: send commands: %w", err)
	}
	if len(resps) != len(cmds) {
		return nil, fmt.Errorf("broker: got %d responses for %d commands", len(resps), len(cmds))
	}
	return resps, nil
}

func (d *DynSec) run(ctx context.Context, cmds []Command, ignore func(string) bool) error {
	resps, err := d.send(ctx, cmds)
	if err != nil {
		return err
	}
	return commandErrors(cmds, resps, ignore)
}

func commandErrors(cmds []Command, resps []Response, ignore func(string) bool) error {
	var errs []error
	for i, r := range resps {
		if r.Error == "" || (ignore != nil && ignore(r.Error)) {
			continue
		}
		name, _ := cmds[i]["command"].(string)
		errs = append(errs, &CommandError{Command: name, Message: r.Error})
	}
	return errors.Join(errs...)
}
