output "web_url" {
  description = "Public staging URL (after the DNS CNAME points at web_onrender_url)."
  value       = local.web_origin
}

output "web_onrender_url" {
  description = "Render's own URL of the dashboard; the CNAME target for var.domain."
  value       = render_web_service.web.url
}

output "postgres_id" {
  description = "Managed PostgreSQL instance (backups and restores in the Render dashboard)."
  value       = render_postgres.main.id
}

output "service_ids" {
  description = "Render service IDs, for deploy hooks, rollbacks and log lookups."
  value = {
    web       = render_web_service.web.id
    api       = render_private_service.api.id
    broker    = render_private_service.broker.id
    ingestor  = render_background_worker.ingestor.id
    evaluator = render_background_worker.evaluator.id
    alerter   = render_background_worker.alerter.id
    soak      = var.soak_enabled ? render_background_worker.soak[0].id : null

    demo_simulator = var.public_demo ? render_background_worker.demo_simulator[0].id : null
    demo_reset     = var.public_demo ? render_cron_job.demo_reset[0].id : null
  }
}

output "demo_password" {
  description = "Password of the fictional demo accounts (terraform output -raw demo_password)."
  value       = local.demo_password
  sensitive   = true
}

output "demo_smoke_command" {
  description = "Outside-in check of the deployed dashboard (also run every 30 minutes by .github/workflows/demo-monitor.yml)."
  value       = "DEMO_WEB_URL=${local.web_origin} DEMO_SMOKE_PASSWORD=<demo password> go run ./tools/demosmoke"
}
