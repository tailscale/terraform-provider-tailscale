// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"tailscale.com/client/tailscale/v2"
)

var (
	_ resource.Resource                     = &serviceResource{}
	_ resource.ResourceWithConfigure        = &serviceResource{}
	_ resource.ResourceWithImportState      = &serviceResource{}
	_ resource.ResourceWithConfigValidators = &serviceResource{}
)

const pamServiceTypePrefix = "pam/"

var pamServiceTypeNames = slices.Sorted(maps.Keys(pamServiceTypes))

type serviceResourceModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	DisplayName types.String `tfsdk:"display_name"`
	Addrs       types.List   `tfsdk:"addrs"`
	Comment     types.String `tfsdk:"comment"`
	Ports       types.Set    `tfsdk:"ports"`
	Tags        types.Set    `tfsdk:"tags"`

	AwsS3         types.Object `tfsdk:"aws_s3"`
	Cockroach     types.Object `tfsdk:"cockroach"`
	Elasticsearch types.Object `tfsdk:"elasticsearch"`
	Http          types.Object `tfsdk:"http"`
	Kubernetes    types.Object `tfsdk:"kubernetes"`
	Mongodb       types.Object `tfsdk:"mongodb"`
	Mssql         types.Object `tfsdk:"mssql"`
	Mysql         types.Object `tfsdk:"mysql"`
	Postgresql    types.Object `tfsdk:"postgresql"`
	Rdp           types.Object `tfsdk:"rdp"`
	Ssh           types.Object `tfsdk:"ssh"`
	Tcp           types.Object `tfsdk:"tcp"`
	Vnc           types.Object `tfsdk:"vnc"`
}

func (m *serviceResourceModel) pamTypes() map[string]*types.Object {
	return map[string]*types.Object{
		"aws_s3":        &m.AwsS3,
		"cockroach":     &m.Cockroach,
		"elasticsearch": &m.Elasticsearch,
		"http":          &m.Http,
		"kubernetes":    &m.Kubernetes,
		"mongodb":       &m.Mongodb,
		"mssql":         &m.Mssql,
		"mysql":         &m.Mysql,
		"postgresql":    &m.Postgresql,
		"rdp":           &m.Rdp,
		"ssh":           &m.Ssh,
		"tcp":           &m.Tcp,
		"vnc":           &m.Vnc,
	}
}

// pamType is the block name of m's PAM service type, or "".
func (m *serviceResourceModel) pamType() string {
	for name, obj := range m.pamTypes() {
		if !obj.IsNull() {
			return name
		}
	}
	return ""
}

// managesPAM reports whether m has a PAM service type block.
func (m *serviceResourceModel) managesPAM() bool { return m.pamType() != "" }

// NewServiceResource returns a new service resource.
func NewServiceResource() resource.Resource {
	return &serviceResource{}
}

type serviceResource struct {
	ResourceBase
	ResourceImportedByID
}

// Metadata defines the resource name as it appears in Terraform configurations.
func (r *serviceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service"
}

