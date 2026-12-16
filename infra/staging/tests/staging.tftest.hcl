# Plans the staging stack against mocked providers: no cloud account or
# credentials needed, so CI runs it on every change (`terraform test`).

mock_provider "render" {
  mock_resource "render_postgres" {
    defaults = {
      connection_info = {
        internal_connection_string = "postgresql://coldtrace:dbsecret@dpg-staging-a/coldtrace"
      }
    }
  }
  mock_resource "render_private_service" {
    defaults = {
      slug = "coldtrace-staging-svc"
    }
  }
}

mock_provider "random" {
  mock_resource "random_password" {
    defaults = {
      result = "generatedsecret0123456789abcdef"
    }
  }
}

variables {
  domain           = "staging.coldtrace.example"
  image_repository = "ghcr.io/example"
  image_tag        = "e2ef291aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
}

run "wires_the_services_together" {
  command = apply

  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_DATABASE_URL"].value == "postgresql://coldtrace:dbsecret@dpg-staging-a/coldtrace?sslmode=require"
    error_message = "the API must use the managed PostgreSQL private connection string over TLS"
  }
  assert {
    condition = alltrue([for env in [
      render_private_service.api.env_vars,
      render_background_worker.ingestor.env_vars,
      render_background_worker.evaluator.env_vars,
      render_background_worker.alerter.env_vars,
    ] : env["COLDTRACE_ENV"].value == "staging" && env["COLDTRACE_DATABASE_URL"].value == render_private_service.api.env_vars["COLDTRACE_DATABASE_URL"].value && env["COLDTRACE_LOG_FORMAT"].value == "json"])
    error_message = "every Go service runs with staging settings against the same database"
  }
  assert {
    condition     = render_private_service.api.pre_deploy_command == "coldtrace-predeploy" && render_private_service.api.env_vars["COLDTRACE_STAGING_SEED_DEMO"].value == "true"
    error_message = "migrations and the demo seed must run before each API release"
  }
  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_MQTT_URL"].value == "tcp://coldtrace-staging-svc:1883" && render_background_worker.ingestor.env_vars["COLDTRACE_MQTT_URL"].value == "tcp://coldtrace-staging-svc:1883"
    error_message = "the API and the ingestor must reach the broker on the private network"
  }
  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_MQTT_ADMIN_PASSWORD"].value == render_private_service.broker.env_vars["MQTT_ADMIN_PASSWORD"].value && render_background_worker.ingestor.env_vars["COLDTRACE_MQTT_ADMIN_PASSWORD"].value == render_private_service.broker.env_vars["MQTT_ADMIN_PASSWORD"].value
    error_message = "the API and the ingestor must share the broker's admin account"
  }
  assert {
    condition     = !contains(keys(render_background_worker.evaluator.env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD") && !contains(keys(render_background_worker.alerter.env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD") && !contains(keys(render_web_service.web.env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD")
    error_message = "only the API and the ingestor may hold broker admin credentials"
  }
  assert {
    condition     = length(render_background_worker.ingestor.env_vars["COLDTRACE_INGEST_MQTT_PASSWORD"].value) >= 16 && !contains(keys(render_private_service.api.env_vars), "COLDTRACE_INGEST_MQTT_PASSWORD")
    error_message = "the ingestor's own broker password (16+ characters) goes to the ingestor only"
  }
  assert {
    condition     = render_background_worker.ingestor.num_instances == 1 && render_private_service.broker.num_instances == 1
    error_message = "one ingestor (pinned client ID) and one broker (one disk)"
  }
  assert {
    condition     = render_private_service.broker.disk.mount_path == "/mosquitto/data"
    error_message = "the broker must keep its dynamic security file on a disk"
  }
  assert {
    condition     = render_background_worker.alerter.env_vars["COLDTRACE_NOTIFY"].value == "log"
    error_message = "staging notifications go to the log"
  }
  assert {
    condition     = render_web_service.web.env_vars["COLDTRACE_API_URL"].value == "http://coldtrace-staging-svc:8080" && render_web_service.web.env_vars["ORIGIN"].value == "https://staging.coldtrace.example" && render_web_service.web.health_check_path == "/healthz"
    error_message = "the dashboard must call the API privately and know its public https origin"
  }
  assert {
    condition     = contains([for d in render_web_service.web.custom_domains : d.name], "staging.coldtrace.example")
    error_message = "the dashboard must serve the staging domain"
  }
  assert {
    condition     = length(render_postgres.main.ip_allow_list) == 0
    error_message = "PostgreSQL must refuse connections from outside Render"
  }
  assert {
    condition = alltrue([for img in [
      render_private_service.api.runtime_source.image,
      render_private_service.broker.runtime_source.image,
      render_background_worker.ingestor.runtime_source.image,
      render_background_worker.evaluator.runtime_source.image,
      render_background_worker.alerter.runtime_source.image,
      render_web_service.web.runtime_source.image,
    ] : img.tag == var.image_tag && img.registry_credential_id == null])
    error_message = "every service must run the same commit; public images need no registry credential"
  }
  assert {
    condition     = render_private_service.broker.runtime_source.image.image_url == "ghcr.io/example/coldtrace-broker" && render_web_service.web.runtime_source.image.image_url == "ghcr.io/example/coldtrace-web" && render_background_worker.evaluator.runtime_source.image.image_url == "ghcr.io/example/coldtrace-go"
    error_message = "each service runs its Dockerfile target's image"
  }
  assert {
    condition     = length(render_background_worker.soak) == 0
    error_message = "the soak worker is off by default"
  }
  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_OTEL"].value == "none"
    error_message = "telemetry stays off without a collector"
  }
  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_AI_PROVIDER"].value == "mock"
    error_message = "the AI features use the mock model in staging"
  }
  assert {
    condition = alltrue([for n in [
      render_private_service.api.notification_override,
      render_private_service.broker.notification_override,
      render_background_worker.ingestor.notification_override,
      render_background_worker.evaluator.notification_override,
      render_background_worker.alerter.notification_override,
      render_web_service.web.notification_override,
    ] : n.notifications_to_send == "failure"])
    error_message = "every service notifies the owner on failed deploys and crashes"
  }
  assert {
    condition     = length(render_background_worker.demo_simulator) == 0 && length(render_cron_job.demo_reset) == 0 && length(random_password.demo) == 1
    error_message = "a private staging stack has no public demo parts and a generated demo password"
  }
}

