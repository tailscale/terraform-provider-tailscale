// Copyright (c) David Bond, Tailscale Inc, & Contributors
// SPDX-License-Identifier: MIT

package tailscale

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/objectvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// pamServiceTypes is each PAM service type by block name; the Service's type is
// "pam/" + its JSON name. The schema mirrors control's PAM configuration
// document: names are the snake_case of the JSON names, and Sensitive strings
// are credentials.
var pamServiceTypes = map[string]schema.SingleNestedBlock{
	"aws_s3":        pamAwsS3(),
	"cockroach":     pamCockroach(),
	"elasticsearch": pamElasticsearch(),
	"http":          pamHttp(),
	"kubernetes":    pamKubernetes(),
	"mongodb":       pamMongodb(),
	"mssql":         pamMssql(),
	"mysql":         pamMysql(),
	"postgresql":    pamPostgresql(),
	"rdp":           pamRdp(),
	"ssh":           pamSsh(),
	"tcp":           pamTcp(),
	"vnc":           pamVnc(),
}

var pamJSONNameOverrides = map[string]string{
	"aws_s3": "aws-s3",
}

func pamString(desc string) schema.StringAttribute {
	return schema.StringAttribute{Description: desc, Optional: true}
}

func pamRequiredString(desc string) schema.StringAttribute {
	return schema.StringAttribute{Description: desc, Required: true}
}

// pamSecret is a credential. pamObject adds its write-only _wo twin.
func pamSecret(desc string) schema.StringAttribute {
	return schema.StringAttribute{Description: desc, Optional: true, Sensitive: true}
}

const pamWriteOnlySuffix = "_wo"

// pamVersionSuffix ends the name of the version of a write-only credential.
const pamVersionSuffix = "_wo_version"

// pamVersion is the version attribute of the write-only credential woName.
func pamVersion(woName string) schema.StringAttribute {
	return schema.StringAttribute{
		Description: "Required with `" + woName + "`. Change it to send a new value.",
		Optional:    true,
		Validators:  []validator.String{stringvalidator.AlsoRequires(path.MatchRelative().AtParent().AtName(woName))},
	}
}

func pamRequiredSecret(desc string) schema.StringAttribute {
	a := pamSecret(desc)
	a.Optional, a.Required = false, true
	return a
}

func pamEnum(desc string, required bool, values ...string) schema.StringAttribute {
	return schema.StringAttribute{
		Description: desc + " One of " + quotedList(values) + ".",
		Required:    required,
		Optional:    !required,
		Validators:  []validator.String{stringvalidator.OneOf(values...)},
	}
}

func pamBool(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{Description: desc + " Defaults to `false`.", Optional: true, Computed: true, Default: booldefault.StaticBool(false)}
}

func pamStringList(desc string) schema.ListAttribute {
	return schema.ListAttribute{Description: desc, Optional: true, ElementType: types.StringType}
}

// pamFields holds schema.Attribute, schema.Block and pamChoiceField values by
// name.
type pamFields map[string]any

// pamChoiceField stands for a field of the document, named deployment,
// target or auth, that names one of the object's blocks. It is not an
// attribute: the block that is set is the choice.
type pamChoiceField struct{}

