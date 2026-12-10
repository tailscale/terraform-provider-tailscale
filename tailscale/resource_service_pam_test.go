// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// pamTestSecretKeys is independent of the schema, to catch a credential it
// fails to mark Sensitive.
var pamTestSecretKeys = map[string]bool{
	"password":        true,
	"privateKey":      true,
	"key":             true,
	"secretAccessKey": true,
	"sessionToken":    true,
	"credentialsJson": true,
	"token":           true,
	"clientKeyData":   true,
}

func pamTestRedact(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			switch {
			case pamTestSecretKeys[k] && e != nil:
				out[k] = map[string]any{"redacted": true}
			case k == "headers":
				// A header's "key" is its name, not a credential.
				out[k] = e
			case k == "secretHeaders":
				headers := map[string]any{}
				for h := range e.(map[string]any) {
					headers[h] = map[string]any{"redacted": true}
				}
				out[k] = headers
			default:
				out[k] = pamTestRedact(e)
			}
		}
		return out
	case []any:
		out := []any{}
		for _, e := range v {
			out = append(out, pamTestRedact(e))
		}
		return out
	}
	return v
}

// pamTestUnredact keeps stored values sent back redacted, as the API does.
func pamTestUnredact(v, old any) any {
	if pamIsRedacted(v) {
		return old
	}
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	oldMap, _ := old.(map[string]any)
	out := map[string]any{}
	for k, e := range m {
		out[k] = pamTestUnredact(e, oldMap[k])
	}
	return out
}

// pamTestNormalize drops values a document may omit.
func pamTestNormalize(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range v {
			switch e {
			case nil, false, "", float64(0):
				continue
			}
			out[k] = pamTestNormalize(e)
		}
		return out
	case []any:
		out := []any{}
		for _, e := range v {
			out = append(out, pamTestNormalize(e))
		}
		return out
	}
	return v
}

func pamTestRoundTrip(t *testing.T, doc map[string]any) {
	t.Helper()
	for key, block := range doc {
		if key == "recordingEnabled" {
			continue
		}
		name := strings.ReplaceAll(key, "-", "_")
		b, ok := pamServiceTypes[name]
		if !ok {
			t.Fatalf("unknown service type %q", key)
		}
		attrTypes := b.Type().(types.ObjectType).AttrTypes

		obj, err := pamObjectFromJSON(b, block.(map[string]any), types.ObjectNull(attrTypes))
		if err != nil {
			t.Fatalf("from JSON: %v", err)
		}
		got, err := pamObjectToJSON(b, obj, pamWriteOnly{Config: obj})
		if err != nil {
			t.Fatalf("to JSON: %v", err)
		}
		gotJSON, _ := json.Marshal(pamTestNormalize(roundTripJSON(t, got)))
		wantJSON, _ := json.Marshal(pamTestNormalize(block))
		if string(gotJSON) != string(wantJSON) {
			t.Errorf("round trip of %s changed the document:\ngot  %s\nwant %s", key, gotJSON, wantJSON)
		}

		// Read back redacted, credentials come from the prior state.
		redacted := pamTestRedact(block).(map[string]any)
		reread, err := pamObjectFromJSON(b, redacted, obj)
		if err != nil {
			t.Fatalf("from redacted JSON: %v", err)
		}
		if !reread.Equal(obj) {
			t.Errorf("reading %s back redacted lost its credentials:\ngot  %s\nwant %s", key, reread, obj)
		}
	}
}

func roundTripJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var pamTestDocs = map[string]string{
	"postgresql": `{"postgresql": {"deployment": "gcpCloudSql", "gcpCloudSql": {"auth": "connector", "database": "app",
		"connectorAuth": {"username": "u", "password": "p", "instanceId": "proj:region:inst", "credentialsJson": "{}"}}}}`,
	"mysql": `{"mysql": {"deployment": "awsRds", "awsRds": {"hostname": "db", "port": 3306, "auth": "iam",
		"iamAuth": {"region": "us-east-1", "username": "u", "awsCredentials": {"accessKeyId": "AKIA", "secretAccessKey": "s", "sessionToken": "t"}}}}}`,
	"mongodb": `{"mongodb": {"deployment": "standard", "standard": {"hostname": "m", "port": 27017, "auth": "tls",
		"tlsAuth": {"username": "u", "password": "p", "caCertificate": "ca", "certificate": "c", "key": "k"}}}}`,
	"mssql": `{"mssql": {"deployment": "azureSql", "azureSql": {"hostname": "a", "port": 1433, "auth": "azureAdIntegrated"}}}`,
	"http": `{"http": {"deployment": "standard", "standard": {"hostname": "h", "port": 443, "scheme": "https", "hostHeader": "h",
		"headers": [{"key": "X-A", "value": "1"}, {"key": "X-A", "value": "2"}], "secretHeaders": {"Authorization": "Bearer x"}}}}`,
	"kubernetes": `{"kubernetes": {"deployment": "standard", "impersonationEnabled": true, "standard": {"server": "https://k", "token": "t", "clientKeyData": "a2V5"}}}`,
	"ssh": `{"ssh": {"deployment": "awsSsm", "awsSsm": {"target": "ecs", "ecs": {"region": "eu-west-1", "cluster": "c", "service": "s",
		"awsCredentials": {"accessKeyId": "AKIA", "secretAccessKey": "s"}}}}}`,
	"ssh_key": `{"ssh": {"deployment": "standard", "standard": {"hostname": "b", "port": 22, "auth": "privateKey",
		"privateKeyAuth": {"usernameProvider": "promptClient", "privateKey": "-----BEGIN..."}}}}`,
	"aws_s3": `{"aws-s3": {"awsCredentials": {"profile": "default"}, "bucketAllowlist": ["logs-*"]}}`,
	"rdp":    `{"rdp": {"hostname": "r", "port": 3389, "username": "", "password": ""}}`,
	"vnc":    `{"vnc": {"hostname": "v", "port": 5900, "password": "12345678"}}`,
	"tcp":    `{"tcp": {"hostname": "t", "port": 1}}`,
}

func TestPAMServiceConfigRoundTrip(t *testing.T) {
	for name, doc := range pamTestDocs {
		t.Run(name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(doc), &m); err != nil {
				t.Fatal(err)
			}
			pamTestRoundTrip(t, m)
		})
	}
}

// TestPAMServiceConfigGolden round-trips control's golden documents in
// PAM_SCHEMA_TESTDATA (corp control/pam/pamcfg/schema/testdata).
func TestPAMServiceConfigGolden(t *testing.T) {
	dir := os.Getenv("PAM_SCHEMA_TESTDATA")
	if dir == "" {
		t.Skip("PAM_SCHEMA_TESTDATA is not set")
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden files in %s: %v", dir, err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			pamTestRoundTrip(t, m)
		})
	}
}

// TestPAMServiceTypesInSync checks that every PAM service type has a field in
// the resource model.
func TestPAMServiceTypesInSync(t *testing.T) {
	fields := (&serviceResourceModel{}).pamTypes()
	if len(fields) != len(pamServiceTypes) {
		t.Errorf("model has %d PAM types, schema has %d", len(fields), len(pamServiceTypes))
	}
	for name := range pamServiceTypes {
		if fields[name] == nil {
			t.Errorf("no model field for PAM type %q", name)
		}
	}
}

func TestPAMChoiceValidate(t *testing.T) {
	blockType := types.ObjectType{AttrTypes: map[string]attr.Type{}}
	set, unset, unknown := types.ObjectValueMust(blockType.AttrTypes, nil), types.ObjectNull(blockType.AttrTypes), types.ObjectUnknown(blockType.AttrTypes)
	c := pamChoice{attr: "deployment", blocks: []string{"aws_rds", "standard"}}
	for name, tt := range map[string]struct {
		awsRds, standard types.Object
		wantErr          bool
	}{
		"one":               {unset, set, false},
		"none":              {unset, unset, true},
		"both":              {set, set, true},
		"both unknown":      {unknown, unknown, false},
		"known and unknown": {set, unknown, false},
	} {
		t.Run(name, func(t *testing.T) {
			obj := types.ObjectValueMust(
				map[string]attr.Type{"aws_rds": blockType, "standard": blockType},
				map[string]attr.Value{"aws_rds": tt.awsRds, "standard": tt.standard},
			)
			var resp validator.ObjectResponse
			c.ValidateObject(context.Background(), validator.ObjectRequest{ConfigValue: obj}, &resp)
			if got := resp.Diagnostics.HasError(); got != tt.wantErr {
				t.Errorf("error = %v, want %v: %v", got, tt.wantErr, resp.Diagnostics)
			}
		})
	}
}

