resource "tailscale_tailnet_key" "rotating_key" {
  reusable        = true
  expiry          = 7 * 24 * 60 * 60
  rotation_period = 5 * 24 * 60 * 60

  lifecycle {
    create_before_destroy = true
  }
}
