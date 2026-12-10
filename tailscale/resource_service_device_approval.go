// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"tailscale.com/client/tailscale/v2"
)

var (
	_ resource.Resource                = &serviceDeviceApprovalResource{}
	_ resource.ResourceWithConfigure   = &serviceDeviceApprovalResource{}
	_ resource.ResourceWithImportState = &serviceDeviceApprovalResource{}
)

type serviceDeviceApprovalModel struct {
	ID           types.String `tfsdk:"id"`
	ServiceName  types.String `tfsdk:"service_name"`
	DeviceID     types.String `tfsdk:"device_id"`
	AutoApproved types.Bool   `tfsdk:"auto_approved"`
}

// NewServiceDeviceApprovalResource returns a new Service device approval resource.
func NewServiceDeviceApprovalResource() resource.Resource {
	return &serviceDeviceApprovalResource{}
}

type serviceDeviceApprovalResource struct {
	ResourceBase
}

func (r *serviceDeviceApprovalResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service_device_approval"
}

func (r *serviceDeviceApprovalResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The Service device approval resource approves a device to host a Tailscale Service. " +
			"A device serves a Service only once it is approved to. " +
			"Destroying the resource revokes the approval, though a device that an autoApprovers rule of the tailnet policy approves stays approved.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "The Service name and device ID, joined by a slash, e.g. `svc:my-service/nABC123CNTRL`.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"service_name": schema.StringAttribute{
				Description: "The name of the Service, e.g. `svc:my-service`.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile("^svc:.*"), "must start with svc:"),
				},
			},
			"device_id": schema.StringAttribute{
				Description: "The ID of the device to approve. Its `node_id` is preferred, but its legacy `id` also works.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"auto_approved": schema.BoolAttribute{
				Description: "Whether an autoApprovers rule of the tailnet policy also approves the device.",
				Computed:    true,
			},
		},
	}
}

func (r *serviceDeviceApprovalResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan serviceDeviceApprovalModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	name, deviceID := plan.ServiceName.ValueString(), plan.DeviceID.ValueString()
	approval, err := r.Client.Services().SetDeviceApproval(ctx, name, deviceID, true)
	if err != nil {
		resp.Diagnostics.AddError("Failed to approve device to host Service", err.Error())
		return
	}

	plan.ID = types.StringValue(name + "/" + deviceID)
	plan.AutoApproved = types.BoolValue(approval.AutoApproved)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serviceDeviceApprovalResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state serviceDeviceApprovalModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	approval, err := r.Client.Services().GetDeviceApproval(ctx, state.ServiceName.ValueString(), state.DeviceID.ValueString())
	if err != nil {
		if tailscale.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Failed to fetch Service device approval", err.Error())
		return
	}
	if !approval.Approved {
		resp.State.RemoveResource(ctx)
		return
	}

	state.AutoApproved = types.BoolValue(approval.AutoApproved)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never called: every attribute requires replacement.
func (r *serviceDeviceApprovalResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State.Raw = req.Plan.Raw
}

func (r *serviceDeviceApprovalResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state serviceDeviceApprovalModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	_, err := r.Client.Services().SetDeviceApproval(ctx, state.ServiceName.ValueString(), state.DeviceID.ValueString(), false)
	if err != nil && !tailscale.IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to revoke Service device approval", err.Error())
	}
}

func (r *serviceDeviceApprovalResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	name, deviceID, ok := strings.Cut(req.ID, "/")
	if !ok || name == "" || deviceID == "" {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("Want <service name>/<device ID>, like svc:my-service/nABC123CNTRL, got %q.", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("service_name"), name)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("device_id"), deviceID)...)
}
