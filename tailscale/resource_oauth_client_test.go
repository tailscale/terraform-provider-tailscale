// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"tailscale.com/client/tailscale/v2"
)

func TestProvider_TailscaleOAuthClient(t *testing.T) {
	const testOAuthClient = `
	resource "tailscale_oauth_client" "example_oauth_client" {
		description = "Example OAuth client"
		scopes      = ["auth_keys", "devices:core"]
		tags        = ["tag:test"]
	}`

	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.ResponseCode = http.StatusOK
			testServer.ResponseBody = tailscale.Key{
				ID:  "test",
				Key: "thisisatestclient",
			}
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			testResourceCreated("tailscale_oauth_client.example_oauth_client", testOAuthClient),
			testResourceDestroyed("tailscale_oauth_client.example_oauth_client", testOAuthClient),
		},
	})
}

func TestAccTailscaleOAuthClient(t *testing.T) {
	const resourceName = "tailscale_oauth_client.test_client"

	const testOAuthClientCreate = `
		resource "tailscale_oauth_client" "test_client" {
			description = "Test client"
			scopes      = ["auth_keys", "devices:core"]
			tags        = ["tag:test"]
		}`

	const testOAuthClientUpdate = `
		resource "tailscale_oauth_client" "test_client" {
			description = "Updated description"
			scopes      = ["auth_keys:read"]
		}`

	const testOauthClientOptionalUnset = `
		resource "tailscale_oauth_client" "test_client" {
			scopes      = ["auth_keys:read"]
		}`

	const testOauthClientOptionalEmpty = `
		resource "tailscale_oauth_client" "test_client" {
			description = ""
			scopes      = ["auth_keys:read"]
			tags        = []
		}`

	var expectedOAuthClientCreated tailscale.Key
	expectedOAuthClientCreated.Description = "Test client"
	expectedOAuthClientCreated.KeyType = "client"
	expectedOAuthClientCreated.Scopes = []string{"auth_keys", "devices:core"}
	expectedOAuthClientCreated.Tags = []string{"tag:test"}

	var expectedOAuthClientUpdated tailscale.Key
	expectedOAuthClientUpdated.Description = "Updated description"
	expectedOAuthClientUpdated.KeyType = "client"
	expectedOAuthClientUpdated.Scopes = []string{"auth_keys:read"}
	expectedOAuthClientUpdated.Tags = nil

	checkProperties := func(expected *tailscale.Key) func(client *tailscale.Client, rs *terraform.ResourceState) error {
		return func(client *tailscale.Client, rs *terraform.ResourceState) error {
			actual, err := client.Keys().Get(context.Background(), rs.Primary.ID)
			if err != nil {
				return err
			}

			if actual.Created.IsZero() {
				return errors.New("created should be set")
			}

			// don't compare server-side generated fields
			actual.Created = time.Time{}
			actual.Updated = time.Time{}
			actual.ID = ""
			actual.UserID = ""

			if err := assertEqual(expected, actual, "wrong key"); err != nil {
				return err
			}

			return nil
		}
	}

	checkOAuthClientDeleted := func(client *tailscale.Client, rs *terraform.ResourceState) error {
		key, err := client.Keys().Get(context.Background(), rs.Primary.ID)
		if err != nil {
			return fmt.Errorf("unexpected error while checking if oauth client was deleted: %w", err)
		}

		if !key.Invalid {
			return fmt.Errorf("oauth client is still valid on server")
		}
		if key.Revoked.IsZero() {
			return fmt.Errorf("oauth client was not revoked on server")
		}

		return nil
	}

	createCheck := resource.ComposeTestCheckFunc(
		checkResourceRemoteProperties(resourceName,
			checkProperties(&expectedOAuthClientCreated),
		),
		resource.TestCheckResourceAttr(resourceName, "description", "Test client"),
		resource.TestCheckResourceAttr(resourceName, "scopes.0", "auth_keys"),
		resource.TestCheckResourceAttr(resourceName, "scopes.1", "devices:core"),
		resource.TestCheckResourceAttr(resourceName, "tags.0", "tag:test"),
		resource.TestCheckResourceAttrSet(resourceName, "id"),
		resource.TestCheckResourceAttrSet(resourceName, "key"),
		resource.TestCheckResourceAttrSet(resourceName, "created_at"),
		resource.TestCheckResourceAttrSet(resourceName, "user_id"),
	)

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV5ProviderFactories: testAccProviderFactories(t),
		CheckDestroy:             checkResourceDestroyed(resourceName, checkOAuthClientDeleted),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					// Set up ACLs to allow the required tags
					client := getAccTestClient()
					err := client.PolicyFile().Set(context.Background(), `
					{
					    "tagOwners": {
							"tag:test": ["autogroup:member"],
						},
					}`, "")
					if err != nil {
						panic(err)
					}
				},
				Config: testOAuthClientCreate,
				Check:  createCheck,
			},
			{
				Config: testOAuthClientUpdate,
				Check: resource.ComposeTestCheckFunc(
					checkResourceRemoteProperties(resourceName,
						checkProperties(&expectedOAuthClientUpdated),
					),
					resource.TestCheckResourceAttr(resourceName, "description", "Updated description"),
					resource.TestCheckResourceAttr(resourceName, "scopes.0", "auth_keys:read"),
					resource.TestCheckResourceAttrSet(resourceName, "id"),
					resource.TestCheckResourceAttrSet(resourceName, "key"),
					resource.TestCheckResourceAttrSet(resourceName, "created_at"),
					resource.TestCheckResourceAttrSet(resourceName, "updated_at"),
					resource.TestCheckResourceAttrSet(resourceName, "user_id"),
				),
			},
			{
				Config: testOauthClientOptionalUnset,
			},
			{
				Config: testOauthClientOptionalEmpty,
			},
			{
				ResourceName:            resourceName,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"key"}, // sensitive material not returned by the API
			},
		},
	})

	// Migration test to ensure the resource is unchanged when migrating
	// from the plugin SDK to the plugin framework.
	//
	// See https://developer.hashicorp.com/terraform/plugin/framework/migrating/testing#terraform-data-resource-example
	checkResourceIsUnchangedInPluginFramework(t, testOAuthClientCreate, createCheck)
}

// TestAccTailscale_OAuthClient_OptionalFields checks that we can round-trip the
// optional `tags` field without getting complaints that they are changing between
// null and StringVal("").
func TestAccTailscale_OAuthClient_OptionalFields(t *testing.T) {
	config := `
		resource "tailscale_oauth_client" "test_client" {
			description = "Test client"
			scopes      = ["all:read"]
		}
	`

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV5ProviderFactories: testAccProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
			},
			{
				Config:   config,
				PlanOnly: true,
			},
		},
	})

	checkResourceIsUnchangedInPluginFramework(t, config, resource.ComposeTestCheckFunc())
}

func TestProvider_OAuthClient_InvalidConfig(t *testing.T) {
	testCases := []expectedErrorTestCase{
		{
			Name: "no-scopes",
			Config: `resource "tailscale_oauth_client" "test_client" {
				description = "Test client"
				tags        = ["tag:test"]
			}`,
			ExpectError: regexp.MustCompile(`The argument "scopes" is required, but no definition was found`),
		},
		{
			Name: "invalid-description-characters",
			Config: `resource "tailscale_oauth_client" "test_client" {
				description = "Agent nodes (dev)"
				scopes      = ["auth_keys"]
				tags        = ["tag:test"]
			}`,
			ExpectError: regexp.MustCompile(`must contain only ASCII letters, digits,\s+whitespace,\s+'-' and\s+'_'`),
		},
	}

	runExpectedErrorTests(t, testCases)
}
