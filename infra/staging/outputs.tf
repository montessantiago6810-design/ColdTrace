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
  }
}

output "demo_password" {
  description = "Password of the fictional demo accounts (terraform output -raw demo_password)."
  value       = local.demo_password
  sensitive   = true
}
