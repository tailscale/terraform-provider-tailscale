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

const testTailnetKey = `
	resource "tailscale_tailnet_key" "example_key" {
		reusable = true
		ephemeral = true
		preauthorized = true
		tags = ["tag:server"]
		expiry = 3600
		description = "Example key"
	}
`

func TestProvider_TailscaleTailnetKey(t *testing.T) {
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.ResponseCode = http.StatusOK
			testServer.ResponseBody = tailscale.Key{
				ID:            "test",
				KeyType:       "auth",
				Key:           "thisisatestkey",
				ExpirySeconds: new(time.Duration(3600)),
			}
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			testResourceCreated("tailscale_tailnet_key.example_key", testTailnetKey),
			testResourceDestroyed("tailscale_tailnet_key.example_key", testTailnetKey),
		},
	})
}

func testTailnetKeyStructWithID(id string, reusable bool) tailscale.Key {
	var keyCapabilities tailscale.KeyCapabilities
	keyCapabilities.Devices.Create.Ephemeral = true
	keyCapabilities.Devices.Create.Preauthorized = true
	keyCapabilities.Devices.Create.Tags = []string{"tag:server"}
	keyCapabilities.Devices.Create.Reusable = reusable
	return tailscale.Key{
		ID:            id,
		KeyType:       "auth",
		Key:           "thisisatestkey",
		Description:   "Example key",
		ExpirySeconds: new(time.Duration(3600)),
		Capabilities:  keyCapabilities,
	}
}

func setKeyStep(reusable bool, recreateIfInvalid string) resource.TestStep {
	return resource.TestStep{
		PreConfig: func() {
			testServer.SetResponses([]TestResponse{
				{Code: http.StatusOK, Body: testTailnetKeyStructWithID("old-key-id", reusable)},
			})
		},
		ResourceName: "tailscale_tailnet_key.example_key",
		Config: fmt.Sprintf(`
			resource "tailscale_tailnet_key" "example_key" {
				reusable = %v
				recreate_if_invalid = "%s"
				ephemeral = true
				preauthorized = true
				tags = ["tag:server"]
				expiry = 3600
				description = "Example key"
			}
		`, reusable, recreateIfInvalid),
		Check: func(s *terraform.State) error {
			rs, ok := s.RootModule().Resources["tailscale_tailnet_key.example_key"]

			if !ok {
				return errors.New("key not found")
			}

			if rs.Primary.ID == "" {
				return errors.New("no ID set")
			}

			// Make sure the next API call to the test server returns the key
			// matching the one we have just set.
			testServer.ResponseBody = testTailnetKeyStructWithID("old-key-id", reusable)

			return nil
		},
	}
}

type checkInvalidKeyRecreatedParams struct {
	description       string
	reusable          bool
	recreateIfInvalid string
	keyNotFound       bool
	wantRecreated     bool
}

func checkInvalidKeyRecreated(params checkInvalidKeyRecreatedParams) resource.TestStep {
	description := params.description
	reusable := params.reusable
	recreateIfInvalid := params.recreateIfInvalid
	keyNotFound := params.keyNotFound
	wantRecreated := params.wantRecreated

	return resource.TestStep{
		PreConfig: func() {
			if keyNotFound {
				newKey := testTailnetKeyStructWithID("new-key-id", reusable)
				testServer.SetResponses([]TestResponse{
					{Code: http.StatusNotFound},
					{Code: http.StatusOK, Body: newKey},
				})
				return
			}

			oldKey := testTailnetKeyStructWithID("old-key-id", reusable)
			oldKey.Invalid = true
			newKey := testTailnetKeyStructWithID("new-key-id", reusable)
			testServer.SetResponses([]TestResponse{
				{Code: http.StatusOK, Body: oldKey},
				{Code: http.StatusOK, Body: newKey},
			})
		},
		ResourceName: "tailscale_tailnet_key.example_key",
		Config: fmt.Sprintf(`
			resource "tailscale_tailnet_key" "example_key" {
				reusable = %v
				recreate_if_invalid = "%s"
				ephemeral = true
				preauthorized = true
				tags = ["tag:server"]
				expiry = 3600
				description = "Example key"
			}
		`, reusable, recreateIfInvalid),
		Check: func(s *terraform.State) error {
			key, ok := s.RootModule().Resources["tailscale_tailnet_key.example_key"]
			if !ok {
				return errors.New("key not found")
			}

			fmt.Printf("%s: %+v\n", description, key.Primary.Attributes)

			gotRecreated := key.Primary.ID != "old-key-id"

			if gotRecreated != wantRecreated {
				return fmt.Errorf("%s: gotRecreated=%v, wantRecreated=%v", description, gotRecreated, wantRecreated)
			}

			return nil
		},
	}
}