func pamObject(desc string, fields ...pamFields) schema.SingleNestedBlock {
	b := schema.SingleNestedBlock{
		Description: desc,
		Attributes:  map[string]schema.Attribute{},
		Blocks:      map[string]schema.Block{},
	}
	// Terraform enforces required attributes of absent single nested blocks, so
	// they are made optional and the block validates them when present.
	var required []path.Expression
	var choices []pamChoice
	for name, f := range pamMerge(fields...) {
		switch f := f.(type) {
		case pamChoiceField:
			c := pamChoice{attr: name}
			if name == "auth" {
				c.suffix = "_auth"
			}
			choices = append(choices, c)
		case schema.StringAttribute:
			if f.Sensitive {
				pamAddSecret(&b, name, f)
				continue
			}
			if f.Required {
				f.Required, f.Optional = false, true
				f.Description = "Required. " + f.Description
				required = append(required, path.MatchRelative().AtName(name))
			}
			b.Attributes[name] = f
		case schema.Int64Attribute:
			if f.Required {
				f.Required, f.Optional = false, true
				f.Description = "Required. " + f.Description
				required = append(required, path.MatchRelative().AtName(name))
			}
			b.Attributes[name] = f
		case schema.Attribute:
			if f.IsRequired() {
				panic(fmt.Sprintf("pamObject: required %T %s", f, name))
			}
			b.Attributes[name] = f
		case schema.Block:
			b.Blocks[name] = f
		default:
			panic(fmt.Sprintf("pamObject: %s is a %T", name, f))
		}
	}
	if len(required) > 0 {
		slices.SortFunc(required, func(a, b path.Expression) int { return strings.Compare(a.String(), b.String()) })
		b.Validators = append(b.Validators, objectvalidator.AlsoRequires(required...))
	}
	for _, c := range choices {
		for name, blk := range b.Blocks {
			if _, ok := blk.(schema.SingleNestedBlock); ok && strings.HasSuffix(name, c.suffix) {
				c.blocks = append(c.blocks, name)
			}
		}
		slices.Sort(c.blocks)
		b.Description += " Exactly one " + c.attr + " block must be set: " + quotedList(c.blocks) + "."
		b.Validators = append(b.Validators, c)
	}
	return b
}

// pamChoice says that exactly one of blocks must be set, and that the
// document names it in attr: the aws_rds block is deployment "awsRds", the
// private_key_auth block is auth "privateKey".
type pamChoice struct {
	attr, suffix string
	blocks       []string
}

// pamChoiceValues holds the blocks whose value in the document is not the
// camelCase form of their name.
var pamChoiceValues = map[string]string{"no_auth": "none"}

// value is what the document calls the block named name.
func (c pamChoice) value(name string) string {
	if v, ok := pamChoiceValues[name]; ok {
		return v
	}
	return pamJSONName(strings.TrimSuffix(name, c.suffix))
}

// block is the name of the block that the document calls value, or "".
func (c pamChoice) block(value string) string {
	for _, name := range c.blocks {
		if c.value(name) == value {
			return name
		}
	}
	return ""
}

// pamChoices are the choices of b.
func pamChoices(b schema.SingleNestedBlock) []pamChoice {
	var out []pamChoice
	for _, v := range b.Validators {
		if c, ok := v.(pamChoice); ok {
			out = append(out, c)
		}
	}
	return out
}

// pamIsMarker reports whether b has no settings, like no_auth: it is a
// choice only, and not part of the document.
func pamIsMarker(b schema.Block) bool {
	blk, ok := b.(schema.SingleNestedBlock)
	return ok && len(blk.Attributes) == 0 && len(blk.Blocks) == 0
}

func (c pamChoice) Description(context.Context) string {
	return fmt.Sprintf("exactly one %s block must be set", c.attr)
}

func (c pamChoice) MarkdownDescription(ctx context.Context) string { return c.Description(ctx) }

func (c pamChoice) ValidateObject(_ context.Context, req validator.ObjectRequest, resp *validator.ObjectResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	vals := req.ConfigValue.Attributes()
	n := 0
	for _, name := range c.blocks {
		v := vals[name]
		if v == nil || v.IsNull() {
			continue
		}
		if v.IsUnknown() {
			// A dynamic block may or may not exist: check at apply.
			return
		}
		n++
	}
	if n != 1 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid "+c.attr,
			fmt.Sprintf("Exactly one %s block must be set: %s.", c.attr, strings.Join(c.blocks, ", ")))
	}
}

func pamAddSecret(b *schema.SingleNestedBlock, name string, f schema.StringAttribute) {
	woName := name + pamWriteOnlySuffix
	required := f.Required
	f.Required, f.Optional = false, true
	wo := f
	wo.WriteOnly = true
	wo.Description = "Alternative to `" + name + "` that is not stored in the state."
	wo.Validators = []validator.String{
		stringvalidator.ConflictsWith(path.MatchRelative().AtParent().AtName(name)),
		stringvalidator.AlsoRequires(path.MatchRelative().AtParent().AtName(name + pamVersionSuffix)),
	}
	if required {
		f.Description = "Required, or `" + woName + "`. " + f.Description
		b.Validators = append(b.Validators, pamOneOf{name, woName})
	}
	b.Attributes[name] = f
	b.Attributes[woName] = wo
	b.Attributes[name+pamVersionSuffix] = pamVersion(woName)
}

