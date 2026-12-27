// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"tailscale.com/client/tailscale/v2"
)

var (
	_ resource.Resource                = &tailnetKeyResource{}
	_ resource.ResourceWithConfigure   = &tailnetKeyResource{}
	_ resource.ResourceWithModifyPlan  = &tailnetKeyResource{}
	_ resource.ResourceWithImportState = &tailnetKeyResource{}
)

const tailnetKeyAgeSeconds = "key_age_seconds"

type tailnetKeyResourceModel struct {
	ID                types.String `tfsdk:"id"`
	Reusable          types.Bool   `tfsdk:"reusable"`
	Ephemeral         types.Bool   `tfsdk:"ephemeral"`
	Tags              types.Set    `tfsdk:"tags"`
	Preauthorized     types.Bool   `tfsdk:"preauthorized"`
	Key               types.String `tfsdk:"key"`
	Expiry            types.Int64  `tfsdk:"expiry"`
	RotationPeriod    types.Int64  `tfsdk:"rotation_period"`
	CreatedAt         types.String `tfsdk:"created_at"`
	ExpiresAt         types.String `tfsdk:"expires_at"`
	Description       types.String `tfsdk:"description"`
	Invalid           types.Bool   `tfsdk:"invalid"`
	RecreateIfInvalid types.String `tfsdk:"recreate_if_invalid"`
	UserID            types.String `tfsdk:"user_id"`
}

func NewTailnetKeyResource() resource.Resource {
	return &tailnetKeyResource{}
}

type tailnetKeyResource struct {
	ResourceBase
	ResourceImportedByID
}

func (t *tailnetKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tailnet_key"
}