func TestPAMJSONName(t *testing.T) {
	for tf, want := range map[string]string{
		"aws_s3":                   "aws-s3",
		"aws_ec2_instance_connect": "awsEc2InstanceConnect",
		"aws_document_db":          "awsDocumentDb",
		"connector_iam_auth":       "connectorIamAuth",
		"hostname":                 "hostname",
	} {
		if got := pamJSONName(tf); got != want {
			t.Errorf("pamJSONName(%q) = %q, want %q", tf, got, want)
		}
	}
}

// pamTestAPI fakes the Services API, redacting credentials on read.
type pamTestAPI struct {
	mu       sync.Mutex
	services map[string]map[string]any
	lastPut  map[string]any
}

func (api *pamTestAPI) handle(method, p string) TestResponse {
	api.mu.Lock()
	defer api.mu.Unlock()
	name := path.Base(p)
	switch method {
	case http.MethodPut:
		var svc map[string]any
		if err := json.Unmarshal(testServer.Body.Bytes(), &svc); err != nil {
			return TestResponse{Code: http.StatusBadRequest, Body: map[string]string{"message": err.Error()}}
		}
		svc["addrs"] = []string{"100.64.0.1", "fd7a:115c:a1e0::1"}
		if old, ok := api.services[name]; ok && svc["config"] != nil {
			svc["config"] = pamTestUnredact(svc["config"], old["config"])
		}
		api.services[name] = svc
		api.lastPut = svc
		return TestResponse{Code: http.StatusOK, Body: svc}
	case http.MethodGet:
		svc, ok := api.services[name]
		if !ok {
			return TestResponse{Code: http.StatusNotFound, Body: map[string]string{"message": "not found"}}
		}
		return TestResponse{Code: http.StatusOK, Body: pamTestRedact(svc)}
	case http.MethodDelete:
		delete(api.services, name)
		return TestResponse{Code: http.StatusOK}
	}
	return TestResponse{Code: http.StatusMethodNotAllowed}
}

func (api *pamTestAPI) checkLastPut(want map[string]any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		api.mu.Lock()
		defer api.mu.Unlock()
		got, _ := json.Marshal(pamTestNormalize(map[string]any{
			"serviceType": api.lastPut["serviceType"],
			"config":      api.lastPut["config"],
		}))
		b, _ := json.Marshal(want)
		var wantAny any
		_ = json.Unmarshal(b, &wantAny)
		wantJSON, _ := json.Marshal(pamTestNormalize(wantAny))
		if string(got) != string(wantJSON) {
			return fmt.Errorf("PUT body:\ngot  %s\nwant %s", got, wantJSON)
		}
		return nil
	}
}

func (api *pamTestAPI) checkStored(name string, check func(svc map[string]any) error) resource.TestCheckFunc {
	return func(*terraform.State) error {
		api.mu.Lock()
		defer api.mu.Unlock()
		return check(api.services[name])
	}
}