// pamOneOf requires one of two attributes of a set object.
type pamOneOf [2]string

func (v pamOneOf) Description(context.Context) string {
	return fmt.Sprintf("one of %s or %s must be set", v[0], v[1])
}

func (v pamOneOf) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v pamOneOf) ValidateObject(_ context.Context, req validator.ObjectRequest, resp *validator.ObjectResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	vals := req.ConfigValue.Attributes()
	for _, name := range v {
		if val, ok := vals[name]; ok && !val.IsNull() {
			return
		}
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Missing credential",
		fmt.Sprintf("One of %q or %q must be set.", v[0], v[1]))
}

func pamMerge(fields ...pamFields) pamFields {
	out := pamFields{}
	for _, f := range fields {
		maps.Copy(out, f)
	}
	return out
}

func quotedList(values []string) string {
	s := ""
	for i, v := range values {
		switch {
		case i == 0:
		case i == len(values)-1:
			s += " or "
		default:
			s += ", "
		}
		s += "`" + v + "`"
	}
	return s
}

func pamHostnameAndPort(required bool) pamFields {
	return pamFields{
		"hostname": schema.StringAttribute{Description: "The hostname or IP address of the upstream.", Required: required, Optional: !required},
		"port": schema.Int64Attribute{
			Description: "The port of the upstream.",
			Required:    required,
			Optional:    !required,
			Validators:  []validator.Int64{int64validator.Between(1, 65535)},
		},
	}
}

func pamAwsCredentials() schema.SingleNestedBlock {
	return pamObject("Static AWS credentials or a profile to use. If unset, the connector uses the AWS credentials of its environment.", pamFields{
		"access_key_id":     pamString("The AWS access key ID. Required with `secret_access_key`."),
		"secret_access_key": pamSecret("The AWS secret access key. Required with `access_key_id`."),
		"session_token":     pamSecret("An AWS session token, for temporary credentials."),
		"profile":           pamString("The AWS profile to use from the connector's AWS configuration."),
	})
}

func pamUsernameProvider() schema.StringAttribute {
	return pamEnum("Where the username comes from: `defined` uses `username`, `promptClient` asks the user and `connectorUser` uses the user the connector runs as. Defaults to `defined`.", false, "defined", "promptClient", "connectorUser")
}

func pamDatabasePasswordAuth(desc string) schema.SingleNestedBlock {
	return pamObject(desc, pamFields{
		"username": pamRequiredString("The username to log in with."),
		"password": pamRequiredSecret("The password to log in with."),
	})
}

func pamDatabasePasswordCaAuth() schema.SingleNestedBlock {
	return pamObject("The settings of `password` auth.", pamFields{
		"username":       pamRequiredString("The username to log in with."),
		"password":       pamRequiredSecret("The password to log in with."),
		"ca_certificate": pamString("A PEM encoded CA certificate to verify the upstream with."),
	})
}

func pamDatabaseTlsAuth() schema.SingleNestedBlock {
	return pamObject("The settings of `tls` auth.", pamFields{
		"username":       pamRequiredString("The username to log in with."),
		"password":       pamRequiredSecret("The password to log in with."),
		"ca_certificate": pamString("A PEM encoded CA certificate to verify the upstream with."),
		"certificate":    pamString("A PEM encoded client certificate. Required with `key`."),
		"key":            pamSecret("The PEM encoded private key of `certificate`."),
	})
}

func pamStandardDatabase(auths ...string) schema.SingleNestedBlock {
	authBlocks := map[string]pamFields{
		"password":  {"password_auth": pamDatabasePasswordAuth("The settings of `password` auth.")},
		"tls":       {"tls_auth": pamDatabaseTlsAuth()},
		"kerberos":  {"kerberos_auth": pamDatabasePasswordAuth("The settings of `kerberos` auth.")},
		"sqlServer": {"sql_server_auth": pamDatabasePasswordAuth("The settings of `sqlServer` auth.")},
		"none":      {"no_auth": pamObject("No authentication to the database.")},
	}
	attrs := []pamFields{
		pamHostnameAndPort(true),
		{
			"auth":     pamChoiceField{},
			"database": pamString("The database to connect to."),
		},
	}
	for _, a := range auths {
		attrs = append(attrs, authBlocks[a])
	}
	return pamObject("The settings of the `standard` (self-managed) deployment.", attrs...)
}

