// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestCIDRValidator(t *testing.T) {
	testCases := []stringValidatorTestCase{
		{
			name:   "valid-cidr",
			config: types.StringValue("1.2.3.4/28"),
		},
		{
			name:    "invalid-value",
			config:  types.StringValue("1234567890"),
			wantErr: true,
		},
		{
			name:    "no-slash",
			config:  types.StringValue("1.2.3.4"),
			wantErr: true,
		},
		{
			name:    "empty",
			config:  types.StringValue(""),
			wantErr: true,
		},
	}

	runStringValidatorTests(t, cidrValidator{}, testCases)
}

func TestRetryDeadlineValidator(t *testing.T) {
	testCases := []stringValidatorTestCase{
		{
			name:   "valid-duration",
			config: types.StringValue("5s"),
		},
		{
			name:    "invalid-duration",
			config:  types.StringValue("abc"),
			wantErr: true,
		},
		{
			name:    "duration-1s",
			config:  types.StringValue("1s"),
			wantErr: true,
		},
		{
			name:    "duration-lt-1s",
			config:  types.StringValue("1ms"),
			wantErr: true,
		},
	}

	runStringValidatorTests(t, retryDeadlineValidator{}, testCases)
}

func TestAclHuJSONValidator(t *testing.T) {
	testCases := []stringValidatorTestCase{
		{
			name:   "valid-json",
			config: types.StringValue(`{ "grants": [ {"src": ["*"], "dst": ["*"], "ip": ["*"] } ] }`),
		},
		{
			name: "valid-hujson-with-comments",
			config: types.StringValue(`{
				// Allow all connections. 
				"grants": [ {"src": ["*"], "dst": ["*"], "ip": ["*"] } ],
			}`),
		},
		{
			name:    "invalid-json",
			config:  types.StringValue("{ //"),
			wantErr: true,
		},
		{
			name:   "null",
			config: types.StringNull(),
		},
		{
			name:   "unknown",
			config: types.StringUnknown(),
		},
	}

	runStringValidatorTests(t, aclHuJSONValidator{}, testCases)
}

func TestAtLeastOneBlockRequiredListValidator(t *testing.T) {
	const blockName = "blockName"
	block := types.ObjectValueMust(map[string]attr.Type{}, map[string]attr.Value{})

	testCases := []struct {
		name    string
		config  types.List
		wantErr bool
	}{
		{
			name:    "one-block",
			config:  types.ListValueMust(types.ObjectType{}, []attr.Value{block}),
			wantErr: false,
		},
		{
			name:    "multiple-blocks",
			config:  types.ListValueMust(types.ObjectType{}, []attr.Value{block, block}),
			wantErr: false,
		},
		{
			name:    "no-blocks",
			config:  types.ListValueMust(types.ObjectType{}, []attr.Value{}),
			wantErr: true,
		},
		{
			name:    "null",
			config:  types.ListNull(types.ObjectType{}),
			wantErr: true,
		},
		{
			name:    "unknown",
			config:  types.ListUnknown(types.ObjectType{}),
			wantErr: true,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			req := validator.ListRequest{
				ConfigValue: tt.config,
				Path:        path.Empty().AtName("parent").AtName(blockName),
			}

			resp := validator.ListResponse{
				Diagnostics: diag.Diagnostics{},
			}

			atLeastOneBlockRequiredListValidator{}.ValidateList(t.Context(), req, &resp)

			errors := resp.Diagnostics.Errors()
			errorCount := len(errors)
			if tt.wantErr {
				if errorCount != 1 {
					t.Errorf("got %d errors, want 1 error", errorCount)
				} else {
					gotErr := errors[0]
					if !strings.Contains(gotErr.Detail(), blockName) {
						t.Errorf("got error %q, want error to contain %q", gotErr.Detail(), blockName)
					}
					if !strings.Contains(gotErr.Summary(), blockName) {
						t.Errorf("got error %q, want error to contain %q", gotErr.Summary(), blockName)
					}
				}
			} else if errorCount != 0 {
				t.Errorf("got %d errors, want 0 errors: %v", errorCount, errors)
			}
		})
	}
}