func TestProvider_TailscaleServicePAM(t *testing.T) {
	const resourceName = "tailscale_service.db"
	config := func(password string) string {
		return fmt.Sprintf(`
			resource "tailscale_service" "db" {
				name  = "svc:db"
				ports = ["tcp:5432"]
				tags  = ["tag:pam"]
				postgresql {
					recording_enabled = true
					standard {
						hostname = "db.internal"
						port     = 5432
						password_auth {
							username = "pam"
							password = %q
						}
					}
				}
			}`, password)
	}
	wantPut := func(password string) map[string]any {
		return map[string]any{
			"serviceType": "pam/postgresql",
			"config": map[string]any{
				"recordingEnabled": true,
				"postgresql": map[string]any{
					"deployment": "standard",
					"standard": map[string]any{
						"hostname": "db.internal",
						"port":     5432,
						"auth":     "password",
						"passwordAuth": map[string]any{
							"username": "pam",
							"password": password,
						},
					},
				},
			},
		}
	}

	api := &pamTestAPI{services: map[string]map[string]any{}}
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config("hunter2"),
				Check: resource.ComposeTestCheckFunc(
					api.checkLastPut(wantPut("hunter2")),
					resource.TestCheckResourceAttr(resourceName, "id", "svc:db"),
					resource.TestCheckResourceAttr(resourceName, "addrs.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "postgresql.standard.password_auth.password", "hunter2"),
				),
			},
			{
				Config: config("correct horse"),
				Check: resource.ComposeTestCheckFunc(
					api.checkLastPut(wantPut("correct horse")),
					resource.TestCheckResourceAttr(resourceName, "postgresql.standard.password_auth.password", "correct horse"),
				),
			},
			{
				ResourceName:            resourceName,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"postgresql.standard.password_auth.password"},
			},
			{
				Config: `
					resource "tailscale_service" "db" {
						name  = "svc:db"
						ports = ["tcp:5432"]
						tags  = ["tag:pam"]
					}`,
				Check: resource.ComposeTestCheckFunc(
					api.checkStored("svc:db", func(svc map[string]any) error {
						if svc["serviceType"] != nil || svc["config"] != nil {
							return fmt.Errorf("PAM config not cleared: %v %v", svc["serviceType"], svc["config"])
						}
						return nil
					}),
					resource.TestCheckNoResourceAttr(resourceName, "postgresql.deployment"),
				),
			},
		},
	})
}

// TestProvider_TailscaleServiceReconciles checks that what the configuration
// leaves out is cleared: PAM config, annotations and display name.
func TestProvider_TailscaleServiceReconciles(t *testing.T) {
	const config = `
		resource "tailscale_service" "db" {
			name  = "svc:db"
			ports = ["tcp:5432"]
		}`
	stored := `{"name": "svc:db", "displayName": "Prod DB", "annotations": {"owner": "dba"}, "ports": ["tcp:5432"],
		"serviceType": "pam/postgresql",
		"config": {"postgresql": {"deployment": "standard", "standard": {"hostname": "db", "port": 5432,
			"auth": "password", "passwordAuth": {"username": "pam", "password": "hunter2"}}}}}`
	api := &pamTestAPI{services: map[string]map[string]any{}}
	var svc map[string]any
	if err := json.Unmarshal([]byte(stored), &svc); err != nil {
		t.Fatal(err)
	}
	api.services["svc:db"] = svc

	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: api.checkStored("svc:db", func(svc map[string]any) error {
					for _, k := range []string{"serviceType", "config", "annotations"} {
						if svc[k] != nil {
							return fmt.Errorf("%s = %v, want none", k, svc[k])
						}
					}
					if dn, _ := svc["displayName"].(string); dn != "" {
						return fmt.Errorf("displayName = %q, want none", dn)
					}
					return nil
				}),
			},
		},
	})
}

func TestProvider_TailscaleServicePAMWriteOnly(t *testing.T) {
	const resourceName = "tailscale_service.db"
	config := func(comment, password string, version string) string {
		return fmt.Sprintf(`
			resource "tailscale_service" "db" {
				name    = "svc:db"
				comment = %q
				ports   = ["tcp:5432"]
				postgresql {
					standard {
						hostname = "db.internal"
						port     = 5432
						password_auth {
							username            = "pam"
							password_wo         = %q
							password_wo_version = %s
						}
					}
				}
			}`, comment, password, version)
	}
	api := &pamTestAPI{services: map[string]map[string]any{}}
	storedPassword := func(want string) resource.TestCheckFunc {
		return api.checkStored("svc:db", func(svc map[string]any) error {
			cfg, _ := svc["config"].(map[string]any)
			pg, _ := cfg["postgresql"].(map[string]any)
			std, _ := pg["standard"].(map[string]any)
			auth, _ := std["passwordAuth"].(map[string]any)
			if got := auth["password"]; got != want {
				return fmt.Errorf("stored password = %v, want %q", got, want)
			}
			return nil
		})
	}
	notInState := resource.ComposeTestCheckFunc(
		resource.TestCheckNoResourceAttr(resourceName, "postgresql.standard.password_auth.password"),
		resource.TestCheckNoResourceAttr(resourceName, "postgresql.standard.password_auth.password_wo"),
	)

	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config("one", "hunter2", "1"),
				Check:  resource.ComposeTestCheckFunc(storedPassword("hunter2"), notInState),
			},
			{
				Config: config("two", "correct horse", "1"),
				Check:  resource.ComposeTestCheckFunc(storedPassword("hunter2"), notInState),
			},
			{
				Config: config("two", "correct horse", `"secret-v2"`),
				Check:  resource.ComposeTestCheckFunc(storedPassword("correct horse"), notInState),
			},
		},
	})
}