// Schema defines a schema describing what fields can be defined in the resource.
func (r *serviceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	blocks := map[string]schema.Block{}
	for name, b := range pamServiceTypes {
		blocks[name] = b
	}

	resp.Schema = schema.Schema{
		Description: "The Service resource allows you to manage Tailscale Services in your Tailscale network. Services let you publish internal resources (like databases or web servers) as named resources in your tailnet. Services provide a stable MagicDNS name, a Tailscale virtual IP address pair, can be served by multiple nodes, and are valid access control destinations. See https://tailscale.com/docs/features/tailscale-services) for more information." +
			"\n\nA Service can also be a Tailscale-native PAM (privileged access management) service, whose devices, PAM connectors, broker access to an upstream such as a database, SSH server or Kubernetes cluster, holding the credentials to it. At most one service type block, like `postgresql` or `ssh`, may be set. Without a service type block, the Service is a generic one.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				Description: "The name of the Service. Must begin with `svc:`.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(regexp.MustCompile("^svc:.*"), "must start with svc:"),
				},
			},
			"id": schema.StringAttribute{
				// The ID must be predictable to support importing existing
				// Services, e.g. 'terraform import tailscale_service.my_service
				// svc:my-service'. The Service name will be a known value and
				// is the ID used by the API anyway.
				Description: "The Service name, e.g. 'svc:my-service'.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"display_name": schema.StringAttribute{
				Description: "An optional human-readable label for the Service, shown in the admin console and to clients with access to it. At most 64 characters.",
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Validators:  []validator.String{stringvalidator.LengthAtMost(64)},
			},
			"addrs": schema.ListAttribute{
				Description: "The IP addresses assigned to the Service.",
				Computed:    true,
				ElementType: types.StringType,
				PlanModifiers: []planmodifier.List{
					listplanmodifier.UseStateForUnknown(),
				},
			},
			"comment": schema.StringAttribute{
				Description: "An optional comment describing the Service.",
				Computed:    true,
				Optional:    true,
				Default:     stringdefault.StaticString(""),
			},
			"ports": schema.SetAttribute{
				Description: "A list of protocol:port pairs to be exposed by the Service. The only supported protocol is \"tcp\" at this time. \"do-not-validate\" can be used to skip validation.",
				Required:    true,
				ElementType: types.StringType,
			},
			"tags": schema.SetAttribute{
				Description: "The ACL tags applied to the Service.",
				Computed:    true,
				Optional:    true,
				ElementType: types.StringType,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
			},
		},
		Blocks: blocks,
	}
}

func (r *serviceResource) ConfigValidators(_ context.Context) []resource.ConfigValidator {
	var exprs []path.Expression
	for _, name := range pamServiceTypeNames {
		exprs = append(exprs, path.MatchRoot(name))
	}
	return []resource.ConfigValidator{resourcevalidator.Conflicting(exprs...)}
}

func (r *serviceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config serviceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !r.put(ctx, &plan, &config, &serviceResourceModel{}, &resp.Diagnostics) {
		return
	}

	plan.ID = plan.Name

	// Re-fetch to get the 'addrs' which are computed by the API
	createdSvc, err := r.Client.Services().Get(ctx, plan.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to fetch service for IPs", err.Error())
		return
	}

	plan.Addrs = ListOfStringValue(ctx, createdSvc.Addrs, &resp.Diagnostics)

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serviceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state serviceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	svc, err := r.Client.Services().Get(ctx, state.ID.ValueString())
	if err != nil {
		if tailscale.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Failed to fetch Service", err.Error())
		return
	}

	state.Name = types.StringValue(svc.Name)
	state.DisplayName = types.StringValue(svc.DisplayName)
	state.Comment = types.StringValue(svc.Comment)
	state.Addrs = ListOfStringValue(ctx, svc.Addrs, &resp.Diagnostics)
	state.Ports = SetOfStringValue(ctx, svc.Ports, &resp.Diagnostics)
	if svc.Tags == nil {
		svc.Tags = []string{}
	}
	state.Tags = SetOfStringValue(ctx, svc.Tags, &resp.Diagnostics)

	readPAMConfig(svc, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *serviceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, config, state serviceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !r.put(ctx, &plan, &config, &state, &resp.Diagnostics) {
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *serviceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state serviceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	err := r.Client.Services().Delete(ctx, state.ID.ValueString())
	if err != nil && !tailscale.IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete Service", err.Error())
	}
}

// put creates or updates the Service that plan describes. config holds the
// write-only credentials, and state decides which of them are sent.
func (r *serviceResource) put(ctx context.Context, plan, config, state *serviceResourceModel, diags *diag.Diagnostics) bool {
	svc := buildService(ctx, plan, config, state, diags)
	if diags.HasError() {
		return false
	}

	if err := r.Client.Services().CreateOrUpdate(ctx, svc); err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "no stored credential to keep"):
			msg += "\n\nThe Service does not store that write-only credential. Change its *_wo_version so that it is sent."
		case state.ID.IsNull() && strings.Contains(msg, "when updating a service"):
			msg += "\n\nA Service named " + svc.Name + " already exists. Import it with terraform import."
		}
		diags.AddError("Failed to create or update Service", msg)
		return false
	}
	return true
}