func pamAwsRdsDatabase() schema.SingleNestedBlock {
	return pamObject("The settings of the `awsRds` (AWS RDS) deployment.", pamHostnameAndPort(true), pamFields{
		"auth":          pamChoiceField{},
		"database":      pamString("The database to connect to."),
		"password_auth": pamDatabasePasswordCaAuth(),
		"iam_auth": pamObject("The settings of `iam` auth.", pamFields{
			"aws_credentials": pamAwsCredentials(),
			"region":          pamRequiredString("The AWS region of the RDS instance."),
			"username":        pamRequiredString("The database user to log in as."),
			"ca_certificate":  pamString("A PEM encoded CA certificate to verify the upstream with."),
		}),
	})
}

func pamGcpCloudSqlDatabase() schema.SingleNestedBlock {
	return pamObject("The settings of the `gcpCloudSql` (Google Cloud SQL) deployment. `password_auth` and `tls_auth` require `hostname` and `port`.", pamHostnameAndPort(false), pamFields{
		"auth":          pamChoiceField{},
		"database":      pamString("The database to connect to."),
		"password_auth": pamDatabasePasswordAuth("The settings of `password` auth."),
		"tls_auth":      pamDatabaseTlsAuth(),
		"connector_auth": pamObject("The settings of `connector` auth, which connects through the Cloud SQL connector.", pamFields{
			"username":         pamRequiredString("The username to log in with."),
			"password":         pamRequiredSecret("The password to log in with."),
			"instance_id":      pamRequiredString("The Cloud SQL instance connection name."),
			"credentials_json": pamSecret("A Google Cloud service account key, as JSON. If unset, the connector uses the credentials of its environment."),
		}),
		"connector_iam_auth": pamObject("The settings of `connectorIam` auth, which connects through the Cloud SQL connector with IAM database authentication.", pamFields{
			"username":         pamRequiredString("The IAM database user to log in as."),
			"instance_id":      pamRequiredString("The Cloud SQL instance connection name."),
			"credentials_json": pamSecret("A Google Cloud service account key, as JSON. If unset, the connector uses the credentials of its environment."),
		}),
	})
}

func pamMongoIamAuth() schema.SingleNestedBlock {
	return pamObject("The settings of `iam` auth.", pamFields{
		"aws_credentials": pamAwsCredentials(),
		"region":          pamRequiredString("The AWS region of the cluster."),
		"ca_certificate":  pamString("A PEM encoded CA certificate to verify the upstream with."),
	})
}

// pamServiceType is a service type whose sessions can be recorded.
func pamServiceType(name string, fields ...pamFields) schema.SingleNestedBlock {
	return pamUnrecordedServiceType(name, append(fields, pamFields{
		"recording_enabled": pamBool("Whether sessions to the Service are recorded."),
	})...)
}

func pamUnrecordedServiceType(name string, fields ...pamFields) schema.SingleNestedBlock {
	return pamObject("Makes the Service a PAM service of type "+name+", with these settings. At most one service type block may be set.", fields...)
}

func pamDeployment() pamFields { return pamFields{"deployment": pamChoiceField{}} }

// pamKeyedSecrets is a list of credentials by key, each with a value or a
// write-only value_wo. The document holds them as an object.
func pamKeyedSecrets(desc, keyDesc, valueDesc string) schema.ListNestedBlock {
	obj := pamObject("", pamFields{
		"key":   pamRequiredString(keyDesc),
		"value": pamRequiredSecret(valueDesc),
	})
	return schema.ListNestedBlock{
		Description:  desc,
		NestedObject: schema.NestedBlockObject{Attributes: obj.Attributes, Validators: obj.Validators},
	}
}

func pamPostgresql() schema.SingleNestedBlock { return pamSqlDatabase("PostgreSQL") }

func pamMysql() schema.SingleNestedBlock { return pamSqlDatabase("MySQL") }

func pamSqlDatabase(name string) schema.SingleNestedBlock {
	return pamServiceType(name, pamDeployment(), pamFields{
		"standard":      pamStandardDatabase("password", "tls"),
		"aws_rds":       pamAwsRdsDatabase(),
		"gcp_cloud_sql": pamGcpCloudSqlDatabase(),
	})
}