func TestProvider_TailscaleServicePAMHttp(t *testing.T) {
	const resourceName = "tailscale_service.intranet"
	config := func(secretHeaders string) string {
		return `
		resource "tailscale_service" "intranet" {
			name  = "svc:intranet"
			ports = ["tcp:443"]
			http {
				standard {
					hostname    = "intranet.internal"
					port        = 443
					scheme      = "https"
					host_header = "intranet.example.com"
					headers {
						key   = "X-Forwarded-Proto"
						value = "https"
					}
					headers {
						key   = "X-Team"
						value = "platform"
					}
					` + secretHeaders + `
				}
			}
		}`
	}
	const apiKey = `
		secret_headers {
			key   = "X-Api-Key"
			value = "in-state"
		}`
	authorization := func(value string, version int) string {
		return fmt.Sprintf(`
		secret_headers {
			key              = "Authorization"
			value_wo         = %q
			value_wo_version = %d
		}`, value, version)
	}
	wantPut := func(authorization string) map[string]any {
		return map[string]any{
			"serviceType": "pam/http",
			"config": map[string]any{
				"http": map[string]any{
					"deployment": "standard",
					"standard": map[string]any{
						"hostname":   "intranet.internal",
						"port":       443,
						"scheme":     "https",
						"hostHeader": "intranet.example.com",
						"headers": []any{
							map[string]any{"key": "X-Forwarded-Proto", "value": "https"},
							map[string]any{"key": "X-Team", "value": "platform"},
						},
						"secretHeaders": map[string]any{
							"X-Api-Key":     "in-state",
							"Authorization": authorization,
						},
					},
				},
			},
		}
	}
	api := &pamTestAPI{services: map[string]map[string]any{}}
	storedAuthorization := func(want string) resource.TestCheckFunc {
		return api.checkStored("svc:intranet", func(svc map[string]any) error {
			cfg, _ := svc["config"].(map[string]any)
			h, _ := cfg["http"].(map[string]any)
			std, _ := h["standard"].(map[string]any)
			headers, _ := std["secretHeaders"].(map[string]any)
			if headers["Authorization"] != want || headers["X-Api-Key"] != "in-state" {
				return fmt.Errorf("stored secretHeaders = %v, want Authorization %q", headers, want)
			}
			return nil
		})
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config(apiKey + authorization("Bearer one", 1)),
				Check: resource.ComposeTestCheckFunc(
					api.checkLastPut(wantPut("Bearer one")),
					resource.TestCheckResourceAttr(resourceName, "http.standard.headers.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "http.standard.secret_headers.#", "2"),
					resource.TestCheckResourceAttr(resourceName, "http.standard.secret_headers.0.value", "in-state"),
					resource.TestCheckResourceAttr(resourceName, "http.standard.secret_headers.1.key", "Authorization"),
					resource.TestCheckNoResourceAttr(resourceName, "http.standard.secret_headers.1.value"),
					resource.TestCheckNoResourceAttr(resourceName, "http.standard.secret_headers.1.value_wo"),
				),
			},
			{
				// Reordered, with a new value but the same version: kept.
				Config: config(authorization("Bearer two", 1) + apiKey),
				Check:  storedAuthorization("Bearer one"),
			},
			{
				// A header's own version sends it.
				Config: config(authorization("Bearer two", 2) + apiKey),
				Check:  storedAuthorization("Bearer two"),
			},
			{
				// An import shows the names of the secret headers, not
				// their values.
				ResourceName: resourceName,
				ImportState:  true,
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					got := states[0].Attributes
					for k, want := range map[string]string{
						"http.standard.secret_headers.#":     "2",
						"http.standard.secret_headers.0.key": "Authorization",
						"http.standard.secret_headers.1.key": "X-Api-Key",
					} {
						if got[k] != want {
							return fmt.Errorf("imported %s = %q, want %q", k, got[k], want)
						}
					}
					for _, k := range []string{"http.standard.secret_headers.0.value", "http.standard.secret_headers.1.value"} {
						if v, ok := got[k]; ok && v != "" {
							return fmt.Errorf("imported %s = %q, want none", k, v)
						}
					}
					return nil
				},
			},
		},
	})
}

