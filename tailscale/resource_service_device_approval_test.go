// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestProvider_TailscaleServiceDeviceApproval(t *testing.T) {
	const resourceName = "tailscale_service_device_approval.connector"
	const path = "/api/v2/tailnet/-/services/svc:db/device/nNode1/approved"

	var mu sync.Mutex
	approved := false
	handle := func(method, p string) TestResponse {
		mu.Lock()
		defer mu.Unlock()
		if p != path {
			return TestResponse{Code: http.StatusNotFound, Body: map[string]string{"message": "not found: " + p}}
		}
		if method == http.MethodPost {
			var body struct{ Approved bool }
			if err := json.Unmarshal(testServer.Body.Bytes(), &body); err != nil {
				return TestResponse{Code: http.StatusBadRequest}
			}
			approved = body.Approved
		}
		return TestResponse{Code: http.StatusOK, Body: map[string]bool{"approved": approved, "autoApproved": false}}
	}
	isApproved := func(want bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			if approved != want {
				return fmt.Errorf("approved = %v, want %v", approved, want)
			}
			return nil
		}
	}

	const config = `
		resource "tailscale_service_device_approval" "connector" {
			service_name = "svc:db"
			device_id    = "nNode1"
		}`
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		CheckDestroy:             isApproved(false),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeTestCheckFunc(
					isApproved(true),
					resource.TestCheckResourceAttr(resourceName, "id", "svc:db/nNode1"),
					resource.TestCheckResourceAttr(resourceName, "auto_approved", "false"),
				),
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateId:     "svc:db/nNode1",
				ImportStateVerify: true,
			},
		},
	})
}
