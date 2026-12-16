# --- Public demo --------------------------------------------------------------
#
# With public_demo = true the stack becomes the public demo:
#   - the demo accounts' password is var.demo_password, which is published;
#   - a simulator worker registers a small fleet as the demo device admin and
#     publishes over MQTT all the time (coldtrace-soak with SOAK_REPEAT), so
#     the board, the pipeline page and the alerts always have live data;
#   - a cron job resets the data every night (coldtrace-demo-reset: migrate
#     down to 0, up, seed), because visitors may change anything their role
#     allows;
#   - the AI features use the mock model (set on the API for every stack).
# Monitoring: Render e-mails on failed deploys, crashes and failed resets
# (notification_override), and .github/workflows/demo-monitor.yml signs in
# from outside every 30 minutes (tools/demosmoke).

resource "render_background_worker" "demo_simulator" {
  count                      = var.public_demo ? 1 : 0
  name                       = "${var.name}-demo-simulator"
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
    SOAK_PREFIX            = { value = "DEMO" }
    SOAK_REPEAT            = { value = "true" }
    SOAK_DEVICES           = { value = tostring(var.demo_simulator_devices) }
    SOAK_DURATION          = { value = tostring(var.demo_simulator_cycle_ticks) }
    SOAK_DIR               = { value = "/tmp/coldtrace-demo" }
  }

  depends_on = [render_background_worker.ingestor]
}

resource "render_cron_job" "demo_reset" {
  count                 = var.public_demo ? 1 : 0
  name                  = "${var.name}-demo-reset"
  region                = var.region
  plan                  = var.service_plan
  schedule              = var.demo_reset_schedule
  environment_id        = render_project.main.environments["staging"].id
  start_command         = "coldtrace-demo-reset"
  notification_override = local.failure_notifications

  runtime_source = {
    image = {
      image_url              = local.go_image
      tag                    = var.image_tag
      registry_credential_id = local.registry_credential_id
    }
  }

  # The database only: the job never talks to the broker.
  env_vars = merge(local.base_env, {
    COLDTRACE_PUBLIC_DEMO   = { value = "true" }
    COLDTRACE_DEMO_PASSWORD = { value = local.demo_password }
  })

  depends_on = [render_private_service.api]
}