func TestProvider_TailscaleServicePAMWriteOnlyNewType(t *testing.T) {
	const generic = `
		resource "tailscale_service" "db" {
			name  = "svc:db"
			ports = ["tcp:5432"]
		}`
	const pam = `
		resource "tailscale_service" "db" {
			name  = "svc:db"
			ports = ["tcp:5432"]
			postgresql {
				standard {
					hostname = "db.internal"
					port     = 5432
					password_auth {
						username            = "pam"
						password_wo         = "hunter2"
						password_wo_version = 1
					}
				}
			}
		}`
	api := &pamTestAPI{services: map[string]map[string]any{}}
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{Config: generic},
			{
				// A new service type sends write-only credentials without
				// a version change.
				Config: pam,
				Check: api.checkStored("svc:db", func(svc map[string]any) error {
					cfg, _ := svc["config"].(map[string]any)
					pg, _ := cfg["postgresql"].(map[string]any)
					std, _ := pg["standard"].(map[string]any)
					auth, _ := std["passwordAuth"].(map[string]any)
					if auth["password"] != "hunter2" {
						return fmt.Errorf("stored password = %v, want hunter2", auth["password"])
					}
					return nil
				}),
			},
		},
	})
}

// TestProvider_TailscaleServicePAMAddWriteOnly checks that a write-only
// credential is sent when it replaces a normal one or is added to a block.
func TestProvider_TailscaleServicePAMAddWriteOnly(t *testing.T) {
	config := func(password string) string {
		return fmt.Sprintf(`
			resource "tailscale_service" "vnc" {
				name  = "svc:vnc"
				ports = ["tcp:5900"]
				vnc {
					hostname = "v"
					port     = 5900
					%s
				}
			}`, password)
	}
	for name, before := range map[string]string{"replaces": `password = "old"`, "added": ""} {
		t.Run(name, func(t *testing.T) {
			api := &pamTestAPI{services: map[string]map[string]any{}}
			resource.Test(t, resource.TestCase{
				IsUnitTest: true,
				PreCheck: func() {
					testServer.HandleRequest = api.handle
				},
				ProtoV5ProviderFactories: testProviderFactories(t),
				Steps: []resource.TestStep{
					{Config: config(before)},
					{
						Config: config("password_wo = \"new\"\npassword_wo_version = 1"),
						Check: api.checkStored("svc:vnc", func(svc map[string]any) error {
							cfg, _ := svc["config"].(map[string]any)
							vnc, _ := cfg["vnc"].(map[string]any)
							if vnc["password"] != "new" {
								return fmt.Errorf("stored password = %v, want new", vnc["password"])
							}
							return nil
						}),
					},
				},
			})
		})
	}
}

func TestProvider_TailscaleServicePAMWriteOnlyVersions(t *testing.T) {
	config := func(password, key, keyVersion string) string {
		return fmt.Sprintf(`
			resource "tailscale_service" "db" {
				name  = "svc:db"
				ports = ["tcp:5432"]
				postgresql {
					standard {
						hostname = "db.internal"
						port     = 5432
						tls_auth {
							username            = "pam"
							password_wo         = %q
							password_wo_version = "1"
							certificate         = "cert"
							key_wo              = %q
							key_wo_version      = %q
						}
					}
				}
			}`, password, key, keyVersion)
	}
	api := &pamTestAPI{services: map[string]map[string]any{}}
	stored := func(password, key string) resource.TestCheckFunc {
		return api.checkStored("svc:db", func(svc map[string]any) error {
			cfg, _ := svc["config"].(map[string]any)
			pg, _ := cfg["postgresql"].(map[string]any)
			std, _ := pg["standard"].(map[string]any)
			auth, _ := std["tlsAuth"].(map[string]any)
			if auth["password"] != password || auth["key"] != key {
				return fmt.Errorf("stored password, key = %v, %v, want %q, %q", auth["password"], auth["key"], password, key)
			}
			return nil
		})
	}
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{Config: config("pw1", "key1", "1"), Check: stored("pw1", "key1")},
			// Only the credential whose version changes is sent.
			{Config: config("pw2", "key2", "2"), Check: stored("pw1", "key2")},
		},
	})
}

