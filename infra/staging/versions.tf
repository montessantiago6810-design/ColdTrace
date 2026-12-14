terraform {
  required_version = ">= 1.10"

  required_providers {
    render = {
      source  = "render-oss/render"
      version = "~> 1.9"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
  }

  # State holds the generated broker and demo passwords and the database
  # connection string, so it lives in an encrypted, access-controlled bucket —
  # never in the repository. Settings come from a file outside git:
  #   terraform init -backend-config=backend.hcl
  backend "s3" {}
}

# Credentials come from the environment, never from files in the repository:
#   RENDER_API_KEY / RENDER_OWNER_ID
provider "render" {
  # Each service starts only after the one it depends on is live (the API's
  # pre-deploy migration runs before the workers and the dashboard roll).
  wait_for_deploy_completion = true
}
