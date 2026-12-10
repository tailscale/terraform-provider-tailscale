resource "tailscale_service" "example" {
  name    = "svc:my-service"
  comment = "My service"
  ports   = ["tcp:443"]
  tags    = ["tag:web"]
}

# A Tailscale-native PAM service, served by PAM connectors tagged tag:pam-connector.
resource "tailscale_service" "postgres" {
  name         = "svc:postgres"
  display_name = "Production PostgreSQL"
  ports        = ["tcp:5432"]
  tags         = ["tag:pam-connector"]

  postgresql {
    recording_enabled = true

    standard {
      hostname = "db.internal.example.com"
      port     = 5432
      database = "app"

      password_auth {
        username = "pam"
        password = var.postgres_password
      }
    }
  }
}

# An HTTP PAM service that adds headers to each request to the upstream.
resource "tailscale_service" "intranet" {
  name  = "svc:intranet"
  ports = ["tcp:443"]

  http {

    standard {
      hostname    = "intranet.internal.example.com"
      port        = 443
      scheme      = "https"
      host_header = "intranet.example.com"

      headers {
        key   = "X-Forwarded-Proto"
        value = "https"
      }

      # A header that carries a credential.
      secret_headers {
        key   = "Authorization"
        value = "Bearer ${var.intranet_token}"
      }
    }
  }
}