// TestProvider_TailscaleServicePAMMarkerBlock checks that a block without
// settings, like no_auth, is sent as the choice it stands for and no more.
func TestProvider_TailscaleServicePAMMarkerBlock(t *testing.T) {
	const config = `
		resource "tailscale_service" "mongo" {
			name  = "svc:mongo"
			ports = ["tcp:27017"]
			mongodb {
				standard {
					hostname = "mongo.internal"
					port     = 27017
					no_auth {}
				}
			}
		}`
	api := &pamTestAPI{services: map[string]map[string]any{}}
	resource.Test(t, resource.TestCase{
		IsUnitTest: true,
		PreCheck: func() {
			testServer.HandleRequest = api.handle
		},
		ProtoV5ProviderFactories: testProviderFactories(t),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: api.checkLastPut(map[string]any{
					"serviceType": "pam/mongodb",
					"config": map[string]any{
						"mongodb": map[string]any{
							"deployment": "standard",
							"standard": map[string]any{
								"hostname": "mongo.internal",
								"port":     27017,
								"auth":     "none",
							},
						},
					},
				}),
			},
			{
				ResourceName:      "tailscale_service.mongo",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestProvider_TailscaleServicePAMInvalid(t *testing.T) {
	runExpectedErrorTests(t, []expectedErrorTestCase{
		{
			Name: "recording on a type without it",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:22"]
					tcp {
						hostname          = "a"
						port              = 22
						recording_enabled = true
					}
				}`,
			ExpectError: regexp.MustCompile(`An argument named "recording_enabled" is not expected here`),
		},
		{
			Name: "two service types",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:22"]
					tcp {
						hostname = "a"
						port     = 22
					}
					vnc {
						hostname = "a"
						port     = 5900
					}
				}`,
			ExpectError: regexp.MustCompile(`These attributes cannot be configured together`),
		},
		{
			Name: "missing required attribute in block",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:22"]
					tcp {
						hostname = "a"
					}
				}`,
			ExpectError: regexp.MustCompile(`(?s)Attribute "tcp.port" must be specified`),
		},
		{
			Name: "password and password_wo",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:5900"]
					vnc {
						hostname    = "a"
						port        = 5900
						password    = "a"
						password_wo = "b"
					}
				}`,
			ExpectError: regexp.MustCompile(`cannot be specified when`),
		},
		{
			Name: "no password",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:22"]
					ssh {
						standard {
							hostname = "a"
							port     = 22
							password_auth {
								username = "root"
							}
						}
					}
				}`,
			ExpectError: regexp.MustCompile(`One of "password" or "password_wo" must be set`),
		},
		{
			Name: "no deployment block",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:5432"]
					postgresql {}
				}`,
			ExpectError: regexp.MustCompile(`Exactly one deployment block must be set: aws_rds, gcp_cloud_sql, standard`),
		},
		{
			Name: "two deployment blocks",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:443"]
					kubernetes {
						standard {}
						aws_eks {
							cluster = "c"
							region  = "eu-west-1"
						}
					}
				}`,
			ExpectError: regexp.MustCompile(`Exactly one deployment block must be set: aws_eks, standard`),
		},
		{
			Name: "two auth blocks",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:27017"]
					mongodb {
						standard {
							hostname = "a"
							port     = 27017
							no_auth {}
							password_auth {
								username = "u"
								password = "p"
							}
						}
					}
				}`,
			ExpectError: regexp.MustCompile(`Exactly one auth block must be set: no_auth, password_auth, tls_auth`),
		},
		{
			Name: "write-only credential without version",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:5900"]
					vnc {
						hostname    = "a"
						port        = 5900
						password_wo = "a"
					}
				}`,
			ExpectError: regexp.MustCompile(`"vnc.password_wo_version" must be specified when`),
		},
		{
			Name: "version without write-only credential",
			Config: `
				resource "tailscale_service" "x" {
					name  = "svc:x"
					ports = ["tcp:5900"]
					vnc {
						hostname            = "a"
						port                = 5900
						password            = "a"
						password_wo_version = "1"
					}
				}`,
			ExpectError: regexp.MustCompile(`"vnc.password_wo" must be specified when`),
		},
	})
}