func TestProvider_TailscaleTailnetKeyInvalid(t *testing.T) {
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			// Create a reusable key.
			setKeyStep(true, ""),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "Confirm that the reusable key will be recreated when invalid",
				reusable:          true,
				recreateIfInvalid: "",
				wantRecreated:     true,
			}),

			// Now make it a single-use key.
			setKeyStep(false, ""),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "Confirm that the single-use key is not recreated",
				reusable:          false,
				recreateIfInvalid: "",
				wantRecreated:     false,
			}),
			// Validate that key is not recreated if it is not found.
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "Confirm that single-use key is not recreated when not found",
				reusable:          false,
				recreateIfInvalid: "",
				keyNotFound:       true,
				wantRecreated:     false,
			}),

			// A single-use key with recreate=always, should be recreated.
			setKeyStep(false, "always"),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "A single-use key with recreate=always, should be recreated",
				reusable:          false,
				recreateIfInvalid: "always",
				wantRecreated:     true,
			}),
			// A single-use key with recreate=always, should be recreated when the key is not found.
			setKeyStep(false, "always"),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "A single-use key with recreate=always, should be recreated",
				reusable:          false,
				recreateIfInvalid: "always",
				keyNotFound:       true,
				wantRecreated:     true,
			}),

			// A single-use key with recreate=never, should not be recreated.
			setKeyStep(false, "never"),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "A single-use key with recreate=never, should not be recreated",
				reusable:          false,
				recreateIfInvalid: "never",
				wantRecreated:     false,
			}),

			// A reusable key with recreate=always, should be recreated.
			setKeyStep(true, "always"),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "A reusable key with recreate=always, should be recreated",
				reusable:          true,
				recreateIfInvalid: "always",
				wantRecreated:     true,
			}),

			// A reusable key with recreate=always, should be recreated.
			setKeyStep(true, "always"),
			checkInvalidKeyRecreated(checkInvalidKeyRecreatedParams{
				description:       "A reusable key with recreate=always, should be recreated",
				reusable:          true,
				recreateIfInvalid: "always",
				wantRecreated:     true,
			}),
		},
	})
}

// TestProvider_TailscaleTailnetKeyUpdateWhenNotFound is a regression test for
// a panic in Update: unlike Read, Update did not return after handling the
// IsNotFound case, so it went on to dereference the nil *tailscale.Key it
// got back from a 404. It only reproduces when an actual attribute changes
// (forcing Terraform to call Update rather than just refresh via Read)
// while the key is no longer found - e.g. adding recreate_if_invalid to an
// existing resource whose key has since expired and been purged.
func TestProvider_TailscaleTailnetKeyUpdateWhenNotFound(t *testing.T) {
	resource.Test(t, resource.TestCase{
		IsUnitTest:               true,
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			// Create a reusable key with recreate_if_invalid unset.
			setKeyStep(true, ""),
			// Change recreate_if_invalid (a real attribute diff, so
			// Terraform calls Update) while the key is not found.
			{
				PreConfig: func() {
					testServer.SetResponses([]TestResponse{
						{Code: http.StatusNotFound},
					})
				},
				ResourceName: "tailscale_tailnet_key.example_key",
				Config: `
					resource "tailscale_tailnet_key" "example_key" {
						reusable = true
						recreate_if_invalid = "never"
						ephemeral = true
						preauthorized = true
						tags = ["tag:server"]
						expiry = 3600
						description = "Example key"
					}
				`,
				Check: func(s *terraform.State) error {
					rs, ok := s.RootModule().Resources["tailscale_tailnet_key.example_key"]
					if !ok {
						return errors.New("key not found")
					}

					if rs.Primary.ID != "old-key-id" {
						return fmt.Errorf("expected key to be updated in place, not recreated; got ID %q", rs.Primary.ID)
					}

					if rs.Primary.Attributes["invalid"] != "true" {
						return fmt.Errorf("expected invalid=true, got %q", rs.Primary.Attributes["invalid"])
					}

					if rs.Primary.Attributes["recreate_if_invalid"] != "never" {
						return fmt.Errorf("expected recreate_if_invalid=never to be persisted, got %q", rs.Primary.Attributes["recreate_if_invalid"])
					}

					return nil
				},
			},
		},
	})
}