func buildService(ctx context.Context, model, config, state *serviceResourceModel, diags *diag.Diagnostics) tailscale.Service {
	var ports, tags, addrs []string
	diags.Append(model.Ports.ElementsAs(ctx, &ports, false)...)
	diags.Append(model.Tags.ElementsAs(ctx, &tags, false)...)

	if !model.Addrs.IsNull() && !model.Addrs.IsUnknown() {
		diags.Append(model.Addrs.ElementsAs(ctx, &addrs, false)...)
	}

	svc := tailscale.Service{
		Name:        model.Name.ValueString(),
		DisplayName: model.DisplayName.ValueString(),
		Comment:     model.Comment.ValueString(),
		Addrs:       addrs,
		Ports:       ports,
		Tags:        tags,
	}

	doc := map[string]any{"recordingEnabled": false}
	fields, configFields, stateFields := model.pamTypes(), config.pamTypes(), state.pamTypes()
	for _, name := range pamServiceTypeNames {
		obj := *fields[name]
		if obj.IsNull() || obj.IsUnknown() {
			continue
		}
		m, err := pamObjectToJSON(pamServiceTypes[name], obj, pamWriteOnly{Config: *configFields[name], State: *stateFields[name]})
		if err != nil {
			diags.AddError("Failed to build PAM service config", fmt.Sprintf("%s: %v", name, err))
			return svc
		}
		// recording_enabled is in the type's block, but at the root of the document.
		if v, ok := m["recordingEnabled"]; ok {
			doc["recordingEnabled"] = v
			delete(m, "recordingEnabled")
		}
		key := pamJSONName(name)
		svc.ServiceType = pamServiceTypePrefix + key
		doc[key] = m
	}
	if svc.ServiceType == "" {
		return svc
	}

	b, err := json.Marshal(doc)
	if err != nil {
		diags.AddError("Failed to encode PAM service config", err.Error())
		return svc
	}
	svc.Config = b
	return svc
}

// readPAMConfig keeps the credentials in state, which the API redacts.
func readPAMConfig(svc *tailscale.Service, state *serviceResourceModel, diags *diag.Diagnostics) {
	var doc map[string]any
	if len(svc.Config) > 0 {
		if err := json.Unmarshal(svc.Config, &doc); err != nil {
			diags.AddError("Failed to decode PAM service config", err.Error())
			return
		}
	}

	matched := false
	for name, field := range state.pamTypes() {
		b := pamServiceTypes[name]
		attrTypes := b.Type().(types.ObjectType).AttrTypes
		key := pamJSONName(name)
		m, ok := doc[key].(map[string]any)
		if !ok || svc.ServiceType != pamServiceTypePrefix+key {
			*field = types.ObjectNull(attrTypes)
			continue
		}
		if _, ok := b.Attributes["recording_enabled"]; ok {
			m["recordingEnabled"] = doc["recordingEnabled"]
		}
		obj, err := pamObjectFromJSON(b, m, *field)
		if err != nil {
			diags.AddError("Failed to read PAM service config", fmt.Sprintf("%s: %v", name, err))
			return
		}
		*field = obj
		matched = true
	}
	if svc.ServiceType != "" && !matched {
		diags.AddWarning("Unsupported Service type",
			fmt.Sprintf("Service %s has type %q, which this provider does not support. Any update will make it a generic Service.", svc.Name, svc.ServiceType))
	}
}
