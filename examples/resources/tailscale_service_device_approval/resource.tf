data "tailscale_device" "host" {
  hostname = "web-1"
}

resource "tailscale_service_device_approval" "example" {
  service_name = tailscale_service.example.name
  device_id    = data.tailscale_device.host.node_id
}