func TestAccTailscaleTailnetKey(t *testing.T) {
	const resourceName = "tailscale_tailnet_key.test_key"

	const testTailnetKeyCreate = `
		resource "tailscale_tailnet_key" "test_key" {
			reusable = true
			ephemeral = true
			preauthorized = true
			tags = ["tag:a"]
			description = "Test key"
		}`

	const testTailnetKeyUpdate = `
		resource "tailscale_tailnet_key" "test_key" {
			reusable = false
			ephemeral = false
			preauthorized = false
			tags = ["tag:b"]
			expiry = 7200
			description = "Test key changed"
		}`

	const testTailnetKeyUpdateRecreateIfInvalid = `
		resource "tailscale_tailnet_key" "test_key" {
			reusable = false
			ephemeral = false
			preauthorized = false
			tags = ["tag:b"]
			expiry = 7200
			description = "Test key changed"
            recreate_if_invalid = "always"
		}`

	const testTailnetKeyUnsetOptionals = `
		resource "tailscale_tailnet_key" "test_key" {
		}`

	const testTailnetKeySetToDefaults = `
		resource "tailscale_tailnet_key" "test_key" {
			reusable = false
			ephemeral = false
			preauthorized = false
			tags = []
			expiry = 7776000 # but maybe 0
			description = ""
			recreate_if_invalid = ""
		}`

	checkProperties := func(expected *tailscale.Key, expectedExpirySeconds float64) func(client *tailscale.Client, rs *terraform.ResourceState) error {
		return func(client *tailscale.Client, rs *terraform.ResourceState) error {
			actual, err := client.Keys().Get(context.Background(), rs.Primary.ID)
			if err != nil {
				return err
			}

			if actual.Created.IsZero() {
				return errors.New("created should be set")
			}
			if actual.Expires.Sub(actual.Created).Seconds() != expectedExpirySeconds {
				return fmt.Errorf("wrong expires, want %s, got %s", actual.Created.Add(time.Duration(expectedExpirySeconds)*time.Second), actual.Expires)
			}

			// don't compare times
			actual.Created = time.Time{}
			actual.Expires = time.Time{}

			// don't compare IDs
			actual.ID = ""

			// don't compare user IDs
			actual.UserID = ""

			if err := assertEqual(expected, actual, "wrong key"); err != nil {
				return err
			}

			return nil
		}
	}

	var expectedKey tailscale.Key
	expectedKey.KeyType = "auth"
	expectedKey.Description = "Test key"
	expectedKey.ExpirySeconds = new(time.Duration(7776000))
	expectedKey.Capabilities.Devices.Create.Reusable = true
	expectedKey.Capabilities.Devices.Create.Ephemeral = true
	expectedKey.Capabilities.Devices.Create.Preauthorized = true
	expectedKey.Capabilities.Devices.Create.Tags = []string{"tag:a"}

	var expectedKeyUpdated tailscale.Key
	expectedKeyUpdated.KeyType = "auth"
	expectedKeyUpdated.Description = "Test key changed"
	expectedKeyUpdated.ExpirySeconds = new(time.Duration(7200))
	expectedKeyUpdated.Capabilities.Devices.Create.Reusable = false
	expectedKeyUpdated.Capabilities.Devices.Create.Ephemeral = false
	expectedKeyUpdated.Capabilities.Devices.Create.Preauthorized = false
	expectedKeyUpdated.Capabilities.Devices.Create.Tags = []string{"tag:b"}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV5ProviderFactories: testAccProviderFactories(t),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					// Set up ACLs to allow the required tags
					client := getAccTestClient()
					err := client.PolicyFile().Set(context.Background(), `
					{
					    "tagOwners": {
							"tag:a": ["autogroup:member"],
							"tag:b": ["autogroup:member"],
						},
					}`, "")
					if err != nil {
						panic(err)
					}
				},
				Config: testTailnetKeyCreate,
				Check: resource.ComposeTestCheckFunc(
					checkResourceRemoteProperties(resourceName,
						checkProperties(&expectedKey, 7776000),
					),
					resource.TestCheckResourceAttr(resourceName, "reusable", "true"),
					resource.TestCheckResourceAttr(resourceName, "ephemeral", "true"),
					resource.TestCheckResourceAttr(resourceName, "preauthorized", "true"),
					resource.TestCheckTypeSetElemAttr(resourceName, "tags.*", "tag:a"),
					resource.TestCheckResourceAttr(resourceName, "expiry", "7776000"),
					resource.TestCheckResourceAttr(resourceName, "description", "Test key"),
					resource.TestCheckResourceAttrSet(resourceName, "key"),
				),
			},
			// Do a re-apply of the existing configuration to ensure that "key" remains set
			{
				Config: testTailnetKeyCreate,
				Check: resource.ComposeTestCheckFunc(
					checkResourceRemoteProperties(resourceName,
						checkProperties(&expectedKey, 7776000),
					),
					resource.TestCheckResourceAttr(resourceName, "reusable", "true"),
					resource.TestCheckResourceAttr(resourceName, "ephemeral", "true"),
					resource.TestCheckResourceAttr(resourceName, "preauthorized", "true"),
					resource.TestCheckTypeSetElemAttr(resourceName, "tags.*", "tag:a"),
					resource.TestCheckResourceAttr(resourceName, "expiry", "7776000"),
					resource.TestCheckResourceAttr(resourceName, "description", "Test key"),
					resource.TestCheckResourceAttrSet(resourceName, "key"),
				),
			},
			{
				Config:             testTailnetKeyCreate,
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				Config: testTailnetKeyUpdate,
				Check: resource.ComposeTestCheckFunc(
					checkResourceRemoteProperties(resourceName,
						checkProperties(&expectedKeyUpdated, 7200),
					),
					resource.TestCheckResourceAttr(resourceName, "reusable", "false"),
					resource.TestCheckResourceAttr(resourceName, "ephemeral", "false"),
					resource.TestCheckResourceAttr(resourceName, "preauthorized", "false"),
					resource.TestCheckTypeSetElemAttr(resourceName, "tags.*", "tag:b"),
					resource.TestCheckResourceAttr(resourceName, "expiry", "7200"),
					resource.TestCheckResourceAttr(resourceName, "description", "Test key changed"),
					resource.TestCheckResourceAttrSet(resourceName, "key")),
			},
			// Ensure that updating "recreate_if_invalid" does not change other properties since it is not a
			// "force new" operation.
			{
				Config: testTailnetKeyUpdateRecreateIfInvalid,
				Check: resource.ComposeTestCheckFunc(
					checkResourceRemoteProperties(resourceName,
						checkProperties(&expectedKeyUpdated, 7200),
					),
					resource.TestCheckResourceAttr(resourceName, "reusable", "false"),
					resource.TestCheckResourceAttr(resourceName, "ephemeral", "false"),
					resource.TestCheckResourceAttr(resourceName, "preauthorized", "false"),
					resource.TestCheckTypeSetElemAttr(resourceName, "tags.*", "tag:b"),
					resource.TestCheckResourceAttr(resourceName, "expiry", "7200"),
					resource.TestCheckResourceAttr(resourceName, "description", "Test key changed"),
					resource.TestCheckResourceAttrSet(resourceName, "key"),
				),
			},
			{
				Config: testTailnetKeyUnsetOptionals,
			},
			{
				Config: testTailnetKeySetToDefaults,
			},
			{
				ResourceName:      resourceName,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"key",                 // sensitive material not returned by the API
					"recreate_if_invalid", // not returned by the API
				},
			},
		},
	})

	checkResourceIsUnchangedInPluginFramework(t,
		testTailnetKeyCreate,
		resource.ComposeTestCheckFunc(
			checkResourceRemoteProperties(resourceName,
				checkProperties(&expectedKey, 7776000),
			),
			resource.TestCheckResourceAttr(resourceName, "reusable", "true"),
			resource.TestCheckResourceAttr(resourceName, "ephemeral", "true"),
			resource.TestCheckResourceAttr(resourceName, "preauthorized", "true"),
			resource.TestCheckTypeSetElemAttr(resourceName, "tags.*", "tag:a"),
			resource.TestCheckResourceAttr(resourceName, "expiry", "7776000"),
			resource.TestCheckResourceAttr(resourceName, "description", "Test key"),
		))

	checkResourceIsUnchangedInPluginFramework(t, testTailnetKeySetToDefaults, resource.ComposeTestCheckFunc())
	checkResourceIsUnchangedInPluginFramework(t, testTailnetKeyUnsetOptionals, resource.ComposeTestCheckFunc())
}

func TestProvider_TailnetKey_InvalidConfig(t *testing.T) {
	testCases := []expectedErrorTestCase{
		{
			Name: "invalid-description-characters",
			Config: `resource "tailscale_tailnet_key" "test_key" {
				description = "Agent nodes (dev)"
			}`,
			ExpectError: regexp.MustCompile(`must contain only ASCII letters, digits,\s+whitespace,\s+'-' and\s+'_'`),
		},
	}

	runExpectedErrorTests(t, testCases)
}