func TestExactlyOneBlockRequiredSetValidator(t *testing.T) {
	const blockName = "blockName"
	block := types.ObjectValueMust(map[string]attr.Type{}, map[string]attr.Value{})

	testCases := []struct {
		name    string
		config  types.Set
		wantErr bool
	}{
		{
			name:    "one-block",
			config:  types.SetValueMust(types.ObjectType{}, []attr.Value{block}),
			wantErr: false,
		},
		{
			name:    "multiple-blocks",
			config:  types.SetValueMust(types.ObjectType{}, []attr.Value{block, block}),
			wantErr: true,
		},
		{
			name:    "no-blocks",
			config:  types.SetValueMust(types.ObjectType{}, []attr.Value{}),
			wantErr: true,
		},
		{
			name:    "null",
			config:  types.SetNull(types.ObjectType{}),
			wantErr: true,
		},
		{
			name:    "unknown",
			config:  types.SetUnknown(types.ObjectType{}),
			wantErr: true,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			req := validator.SetRequest{
				ConfigValue: tt.config,
				Path:        path.Empty().AtName("parent").AtName(blockName),
			}

			resp := validator.SetResponse{
				Diagnostics: diag.Diagnostics{},
			}

			exactlyOneBlockRequiredSetValidator{}.ValidateSet(t.Context(), req, &resp)

			errors := resp.Diagnostics.Errors()
			errorCount := len(errors)
			if tt.wantErr {
				if errorCount != 1 {
					t.Errorf("got %d errors, want 1 error", errorCount)
				} else {
					gotErr := errors[0]
					if !strings.Contains(gotErr.Detail(), blockName) {
						t.Errorf("got error %q, want error to contain %q", gotErr.Detail(), blockName)
					}
					if !strings.Contains(gotErr.Summary(), blockName) {
						t.Errorf("got error %q, want error to contain %q", gotErr.Summary(), blockName)
					}
				}
			} else if errorCount != 0 {
				t.Errorf("got %d errors, want 0 errors: %v", errorCount, errors)
			}
		})
	}
}

type stringValidatorTestCase struct {
	name    string
	config  types.String
	wantErr bool
}

// runStringValidatorTests goes through the test cases, applies the
// validator, and checks if the string is passed/errored as expected.
func runStringValidatorTests(t *testing.T, stringValidator validator.String, testCases []stringValidatorTestCase) {
	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			req := validator.StringRequest{
				ConfigValue: tt.config,
			}

			resp := validator.StringResponse{
				Diagnostics: diag.Diagnostics{},
			}

			t.Run(tt.name, func(t *testing.T) {
				stringValidator.ValidateString(t.Context(), req, &resp)

				hasError := resp.Diagnostics.HasError()
				if hasError && !tt.wantErr {
					t.Errorf("got unexpected error from validator: %v", resp.Diagnostics.Errors())
				} else if !hasError && tt.wantErr {
					t.Errorf("validator passed, expected failure")
				}
			})
		})
	}
}

func TestDescriptionValidators(t *testing.T) {
	testCases := []stringValidatorTestCase{
		{name: "empty", config: types.StringValue("")},
		{name: "null", config: types.StringNull()},
		{name: "unknown", config: types.StringUnknown()},
		{name: "letters-digits-space-hyphen-underscore", config: types.StringValue("Agent nodes dev-01_a")},
		{name: "whitespace", config: types.StringValue("tab\there\nnewline")},
		{name: "50-chars", config: types.StringValue(strings.Repeat("a", 50))},
		{name: "51-chars", config: types.StringValue(strings.Repeat("a", 51)), wantErr: true},
		{name: "parentheses", config: types.StringValue("Agent nodes (dev)"), wantErr: true},
		{name: "period", config: types.StringValue("v1.2"), wantErr: true},
		{name: "colon", config: types.StringValue("env:dev"), wantErr: true},
		{name: "slash", config: types.StringValue("a/b"), wantErr: true},
		{name: "non-ascii-letter", config: types.StringValue("café"), wantErr: true},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			resp := validator.StringResponse{}
			for _, v := range descriptionValidators() {
				v.ValidateString(t.Context(), validator.StringRequest{ConfigValue: tt.config}, &resp)
			}
			hasError := resp.Diagnostics.HasError()
			if hasError && !tt.wantErr {
				t.Errorf("got unexpected error from validators: %v", resp.Diagnostics.Errors())
			} else if !hasError && tt.wantErr {
				t.Errorf("validators passed, expected failure")
			}
		})
	}
}