func (t *tailnetKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The tailnet_key resource allows you to create pre-authentication keys that can register new nodes without needing to sign in via a web browser. See https://tailscale.com/kb/1085/auth-keys for more information",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"reusable": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Indicates if the key is reusable or single-use. Defaults to `false`.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
				Default:       booldefault.StaticBool(false),
			},
			"ephemeral": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Indicates if the key is ephemeral. Defaults to `false`.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
				Default:       booldefault.StaticBool(false),
			},
			"tags": schema.SetAttribute{
				ElementType:   types.StringType,
				Optional:      true,
				Computed:      true,
				Description:   "List of tags to apply to the machines authenticated by the key.",
				PlanModifiers: []planmodifier.Set{setplanmodifier.RequiresReplace()},
				Default:       setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
			},
			"preauthorized": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Determines whether or not the machines authenticated by the key will be authorized for the tailnet by default. Defaults to `false`.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
				Default:       booldefault.StaticBool(false),
			},
			"key": schema.StringAttribute{
				Description:   "The authentication key",
				Computed:      true,
				Sensitive:     true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"expiry": schema.Int64Attribute{
				Optional:      true,
				Computed:      true,
				Description:   "The expiry of the key in seconds. Defaults to `7776000` (90 days).",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace(), int64planmodifier.UseStateForUnknown()},
			},
			"rotation_period": schema.Int64Attribute{
				Optional:    true,
				Description: "Age in seconds at which Terraform plans to replace a valid key. Must be positive and less than `expiry`. For existing valid keys, the period must be known at plan time. Omit to disable early rotation.",
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"created_at": schema.StringAttribute{
				Description:   "The creation timestamp of the key in RFC3339 format",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"expires_at": schema.StringAttribute{
				Description:   "The expiry timestamp of the key in RFC3339 format",
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"description": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "A description of the key consisting of alphanumeric characters. Defaults to `\"\"`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.LengthAtMost(50),
				},
				Default: stringdefault.StaticString(""),
			},
			"invalid": schema.BoolAttribute{
				Description:   "Indicates whether the key is invalid (e.g. expired, revoked or has been deleted).",
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"recreate_if_invalid": schema.StringAttribute{
				Optional:    true,
				Description: "Determines whether the key should be created again if it becomes invalid. By default, reusable keys will be recreated, but single-use keys will not. Possible values: 'always', 'never'.",
				Validators: []validator.String{
					stringvalidator.OneOf(
						"",
						"always",
						"never",
					),
				},
			},
			"user_id": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "ID of the user who created this key, empty for keys created by OAuth clients.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (t *tailnetKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan tailnetKeyResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var createKeyRequest tailscale.CreateKeyRequest
	createKeyRequest.Capabilities.Devices.Create.Reusable = plan.Reusable.ValueBool()
	createKeyRequest.Capabilities.Devices.Create.Ephemeral = plan.Ephemeral.ValueBool()

	var tags []string
	diags = plan.Tags.ElementsAs(ctx, &tags, false)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	createKeyRequest.Capabilities.Devices.Create.Tags = tags
	createKeyRequest.Capabilities.Devices.Create.Preauthorized = plan.Preauthorized.ValueBool()
	createKeyRequest.ExpirySeconds = plan.Expiry.ValueInt64()
	createKeyRequest.Description = plan.Description.ValueString()

	key, err := t.Client.Keys().CreateAuthKey(ctx, createKeyRequest)
	if err != nil {
		resp.Diagnostics.AddError("Failed to create key", fmt.Sprintf("Error creating tailnet key: %s", err.Error()))
		return
	}

	plan.ID = types.StringValue(key.ID)
	plan.Key = types.StringValue(key.Key)
	plan.CreatedAt = types.StringValue(key.Created.Format(time.RFC3339))
	plan.ExpiresAt = types.StringValue(key.Expires.Format(time.RFC3339))
	plan.Expiry = types.Int64PointerValue((*int64)(key.ExpirySeconds))
	plan.Invalid = types.BoolValue(key.Invalid)
	plan.UserID = types.StringValue(key.UserID)

	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (t *tailnetKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state tailnetKeyResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := t.Client.Keys().Delete(ctx, state.ID.ValueString())
	// Single-use keys may no longer be here, so we can ignore deletions that fail due to not-found errors.
	if err != nil && !tailscale.IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete key", fmt.Sprintf("Error deleting tailnet key with id %q: %s", state.ID, err.Error()))
	}
}

// shouldRecreateIfInvalid determines if a resource should be recreated when
// it's invalid, based on the values of `reusable` and `recreate_if_invalid` fields.
// By default, we automatically recreate reusable keys, but ignore invalid single-use
// keys, assuming they have successfully been used, and recreating them might trigger
// unnecessary updates of other Terraform resources that depend on the key.
func shouldRecreateIfInvalid(reusable bool, recreateIfInvalid string) bool {
	if recreateIfInvalid == "always" {
		return true
	}
	if recreateIfInvalid == "never" {
		return false
	}
	return reusable
}

func (t *tailnetKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state tailnetKeyResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	key, err := t.Client.Keys().Get(ctx, state.ID.ValueString())
	if tailscale.IsNotFound(err) {
		state.Invalid = types.BoolValue(true)
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return
	} else if err != nil {
		resp.Diagnostics.AddError("Failed to fetch key", fmt.Sprintf("Error reading tailnet key with id %q: %s", state.ID, err.Error()))
		return
	} else {
		state.Invalid = types.BoolValue(false)
	}

	if key.KeyType != "auth" {
		resp.Diagnostics.AddError(fmt.Sprintf("Invalid key type '%s'", key.KeyType), "Only 'auth' keys are supported by this resource")
		return
	}

	if key.Invalid {
		state.Invalid = types.BoolValue(true)
	}

	state.ID = types.StringValue(key.ID)
	state.Reusable = types.BoolValue(key.Capabilities.Devices.Create.Reusable)
	state.Ephemeral = types.BoolValue(key.Capabilities.Devices.Create.Ephemeral)
	if key.Capabilities.Devices.Create.Tags == nil {
		key.Capabilities.Devices.Create.Tags = []string{}
	}
	tags, diags := types.SetValueFrom(ctx, types.StringType, key.Capabilities.Devices.Create.Tags)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.Tags = tags
	state.Preauthorized = types.BoolValue(key.Capabilities.Devices.Create.Preauthorized)
	state.Expiry = types.Int64PointerValue((*int64)(key.ExpirySeconds))
	state.CreatedAt = types.StringValue(key.Created.Format(time.RFC3339))
	state.ExpiresAt = types.StringValue(key.Expires.Format(time.RFC3339))
	state.Description = types.StringValue(key.Description)
	state.UserID = types.StringValue(key.UserID)

	// Terraform can call ModifyPlan again when applying a saved plan. Use the
	// same age both times so an update cannot turn into a replacement.
	var age []byte
	if !key.Created.IsZero() {
		age = strconv.AppendInt(nil, time.Now().Unix()-key.Created.Unix(), 10)
	}
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, tailnetKeyAgeSeconds, age)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (t *tailnetKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state tailnetKeyResourceModel
	diags := req.Plan.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	key, err := t.Client.Keys().Get(ctx, state.ID.ValueString())
	if tailscale.IsNotFound(err) {
		// key is nil in this case: persist the planned config (including any
		// attribute changes, e.g. recreate_if_invalid) with Invalid set, same
		// as Read does, rather than falling through to dereference it below.
		state.Invalid = types.BoolValue(true)
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return
	} else if err != nil {
		resp.Diagnostics.AddError("Failed to fetch key", fmt.Sprintf("Error reading tailnet key with id %q: %s", state.ID, err.Error()))
		return
	} else {
		state.Invalid = types.BoolValue(false)
	}

	if key.KeyType != "auth" {
		resp.Diagnostics.AddError(fmt.Sprintf("Invalid key type '%s'", key.KeyType), "Only 'auth' keys are supported by this resource")
		return
	}

	if key.Invalid {
		state.Invalid = types.BoolValue(true)
	}

	state.CreatedAt = types.StringValue(key.Created.Format(time.RFC3339))
	state.ExpiresAt = types.StringValue(key.Expires.Format(time.RFC3339))
	state.Description = types.StringValue(key.Description)
	state.UserID = types.StringValue(key.UserID)

	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (t *tailnetKeyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Do not replace on resource destroy.
	if req.Plan.Raw.IsNull() {
		return
	}

	var plan tailnetKeyResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An omitted expiry can retain an existing key's lifetime from state.
	if !plan.RotationPeriod.IsNull() && !plan.RotationPeriod.IsUnknown() {
		expiry := plan.Expiry.ValueInt64()
		if plan.Expiry.IsNull() || plan.Expiry.IsUnknown() {
			expiry = 90 * 24 * 60 * 60 // API default and maximum, in seconds.
		}
		if plan.RotationPeriod.ValueInt64() >= expiry {
			resp.Diagnostics.AddAttributeError(path.Root("rotation_period"), "Invalid rotation period",
				fmt.Sprintf("rotation_period must be less than expiry (%d seconds).", expiry))
			return
		}
	}

	if req.State.Raw.IsNull() {
		return
	}

	var age int64
	if !plan.Invalid.ValueBool() && !plan.RotationPeriod.IsNull() {
		if plan.RotationPeriod.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root("rotation_period"), "Unknown rotation period",
				"Terraform needs to know rotation_period during planning to determine whether to replace the existing key.")
			return
		}
		value, diags := req.Private.GetKey(ctx, tailnetKeyAgeSeconds)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() || len(value) == 0 {
			return
		}
		var err error
		age, err = strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			resp.Diagnostics.AddError("Cannot determine key age", err.Error())
			return
		}
	}
	if plan.shouldReplace(age) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("id"), types.StringUnknown())...)
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("id"))
	}
}

func (plan tailnetKeyResourceModel) shouldReplace(age int64) bool {
	// A consumed single-use key must still follow recreate_if_invalid.
	if plan.Invalid.ValueBool() {
		return shouldRecreateIfInvalid(plan.Reusable.ValueBool(), plan.RecreateIfInvalid.ValueString())
	}
	return !plan.RotationPeriod.IsNull() && !plan.RotationPeriod.IsUnknown() && age >= plan.RotationPeriod.ValueInt64()
}
