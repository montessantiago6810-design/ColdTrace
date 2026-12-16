locals {
  web_origin = "https://${var.domain}"

  registry_credential_id = var.registry_username == "" ? null : render_registry_credential.images[0].id

  go_image     = "${var.image_repository}/coldtrace-go"
  broker_image = "${var.image_repository}/coldtrace-broker"
  web_image    = "${var.image_repository}/coldtrace-web"

  # Render's internal connection string carries no sslmode; libpq's default
  # (prefer) could fall back to plain text, which the binaries refuse.
  pg_internal  = render_postgres.main.connection_info.internal_connection_string
  database_url = format("%s%ssslmode=%s", local.pg_internal, strcontains(local.pg_internal, "?") ? "&" : "?", var.postgres_sslmode)

  # Private-network addresses: a Render service is reachable by its slug.
  # Nothing outside Render reaches the broker or the API (see the runbook).
  mqtt_url = "tcp://${render_private_service.broker.slug}:1883"
  api_url  = "http://${render_private_service.api.slug}:8080"

  telemetry_env = var.otlp_endpoint == "" ? {
    COLDTRACE_OTEL = { value = "none" }
    } : {
    COLDTRACE_OTEL              = { value = "otlp" }
    OTEL_EXPORTER_OTLP_ENDPOINT = { value = var.otlp_endpoint }
    OTEL_EXPORTER_OTLP_HEADERS  = { value = var.otlp_headers }
    OTEL_RESOURCE_ATTRIBUTES    = { value = "deployment.environment=staging,service.version=${var.image_tag}" }
  }

  # Every Go service: staging settings and the database.
  base_env = merge({
    COLDTRACE_ENV          = { value = "staging" }
    COLDTRACE_LOG_FORMAT   = { value = "json" }
    COLDTRACE_LOG_LEVEL    = { value = "info" }
    COLDTRACE_DATABASE_URL = { value = local.database_url }
  }, local.telemetry_env)

  # Only the API (device provisioning) and the ingestor (its own account)
  # hold the broker admin credentials; the evaluator and alerter never talk
  # to the broker.
  broker_admin_env = {
    COLDTRACE_MQTT_URL            = { value = local.mqtt_url }
    COLDTRACE_MQTT_ADMIN_USERNAME = { value = var.mqtt_admin_username }
    COLDTRACE_MQTT_ADMIN_PASSWORD = { value = local.mqtt_admin_password }
  }

  mqtt_admin_password = var.mqtt_admin_password != "" ? var.mqtt_admin_password : random_password.mqtt_admin.result

  # The public demo publishes its password (var.demo_password); a private
  # staging demo uses a generated one.
  demo_password = var.public_demo ? var.demo_password : (var.seed_demo ? random_password.demo[0].result : "")

  # Deploy and crash e-mails from Render only when something fails.
  failure_notifications = {
    notifications_to_send = "failure"
  }
}

resource "render_project" "main" {
  name = var.name
  environments = {
    staging = {
      name             = "staging"
      protected_status = "unprotected"
      network_isolated = true
    }
  }
}

# --- Data -------------------------------------------------------------------

resource "render_postgres" "main" {
  name           = "${var.name}-postgres"
  region         = var.region
  plan           = var.postgres_plan
  version        = var.postgres_version
  disk_size_gb   = var.postgres_disk_gb
  database_name  = "coldtrace"
  database_user  = "coldtrace"
  environment_id = render_project.main.environments["staging"].id
  # No access from outside Render: only the services on the private network.
  ip_allow_list = []
}

# --- Secrets ----------------------------------------------------------------

# The broker admin's first password. After a rotation the current one comes
# from var.mqtt_admin_password (the broker keeps its own copy on its disk).
resource "random_password" "mqtt_admin" {
  length  = 32
  special = false
}

resource "random_password" "ingestor" {
  length  = 32
  special = false
  keepers = {
    generation = var.ingest_password_generation
  }
}

# Password of every fictional demo account (and of the soak's device admin).
resource "random_password" "demo" {
  count   = var.seed_demo && !var.public_demo ? 1 : 0
  length  = 24
  special = false
}

resource "render_registry_credential" "images" {
  count      = var.registry_username == "" ? 0 : 1
  name       = "${var.name}-registry"
  registry   = "GITHUB"
  username   = var.registry_username
  auth_token = var.registry_token
}

# --- Broker -----------------------------------------------------------------

# One instance with a disk: the dynamic security file (device credentials and
# ACLs) and the ingestor's persistent session survive restarts. Private only:
# devices outside Render are not part of staging; the soak worker publishes
# from inside the network.
resource "render_private_service" "broker" {
  name                       = "${var.name}-broker"
  region                     = var.region
  plan                       = var.service_plan
  num_instances              = 1
  environment_id             = render_project.main.environments["staging"].id
  max_shutdown_delay_seconds = 30
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.broker_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  disk = {
    name       = "${var.name}-broker-data"
    mount_path = "/mosquitto/data"
    size_gb    = var.broker_disk_gb
  }

  env_vars = {
    MQTT_ADMIN_USERNAME = { value = var.mqtt_admin_username }
    MQTT_ADMIN_PASSWORD = { value = local.mqtt_admin_password }
  }
}