run "public_demo_publishes_resets_and_monitors" {
  command = apply

  variables {
    public_demo   = true
    demo_password = "published-demo-pass-2026"
  }

  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_DEMO_PASSWORD"].value == "published-demo-pass-2026" && length(random_password.demo) == 0
    error_message = "the public demo seeds the published password instead of a generated one"
  }
  assert {
    condition     = render_background_worker.demo_simulator[0].start_command == "coldtrace-soak" && render_background_worker.demo_simulator[0].env_vars["SOAK_REPEAT"].value == "true" && render_background_worker.demo_simulator[0].env_vars["SOAK_PREFIX"].value == "DEMO" && render_background_worker.demo_simulator[0].env_vars["SOAK_DURATION"].value == "60" && render_background_worker.demo_simulator[0].env_vars["SOAK_DEVICES"].value == "4"
    error_message = "the demo simulator registers a small fleet every hour, forever"
  }
  assert {
    condition     = render_background_worker.demo_simulator[0].env_vars["COLDTRACE_SIM_PASSWORD"].value == "published-demo-pass-2026" && render_background_worker.demo_simulator[0].env_vars["COLDTRACE_MQTT_URL"].value == "tcp://coldtrace-staging-svc:1883" && !contains(keys(render_background_worker.demo_simulator[0].env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD")
    error_message = "the simulator signs in as the demo device admin, publishes privately and never holds broker admin credentials"
  }
  assert {
    condition     = render_cron_job.demo_reset[0].start_command == "coldtrace-demo-reset" && render_cron_job.demo_reset[0].schedule == "0 4 * * *" && render_cron_job.demo_reset[0].runtime_source.image.tag == var.image_tag && render_cron_job.demo_reset[0].runtime_source.image.image_url == "ghcr.io/example/coldtrace-go"
    error_message = "the reset runs nightly from the deployed Go image"
  }
  assert {
    condition     = render_cron_job.demo_reset[0].env_vars["COLDTRACE_PUBLIC_DEMO"].value == "true" && render_cron_job.demo_reset[0].env_vars["COLDTRACE_ENV"].value == "staging" && render_cron_job.demo_reset[0].env_vars["COLDTRACE_DATABASE_URL"].value == render_private_service.api.env_vars["COLDTRACE_DATABASE_URL"].value && render_cron_job.demo_reset[0].env_vars["COLDTRACE_DEMO_PASSWORD"].value == "published-demo-pass-2026"
    error_message = "the reset needs the staging database, the public demo flag and the demo password"
  }
  assert {
    condition     = !contains(keys(render_cron_job.demo_reset[0].env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD")
    error_message = "the reset never talks to the broker"
  }
  assert {
    condition     = render_cron_job.demo_reset[0].notification_override.notifications_to_send == "failure" && render_background_worker.demo_simulator[0].notification_override.notifications_to_send == "failure"
    error_message = "a failed reset or a crashing simulator notifies the owner"
  }
  assert {
    condition     = output.service_ids.demo_reset != null && strcontains(output.demo_smoke_command, "DEMO_WEB_URL=https://staging.coldtrace.example")
    error_message = "outputs name the demo parts and the smoke command"
  }
}

run "public_demo_needs_the_demo_accounts" {
  command = plan

  variables {
    public_demo   = true
    seed_demo     = false
    demo_password = "published-demo-pass-2026"
  }

  expect_failures = [var.public_demo]
}

run "public_demo_refuses_a_template_password" {
  command = plan

  variables {
    public_demo   = true
    demo_password = "change-me-please"
  }

  expect_failures = [var.demo_password]
}

run "soak_worker_registers_and_publishes_privately" {
  command = apply

  variables {
    soak_enabled = true
    soak_devices = 50
  }

  assert {
    condition     = render_background_worker.soak[0].start_command == "coldtrace-soak" && render_background_worker.soak[0].env_vars["SOAK_DEVICES"].value == "50" && render_background_worker.soak[0].env_vars["SOAK_DURATION"].value == "1440"
    error_message = "the soak runs 24 hours with the chosen fleet size"
  }
  assert {
    condition     = render_background_worker.soak[0].env_vars["COLDTRACE_API_URL"].value == "http://coldtrace-staging-svc:8080" && render_background_worker.soak[0].env_vars["COLDTRACE_MQTT_URL"].value == "tcp://coldtrace-staging-svc:1883"
    error_message = "the soak reaches the API and the broker on the private network"
  }
  assert {
    condition     = render_background_worker.soak[0].env_vars["COLDTRACE_SIM_PASSWORD"].value == render_private_service.api.env_vars["COLDTRACE_DEMO_PASSWORD"].value && !contains(keys(render_background_worker.soak[0].env_vars), "COLDTRACE_MQTT_ADMIN_PASSWORD")
    error_message = "the soak signs in as the demo device admin and never holds broker admin credentials"
  }
}

run "soak_needs_the_demo_accounts" {
  command = plan

  variables {
    soak_enabled = true
    seed_demo    = false
  }

  expect_failures = [render_background_worker.soak]
}

run "telemetry_goes_to_the_collector" {
  command = plan

  variables {
    otlp_endpoint = "https://otlp.example.com"
    otlp_headers  = "x-api-key=example"
  }

  assert {
    condition     = render_background_worker.evaluator.env_vars["COLDTRACE_OTEL"].value == "otlp" && render_background_worker.evaluator.env_vars["OTEL_EXPORTER_OTLP_ENDPOINT"].value == "https://otlp.example.com"
    error_message = "an endpoint turns OTLP export on for the Go services"
  }
}

run "rotated_admin_password_reaches_api_and_ingestor" {
  command = plan

  variables {
    mqtt_admin_password = "rotatedAdminPassword0123456789"
  }

  assert {
    condition     = render_private_service.api.env_vars["COLDTRACE_MQTT_ADMIN_PASSWORD"].value == "rotatedAdminPassword0123456789" && render_background_worker.ingestor.env_vars["COLDTRACE_MQTT_ADMIN_PASSWORD"].value == "rotatedAdminPassword0123456789"
    error_message = "a rotated admin password must replace the generated one everywhere"
  }
}

run "refuses_a_weak_admin_password" {
  command = plan

  variables {
    mqtt_admin_password = "short"
  }

  expect_failures = [var.mqtt_admin_password]
}

run "private_images_use_a_registry_credential" {
  command = plan

  variables {
    registry_username = "example"
    registry_token    = "read-only-token"
  }

  assert {
    condition     = length(render_registry_credential.images) == 1
    error_message = "a registry user creates one credential"
  }
}

run "refuses_mutable_image_tags" {
  command = plan

  variables {
    image_tag = "latest"
  }

  expect_failures = [var.image_tag]
}

run "refuses_plain_text_database_connections" {
  command = plan

  variables {
    postgres_sslmode = "prefer"
  }

  expect_failures = [var.postgres_sslmode]
}

run "refuses_a_plain_text_collector" {
  command = plan

  variables {
    otlp_endpoint = "http://collector:4318"
  }

  expect_failures = [var.otlp_endpoint]
}

run "refuses_a_url_as_domain" {
  command = plan

  variables {
    domain = "https://staging.coldtrace.example/"
  }

  expect_failures = [var.domain]
}