func pamCockroach() schema.SingleNestedBlock {
	return pamServiceType("CockroachDB", pamDeployment(), pamFields{
		"standard": pamStandardDatabase("password", "tls"),
	})
}

func pamMongodb() schema.SingleNestedBlock {
	return pamServiceType("MongoDB", pamDeployment(), pamFields{
		"standard": pamStandardDatabase("password", "tls", "none"),
		"aws_document_db": pamObject("The settings of the `awsDocumentDb` (AWS DocumentDB) deployment.", pamHostnameAndPort(true), pamFields{
			"auth":          pamChoiceField{},
			"database":      pamString("The database to connect to."),
			"password_auth": pamDatabasePasswordCaAuth(),
			"iam_auth":      pamMongoIamAuth(),
		}),
		"mongodb_atlas": pamObject("The settings of the `mongodbAtlas` (MongoDB Atlas) deployment.", pamFields{
			"hostname":      pamRequiredString("The hostname of the Atlas cluster."),
			"auth":          pamChoiceField{},
			"database":      pamString("The database to connect to."),
			"password_auth": pamDatabasePasswordCaAuth(),
			"iam_auth":      pamMongoIamAuth(),
		}),
	})
}

func pamMssql() schema.SingleNestedBlock {
	return pamServiceType("Microsoft SQL Server", pamDeployment(), pamFields{
		"standard": pamStandardDatabase("kerberos", "sqlServer"),
		"azure_sql": pamObject("The settings of the `azureSql` (Azure SQL) deployment.", pamHostnameAndPort(true), pamFields{
			"auth":                     pamChoiceField{},
			"database":                 pamString("The database to connect to."),
			"azure_ad_password_auth":   pamDatabasePasswordAuth("The settings of `azureAdPassword` auth."),
			"azure_ad_integrated_auth": pamObject("Authenticates with Azure AD as the identity of the connector."),
			"kerberos_auth":            pamDatabasePasswordAuth("The settings of `kerberos` auth."),
			"sql_server_auth":          pamDatabasePasswordAuth("The settings of `sqlServer` auth."),
		}),
	})
}

func pamElasticsearch() schema.SingleNestedBlock {
	return pamServiceType("Elasticsearch", pamDeployment(), pamFields{
		"standard": pamObject("The settings of the `standard` (self-managed) deployment.", pamHostnameAndPort(true), pamFields{
			"protocol":    pamEnum("The protocol to reach the upstream with.", true, "http", "https"),
			"host_header": pamString("The Host header to send to the upstream."),
			"auth":        pamChoiceField{},
			"basic_auth":  pamDatabasePasswordAuth("The settings of `basic` auth."),
		}),
	})
}

func pamHttp() schema.SingleNestedBlock {
	return pamServiceType("HTTP", pamDeployment(), pamFields{
		"standard": pamObject("The settings of the `standard` deployment.", pamHostnameAndPort(true), pamFields{
			"scheme":      pamEnum("The scheme to reach the upstream with.", true, "http", "https"),
			"host_header": pamRequiredString("The Host header to send to the upstream."),
			"headers": schema.ListNestedBlock{
				Description: "A header to add to each request to the upstream. A header that carries a credential belongs in `secret_headers`.",
				NestedObject: schema.NestedBlockObject{Attributes: map[string]schema.Attribute{
					"key":   pamRequiredString("The name of the header."),
					"value": pamRequiredString("The value of the header."),
				}},
			},
			"secret_headers": pamKeyedSecrets("A header that carries a credential, like Authorization, to add to each request to the upstream.", "The name of the header.", "The value of the header."),
		}),
	})
}

