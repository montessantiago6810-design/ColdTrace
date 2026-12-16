variable "name" {
  description = "Prefix for every staging resource."
  type        = string
  default     = "coldtrace-staging"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{2,40}$", var.name))
    error_message = "name: lower-case letters, digits and dashes, 3–41 characters."
  }
}

variable "domain" {
  description = "Public host name of the staging dashboard (DNS CNAME to the web service)."
  type        = string

  validation {
    condition     = can(regex("^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$", var.domain))
    error_message = "domain must be a bare host name such as staging.example.com."
  }
}

variable "region" {
  description = "Render region for every resource (services reach each other privately only within one region)."
  type        = string
  default     = "frankfurt"
}

variable "image_repository" {
  description = "Registry path the image workflow pushes to, e.g. ghcr.io/<owner>."
  type        = string
}

variable "image_tag" {
  description = "Immutable image tag to deploy (the git commit SHA)."
  type        = string

  validation {
    condition     = can(regex("^[0-9a-f]{40}$", var.image_tag))
    error_message = "image_tag must be a full 40-character commit SHA; mutable tags like latest are refused."
  }
}

variable "registry_username" {
  description = "Registry user for private images; empty for public images."
  type        = string
  default     = ""
}

variable "registry_token" {
  description = "Read-only registry token for private images (TF_VAR_registry_token)."
  type        = string
  default     = ""
  sensitive   = true
}

variable "service_plan" {
  description = "Render instance plan for the API, workers, broker and dashboard."
  type        = string
  default     = "starter"
}

variable "postgres_plan" {
  description = "Managed PostgreSQL plan (paid plans keep point-in-time recovery backups)."
  type        = string
  default     = "basic_256mb"
}

variable "postgres_version" {
  description = "Managed PostgreSQL major version. Render offers no TimescaleDB: the migrations fall back to plain tables and views."
  type        = string
  default     = "17"
}

variable "postgres_disk_gb" {
  description = "Managed PostgreSQL disk size in GB."
  type        = number
  default     = 10
}

variable "postgres_sslmode" {
  description = "libpq sslmode appended to the database URL; the binaries refuse anything weaker than require in staging."
  type        = string
  default     = "require"

  validation {
    condition     = contains(["require", "verify-ca", "verify-full"], var.postgres_sslmode)
    error_message = "postgres_sslmode must be require, verify-ca or verify-full."
  }
}

variable "broker_disk_gb" {
  description = "Disk for the broker's dynamic security file and persisted QoS 1 queue."
  type        = number
  default     = 1

  validation {
    condition     = var.broker_disk_gb >= 1 && var.broker_disk_gb <= 20
    error_message = "broker_disk_gb must be between 1 and 20."
  }
}

variable "mqtt_admin_username" {
  description = "Dynamic security admin created on the broker's first start."
  type        = string
  default     = "coldtrace-admin"
}

variable "mqtt_admin_password" {
  description = "Broker admin password after a rotation (TF_VAR_mqtt_admin_password); empty uses the one Terraform generated. Change it on the running broker first (runbook: rotation)."
  type        = string
  default     = ""
  sensitive   = true

  validation {
    condition     = var.mqtt_admin_password == "" || can(regex("^[A-Za-z0-9]{24,}$", var.mqtt_admin_password))
    error_message = "mqtt_admin_password must be empty or at least 24 letters and digits."
  }
}

variable "ingest_password_generation" {
  description = "Bump to generate a new ingestor broker password; the ingestor sets it on the broker when it starts."
  type        = number
  default     = 1
}

variable "seed_demo" {
  description = "Create the fictional demo organizations and accounts before each API release (staging demo)."
  type        = bool
  default     = true
}

variable "soak_enabled" {
  description = "Run the simulator soak worker: a fresh fleet publishing in real time for soak_duration_ticks (needs seed_demo)."
  type        = bool
  default     = false
}

variable "soak_devices" {
  description = "Simulated devices registered by the soak worker."
  type        = number
  default     = 20

  validation {
    condition     = var.soak_devices >= 1 && var.soak_devices <= 1000
    error_message = "soak_devices must be between 1 and 1000."
  }
}

variable "soak_duration_ticks" {
  description = "Readings per device in a soak run, one per minute (1440 = 24 hours)."
  type        = number
  default     = 1440

  validation {
    condition     = var.soak_duration_ticks >= 1 && var.soak_duration_ticks <= 20160
    error_message = "soak_duration_ticks must be between 1 and 20160 (14 days)."
  }
}

variable "otlp_endpoint" {
  description = "OTLP/HTTP endpoint for metrics and traces; empty keeps telemetry off."
  type        = string
  default     = ""

  validation {
    condition     = var.otlp_endpoint == "" || startswith(var.otlp_endpoint, "https://")
    error_message = "otlp_endpoint must be empty or an https:// URL."
  }
}

variable "otlp_headers" {
  description = "OTEL_EXPORTER_OTLP_HEADERS for the collector, e.g. an API key (TF_VAR_otlp_headers)."
  type        = string
  default     = ""
  sensitive   = true
}

# --- Public demo (demo.tf) ---------------------------------------------------

variable "public_demo" {
  description = "Run this stack as the public demo: the demo password is published, a simulator publishes all the time and a cron job resets the data every night."
  type        = bool
  default     = false

  validation {
    condition     = !var.public_demo || var.seed_demo
    error_message = "public_demo needs seed_demo: visitors sign in with the demo accounts."
  }
}

variable "demo_password" {
  description = "Password of every demo account on the public demo. It is published, so it protects nothing; it only has to pass the API's password rules. Required with public_demo (TF_VAR_demo_password)."
  type        = string
  default     = ""
  sensitive   = true

  validation {
    condition     = !var.public_demo || (length(var.demo_password) >= 12 && !anytrue([for p in ["change-me", "changeme", "password"] : startswith(lower(var.demo_password), p)]))
    error_message = "With public_demo, demo_password must have at least 12 characters and must not start with a template value (change-me, password)."
  }
}

variable "demo_reset_schedule" {
  description = "Cron schedule (UTC) of the public demo's data reset."
  type        = string
  default     = "0 4 * * *"

  validation {
    condition     = length(split(" ", var.demo_reset_schedule)) == 5
    error_message = "demo_reset_schedule must be a five-field cron expression."
  }
}

variable "demo_simulator_devices" {
  description = "Simulated sensors the public demo's simulator registers per cycle."
  type        = number
  default     = 4

  validation {
    condition     = var.demo_simulator_devices >= 1 && var.demo_simulator_devices <= 50
    error_message = "demo_simulator_devices must be between 1 and 50."
  }
}

variable "demo_simulator_cycle_ticks" {
  description = "Readings per device (one per minute) before the demo simulator registers a fresh fleet; after a reset the stream resumes within one cycle."
  type        = number
  default     = 60

  validation {
    condition     = var.demo_simulator_cycle_ticks >= 10 && var.demo_simulator_cycle_ticks <= 1440
    error_message = "demo_simulator_cycle_ticks must be between 10 and 1440."
  }
}
