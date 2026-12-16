# Staging: infrastructure, deployment and rotation runbook

Staging runs the same commit of every part of ColdTrace on
[Render](https://render.com), described in Terraform under
[`infra/staging`](../../infra/staging). It holds only the fictional demo
organizations and simulated devices — never real shipments.

> Status: the Terraform is validated and tested against mocked providers in
> CI, and every image step was replayed locally (see [Verification](#verification)).
> It has not been applied to a Render account yet.

## What runs where

```mermaid
flowchart LR
    browser([Browser]) -- https --> WEB
    subgraph render[Render project, staging environment, private network]
        WEB[web service<br/>coldtrace-web :3000<br/>/healthz]
        API[private service<br/>coldtrace-go: coldtrace-api :8080<br/>pre-deploy: coldtrace-predeploy]
        BRK[private service + 1 GB disk<br/>coldtrace-broker :1883]
        ING[worker: coldtrace-ingestor]
        EV[worker: coldtrace-evaluator]
        AL[worker: coldtrace-alerter]
        SOAK[worker: coldtrace-soak<br/>optional]
        PG[(managed PostgreSQL 17<br/>no outside access)]
    end
    WEB -- server-side API client --> API
    API -- dynsec admin --> BRK
    ING -- subscribe --> BRK
    SOAK -- register devices --> API
    SOAK -- publish as devices --> BRK
    API & ING & EV & AL -- sslmode=require --> PG
```

| Service | Image (Dockerfile target) | Command | Instances | Secrets it holds |
|---|---|---|---|---|
| `web` (public, custom domain) | `coldtrace-web` (`web`) | `node build` | 1 | none |
| `api` (private) | `coldtrace-go` (`go`) | `coldtrace-api`; pre-deploy `coldtrace-predeploy` | 1 | database, broker admin, demo password |
| `broker` (private, disk) | `coldtrace-broker` (`broker`) | entrypoint | 1 (one disk) | broker admin (first start only) |
| `ingestor` | `coldtrace-go` | `coldtrace-ingestor` | exactly 1 (pinned MQTT client ID) | database, broker admin, ingestor password |
| `evaluator` | `coldtrace-go` | `coldtrace-evaluator` | 1 | database |
| `alerter` | `coldtrace-go` | `coldtrace-alerter` (notifications to the log) | 1 | database |
| `soak` (`soak_enabled`) | `coldtrace-go` | `coldtrace-soak` | 0 or 1 | demo password |

Decisions worth knowing:

- **No TimescaleDB.** Render's PostgreSQL has no TimescaleDB extension; the
  migrations detect that and create plain tables and views instead of the
  hypertable, compression and continuous aggregates
  ([docs/shipments.md](../shipments.md)). Queries and results are the same;
  rollups are computed at read time, so large time ranges are slower.
- **No public MQTT.** Render exposes only HTTP(S) publicly, so the broker
  is private. Devices outside Render are not part of staging; the soak
  worker plays the fleet from inside the network. Gateways' signed HTTP
  backfill would need the API to be public, which it is not yet.
- **The API is private.** Browsers talk only to the dashboard, whose
  server-side client keeps the API session in its own HttpOnly cookies.
- **Database TLS is enforced twice:** Terraform appends
  `sslmode=require` (or stricter) to the internal connection string, and
  the binaries refuse a non-loopback database URL without it whenever
  `COLDTRACE_ENV` is `staging` or `production`.
- **Least privilege for broker credentials:** only the API (device
  provisioning) and the ingestor (it creates its own subscribe-only
  account) get the dynamic security admin; the evaluator, alerter, soak and
  dashboard do not.
- **Demo data.** With `seed_demo = true` (default) the pre-deploy step runs
  `coldtrace-seed -allow-staging`, which creates or updates the fictional
  demo organizations and accounts with a generated password. `cmd/seed`
  refuses staging without that flag and never seeds production.

## First-time setup

Prerequisites: a Render account and API key, an S3 bucket for the
Terraform state (encrypted, versioned, access-controlled), and the three
images pushed for one commit.

1. Run the **Staging images** workflow (Actions → Staging images → Run
   workflow) on the commit to deploy. It pushes
   `ghcr.io/<owner>/coldtrace-{go,broker,web}:<full SHA>`. For private
   packages create a read-only token for `TF_VAR_registry_token` and set
   `registry_username`.
2. In `infra/staging`, copy `backend.hcl.example` → `backend.hcl` and
   `staging.tfvars.example` → `staging.tfvars` (both gitignored) and fill
   them in.
3. Apply:

   ```sh
   export RENDER_API_KEY=… RENDER_OWNER_ID=…
   terraform init -backend-config=backend.hcl
   terraform plan -var-file=staging.tfvars -out=staging.plan
   terraform apply staging.plan
   ```

4. Point the DNS name in `domain` at `terraform output web_onrender_url`
   (CNAME) and wait for Render's certificate.
5. Read the demo password with `terraform output -raw demo_password` and
   sign in at the staging URL as `devi@nordic-pharma.example` (device admin)
   or any other demo account from [docs/setup.md](../setup.md).

The broker creates its dynamic security file on the first start of its
empty disk, with the admin account Terraform generated. Later starts keep
the file (device clients and roles live there).

## Deploying a new version

Every service runs the same image tag, a full commit SHA (Terraform refuses
`latest` and short tags).

1. Run the **Staging images** workflow on the new commit.
2. `terraform plan -var-file=staging.tfvars -var image_tag=<sha> -out=staging.plan`
   — the plan should change only image tags (and anything the commit
   changed in `infra/staging`).
3. `terraform apply staging.plan`. Render rolls the services in dependency
   order: broker → API (its pre-deploy step migrates and seeds first; a
   failure stops the release and the old version keeps serving) → ingestor,
   evaluator, alerter → dashboard.
4. Check: the dashboard's overview shows the API healthy; `/pipeline`
   (signed in as a dispatcher, site manager or device admin) shows no
   critical check; the API, ingestor and evaluator logs show their start
   lines without errors.

Workers stop gracefully on SIGTERM within `max_shutdown_delay_seconds`:
the ingestor acknowledges only committed readings, so anything in flight is
redelivered by the broker after the restart; the evaluator and job runner
resume from their stored watermarks and leases.

## Rollback

**Code only (no new migration in the release):** re-apply the previous
SHA — `terraform apply -var image_tag=<previous sha>` with the same tfvars.
Render's own "rollback to a previous deploy" button also works for a quick
fix, but Terraform will undo it on the next apply unless `image_tag` is
changed too.

**The release added a migration:** migrations run forward only in the
pre-deploy step. Before rolling the code back, decide:

- If the new migration only added tables, columns or views the old code
  ignores, re-apply the previous SHA and leave the schema as it is.
- Otherwise roll the schema back first, from a Render shell on the API
  service: `coldtrace-migrate status`, then
  `coldtrace-migrate down-to <version the previous release expects>`.
  Several down migrations refuse or discard data on purpose (e.g. alert
  statuses fold back to open) — read the migration first.
- If data is damaged, restore the managed PostgreSQL from a point in time
  (Render dashboard → the database → Recovery) into a new instance, then
  point the services at it. Paid plans keep point-in-time backups.

A failed pre-deploy (migration error) needs no rollback: the old version is
still serving. Fix forward with a new commit.

## Credential rotation

### Broker admin password

The broker keeps its accounts in the dynamic security file on its disk;
redeploying with a new password does **not** change it there. Change it on
the running broker first, then hand the new value to the API and ingestor:

1. Generate a new password (24+ letters and digits, e.g.
   `openssl rand -hex 16`).
2. Open a shell on the broker service (Render dashboard → broker → Shell)
   and set it while still authenticating with the current one:

   ```sh
   mosquitto_ctrl -u coldtrace-admin -P '<current>' dynsec setClientPassword coldtrace-admin '<new>'
   ```

   The current one is `var.mqtt_admin_password` if it was rotated before,
   else the generated `random_password.mqtt_admin` in the Terraform state.
3. Store the new value where the deployer's secrets live and apply with it:
   `TF_VAR_mqtt_admin_password='<new>' terraform apply -var-file=staging.tfvars`.
   The API and ingestor restart with it (and the broker service's own copy,
   used only on a first start of an empty disk, follows). Between steps 2
   and 3, device registration and revocation answer 503 (they fail
   closed); readings keep flowing because the ingestor and devices use
   their own accounts.

### Ingestor password

Bump `ingest_password_generation` and apply. On start the ingestor sets its
own password on the broker (`setClientPassword` with the admin account), so
no broker step is needed. Its persistent session survives, so queued
readings are delivered after the restart.

### Device credentials

Device secrets are shown once at registration and stored only as hashes.
There is no in-place rotation yet: revoke the device (its broker client is
disabled at once) and register it again under a new serial — a revoked
serial is never reused, so its evidence stays unambiguous. For the soak
fleet, restarting the soak worker registers a fresh fleet.

### Database password

Render manages it: rotate the credential in the Render dashboard, then run
`terraform apply` so every service receives the new internal connection
string.

### Demo password

`terraform apply -replace='random_password.demo[0]'`; the next API release
re-seeds every demo account with it.

## Public demo

`public_demo = true` turns this stack into the public demo: published demo
password, a simulator that publishes all the time, a nightly data reset and
an outside-in smoke test every 30 minutes — see [public demo](public-demo.md).

## Soak run (24 hours)

1. Set `soak_enabled = true` (optionally `soak_devices`) and apply. The
   soak worker registers `soak_devices` sensors as `devi@nordic-pharma.example`
   under a serial prefix `SOAK<UTC start time>` and publishes one reading per
   sensor per minute in real time for `soak_duration_ticks` minutes, with
   duplicates, reordering, gaps and one skewed clock. Its log ends with
   `measured N readings: sent M messages (… duplicates, … delayed), L lost in gaps`
   and the worker then idles.
2. Correctness check, from a shell on the API service: every distinct
   reading the simulator measured and did not drop in a gap is stored
   exactly once, so this count must equal `N − L` from the log:

   ```sql
   SELECT count(*) FROM readings r JOIN devices d ON d.id = r.device_id
   WHERE d.serial LIKE 'SOAK20261215T0900%';
   ```

   and no reading is stored twice:

   ```sql
   SELECT count(*) FROM (SELECT device_id, seq, measured_at FROM readings
     GROUP BY 1, 2, 3 HAVING count(*) > 1) d;   -- 0
   ```

3. During the run, `/pipeline` should stay `ok` apart from the sensors in a
   simulated gap; the ingest counters show the duplicates the broker
   delivered and the database refused.
4. Set `soak_enabled = false` and apply to remove the worker. The devices
   stay registered; revoke them from `/devices` if they are no longer
   wanted.

## Verification

What was checked for this setup, without a Render account:

- `terraform fmt`, `validate` and `terraform test` (11 runs on mocked
  providers at the time; 14 with the [public demo](public-demo.md) runs):
  wiring, TLS in the database URL, which service holds which
  secret, single instances, the soak switch and its demo-account
  precondition, a rotated admin password, image tags, input validation.
- The Dockerfile steps replayed by hand: all seven binaries built with
  `CGO_ENABLED=0`; `coldtrace-predeploy` with `COLDTRACE_ENV=staging`
  migrated and seeded an empty database twice, refused production without
  touching the schema and refused a bad seed flag; the broker entrypoint
  created the dynamic security file on an empty data directory, refused a
  short admin password, kept the file across a restart and accepted the
  rotated admin password afterwards (the old one refused); the API and
  ingestor in staging mode plus `coldtrace-soak` (5 devices, 6 ticks)
  stored every reading once; the built dashboard served `/healthz` and
  signed in against the staging-mode API with Secure cookies.
- Not run here: `docker build` itself (no Docker on the build machine — CI
  builds and starts the three images), an actual apply, the 24-hour soak.