# --- API --------------------------------------------------------------------

# Private as well: browsers reach it only through the dashboard's server-side
# client, which keeps the API session in its own HttpOnly cookies.
resource "render_private_service" "api" {
  name           = "${var.name}-api"
  region         = var.region
  plan           = var.service_plan
  num_instances  = 1
  environment_id = render_project.main.environments["staging"].id
  # Migrations (and the demo seed) run before any new code serves traffic;
  # a failure stops the release.
  pre_deploy_command         = "coldtrace-predeploy"
  start_command              = "coldtrace-api"
  max_shutdown_delay_seconds = 30
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  env_vars = merge(local.base_env, local.broker_admin_env, {
    COLDTRACE_HTTP_ADDR         = { value = ":8080" }
    COLDTRACE_STAGING_SEED_DEMO = { value = tostring(var.seed_demo) }
    COLDTRACE_DEMO_PASSWORD     = { value = local.demo_password }
    # Incident summaries and filter suggestions come from the deterministic
    # mock: no model credentials exist in staging or on the public demo.
    COLDTRACE_AI_PROVIDER = { value = "mock" }
  })

  depends_on = [render_private_service.broker]
}

# --- Workers ----------------------------------------------------------------

# Exactly one ingestor: its broker client ID is pinned, so a second instance
# would take over the session and disconnect the first.
resource "render_background_worker" "ingestor" {
  name                       = "${var.name}-ingestor"
  region                     = var.region
  plan                       = var.service_plan
  num_instances              = 1
  environment_id             = render_project.main.environments["staging"].id
  start_command              = "coldtrace-ingestor"
  max_shutdown_delay_seconds = 30
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  env_vars = merge(local.base_env, local.broker_admin_env, {
    COLDTRACE_INGEST_MQTT_PASSWORD = { value = random_password.ingestor.result }
  })

  depends_on = [render_private_service.api]
}

resource "render_background_worker" "evaluator" {
  name                       = "${var.name}-evaluator"
  region                     = var.region
  plan                       = var.service_plan
  num_instances              = 1
  environment_id             = render_project.main.environments["staging"].id
  start_command              = "coldtrace-evaluator"
  max_shutdown_delay_seconds = 30
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  env_vars = local.base_env

  depends_on = [render_private_service.api]
}

# Notifications go to the log in staging (no email provider yet).
resource "render_background_worker" "alerter" {
  name                       = "${var.name}-alerter"
  region                     = var.region
  plan                       = var.service_plan
  num_instances              = 1
  environment_id             = render_project.main.environments["staging"].id
  start_command              = "coldtrace-alerter"
  max_shutdown_delay_seconds = 30
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  env_vars = merge(local.base_env, {
    COLDTRACE_NOTIFY = { value = "log" }
  })

  depends_on = [render_private_service.api]
}

# The 24-hour soak (off by default): registers a fresh fleet through the API
# and publishes over MQTT in real time (deploy/staging/soak.sh).
resource "render_background_worker" "soak" {
  count                      = var.soak_enabled ? 1 : 0
  name                       = "${var.name}-soak"
  region                     = var.region
  plan                       = var.service_plan
  num_instances              = 1
  environment_id             = render_project.main.environments["staging"].id
  start_command              = "coldtrace-soak"
  max_shutdown_delay_seconds = 10
  notification_override      = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  env_vars = {
    COLDTRACE_API_URL      = { value = local.api_url }
    COLDTRACE_MQTT_URL     = { value = local.mqtt_url }
    COLDTRACE_SIM_PASSWORD = { value = local.demo_password }
    SOAK_DEVICES           = { value = tostring(var.soak_devices) }
    SOAK_DURATION          = { value = tostring(var.soak_duration_ticks) }
  }

  lifecycle {
    precondition {
      condition     = var.seed_demo
      error_message = "soak_enabled needs seed_demo: the soak registers devices as the demo device admin."
    }
  }

  depends_on = [render_background_worker.ingestor]
}

# --- Dashboard --------------------------------------------------------------

resource "render_web_service" "web" {
  name              = "${var.name}-web"
  region            = var.region
  plan              = var.service_plan
  num_instances     = 1
  environment_id    = render_project.main.environments["staging"].id
  health_check_path = "/healthz"

  notification_override = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.web_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  custom_domains = [{ name = var.domain }]

  env_vars = {
    PORT              = { value = "3000" }
    COLDTRACE_API_URL = { value = local.api_url }
    # adapter-node builds request URLs (and the dashboard's Secure cookie
    # decision) from ORIGIN; TLS ends at Render's edge.
    ORIGIN = { value = local.web_origin }
  }

  depends_on = [render_private_service.api]
}
