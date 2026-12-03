# Device identity and broker access

Every simulated sensor or gateway is registered in the device registry and
gets its own MQTT credentials. Nothing connects to the broker anonymously.

## Registration

`POST /api/v1/orgs/{org}/devices` (device admins only) takes a serial
(unique per organization), kind (`sensor` or `gateway`), display name and
calibration due date, and returns:

```json
{
  "device": { "id": "…", "status": "active", "calibration": "ok", … },
  "credentials": {
    "username": "device-<device-id>",
    "clientId": "device-<device-id>",
    "password": "<43 characters, 256 bits>",
    "topics": [
      "coldtrace/v1/orgs/<org-id>/devices/<device-id>/readings",
      "coldtrace/v1/orgs/<org-id>/devices/<device-id>/status"
    ]
  }
}
```

The password is shown once. The registry stores only its SHA-256
(`devices.credential_hash`); the broker stores its own salted PBKDF2 hash.
A fast hash is enough for a random 256-bit secret, unlike a user password,
which is hashed with argon2id.

Gateways also use the secret to sign backfill batches over HTTPS: the HMAC
key is the SHA-256 of the secret, so the API can check it against
`devices.credential_hash` without storing the secret itself. See
[ingestion](../ingestion.md#gateway-backfill) for the scheme and the
[threat model](threat-model.md) for what that implies.

The API creates the database row and the broker client in one step: the row
is inserted in a transaction, the broker client is provisioned, and only
then is the transaction committed. If the broker refuses or cannot be
reached, nothing is stored and the API answers 503 `broker_unavailable`. If
the commit itself fails after the broker accepted the client, the client is
removed again.

## Broker ACLs

The API connects to Mosquitto as the dynamic security admin and, for each
device, creates:

- a role `device-<device-id>` with exactly two `publishClientSend` ACLs:
  the device's own `readings` and `status` topics. No wildcards, no
  subscribe rights.
- a client `device-<device-id>` bound to that role and to the client ID
  `device-<device-id>`. The broker refuses the same username with any other
  client ID.

At start-up the API sets the plugin's default access to deny publishing,
receiving and subscribing, so anything not granted by a role is refused.
Organization and device IDs are in the topic, so a device cannot publish
readings for another device or another organization even if it guesses
their IDs. The broker drops such publishes. A publish to a topic containing
`+` or `#` is a protocol error, and the broker closes the device's
connection. Devices cannot subscribe to anything, including `$SYS/#` and
`$CONTROL/#`, and cannot send dynamic security commands. The integration
tests in `internal/broker` check all of this against a real Mosquitto; see
the [threat model](threat-model.md) for the full list.

## Revocation

`POST /api/v1/orgs/{org}/devices/{id}/revoke` locks the device row, marks it
revoked and deletes the broker client and role before committing. Deleting
the client disconnects a connected device, and later connections are
refused. If the broker cannot be reached, the API answers 503 and the device
stays active, so the registry never shows a revocation the broker has not
applied. Revocation is final: a database trigger rejects any later change to
a revoked device, and a device never moves to another organization or
changes its serial. Because serials are unique per organization including
revoked devices, a replacement logger is registered under a new serial.

## Calibration

`calibration` in device responses is `ok`, `due_soon` (due within 30 days,
including the due date itself) or `overdue` (from the day after the due
date). A device can be registered with a past due date; once ingestion lands,
its readings are flagged rather than dropped.