func pamKubernetes() schema.SingleNestedBlock {
	return pamServiceType("Kubernetes", pamDeployment(), pamFields{
		"impersonation_enabled": pamBool("Whether the connector impersonates the Tailscale user in requests to the cluster."),
		"standard": pamObject("The settings of the `standard` deployment. If unset, the connector uses its in-cluster configuration.", pamFields{
			"kubeconfig_path":            pamString("The path of a kubeconfig file on the connector."),
			"context":                    pamString("The kubeconfig context to use."),
			"server":                     pamString("The URL of the Kubernetes API server."),
			"certificate_authority":      pamString("The path of a CA certificate file on the connector."),
			"certificate_authority_data": pamString("A base64 encoded PEM CA certificate."),
			"client_certificate":         pamString("The path of a client certificate file on the connector."),
			"client_certificate_data":    pamString("A base64 encoded PEM client certificate."),
			"client_key":                 pamString("The path of a client key file on the connector."),
			"client_key_data":            pamSecret("A base64 encoded PEM client key."),
			"token":                      pamSecret("A bearer token."),
			"token_file":                 pamString("The path of a bearer token file on the connector."),
		}),
		"aws_eks": pamObject("The settings of the `awsEks` (AWS EKS) deployment.", pamFields{
			"cluster":         pamRequiredString("The name of the EKS cluster."),
			"region":          pamRequiredString("The AWS region of the EKS cluster."),
			"aws_credentials": pamAwsCredentials(),
		}),
	})
}

func pamAwsS3() schema.SingleNestedBlock {
	return pamServiceType("AWS S3", pamFields{
		"aws_credentials":  pamAwsCredentials(),
		"bucket_allowlist": pamStringList("The buckets that may be accessed. `*` is a wildcard. If unset, all buckets may be accessed."),
	})
}

func pamRdp() schema.SingleNestedBlock {
	return pamUnrecordedServiceType("RDP", pamHostnameAndPort(true), pamFields{
		"username": pamString("The username to log in with. Required with `password` or `domain`."),
		"password": pamSecret("The password to log in with. Required with `username`."),
		"domain":   pamString("The domain of the user."),
	})
}

func pamTcp() schema.SingleNestedBlock {
	return pamUnrecordedServiceType("TCP", pamHostnameAndPort(true))
}

func pamVnc() schema.SingleNestedBlock {
	return pamUnrecordedServiceType("VNC", pamHostnameAndPort(true), pamFields{
		"password": pamSecret("The VNC password, at most 8 characters."),
	})
}

func pamSsh() schema.SingleNestedBlock {
	usernameAttrs := func() pamFields {
		return pamFields{
			"username_provider": pamUsernameProvider(),
			"username":          pamString("The username to log in with. Required if `username_provider` is `defined`, and must be unset otherwise."),
		}
	}
	return pamServiceType("SSH", pamDeployment(), pamFields{
		"standard": pamObject("The settings of the `standard` deployment.", pamHostnameAndPort(true), pamFields{
			"auth": pamChoiceField{},
			"password_auth": pamObject("The settings of `password` auth.", usernameAttrs(), pamFields{
				"password": pamRequiredSecret("The password to log in with."),
			}),
			"private_key_auth": pamObject("The settings of `privateKey` auth.", usernameAttrs(), pamFields{
				"private_key": pamRequiredSecret("The PEM encoded private key to log in with."),
			}),
			"certificate_auth": pamObject("The settings of `certificate` auth, which logs in with a certificate issued by the connector.", usernameAttrs()),
		}),
		"aws_ssm": pamObject("The settings of the `awsSsm` (AWS Systems Manager) deployment.", pamFields{
			"target": pamChoiceField{},
			"ec2": pamObject("The settings of the `ec2` target.", pamFields{
				"instance_id":     pamRequiredString("The ID of the EC2 instance."),
				"region":          pamRequiredString("The AWS region of the EC2 instance."),
				"aws_credentials": pamAwsCredentials(),
			}),
			"ecs": pamObject("The settings of the `ecs` target.", pamFields{
				"region":          pamRequiredString("The AWS region of the ECS cluster."),
				"cluster":         pamRequiredString("The name of the ECS cluster."),
				"service":         pamRequiredString("The name of the ECS service."),
				"aws_credentials": pamAwsCredentials(),
			}),
		}),
		"aws_ec2_instance_connect": pamObject("The settings of the `awsEc2InstanceConnect` (AWS EC2 Instance Connect) deployment.", pamHostnameAndPort(true), usernameAttrs(), pamFields{
			"instance_id":     pamRequiredString("The ID of the EC2 instance."),
			"region":          pamRequiredString("The AWS region of the EC2 instance."),
			"endpoint_id":     pamString("The ID of an EC2 Instance Connect Endpoint to connect through, like `eice-0123456789abcdef0`."),
			"aws_credentials": pamAwsCredentials(),
		}),
		"built_in": pamObject("The settings of the `builtIn` deployment, which uses the SSH server built into the connector.", usernameAttrs()),
	})
}
