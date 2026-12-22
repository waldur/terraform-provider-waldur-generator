package common

import (
	"github.com/waldur/terraform-provider-waldur-generator/internal/config"
)

// Renderer defines the interface for rendering templates
type Renderer interface {
	RenderTemplate(templateName string, templatePaths []string, data interface{}, outputDir, fileName string) error
}

// FieldInfo represents information about a field extracted from OpenAPI schema
type FieldInfo struct {
	Name               string // JSON field name, e.g., "name"
	Type               string // OpenAPI type: "string", "integer", "boolean", "number", "array", "object"
	Required           bool   // Whether field is in schema.Required array
	ReadOnly           bool   // Whether field is marked readOnly in schema
	Description        string // Field description from schema
	Format             string // OpenAPI format: "date-time", "uuid", etc.
	GoType             string // Terraform Framework type: "types.String", "types.List", "types.Object", etc.
	ForceNew           bool   // Whether field requires replacement on change (immutable)
	ServerComputed     bool   // Whether value can be set by server (readOnly or response-only)
	UseStateForUnknown bool   // Whether to use UseStateForUnknown plan modifier
	// SetMatchKeys names the item attributes that identify an element of a
	// configurable set, so the plan can keep that element's prior state.
	SetMatchKeys []string
	IsPathParam  bool // Whether field is a path parameter (should not be in JSON body)

	// Complex type support
	Enum       []string    // For enums: allowed values (only for string type)
	ItemType   string      // For arrays: type of items ("string", "integer", "object", etc.)
	ItemSchema *FieldInfo  // For arrays of objects: nested schema
	Properties []FieldInfo // For nested objects: object properties

	// Validation support
	Minimum *float64 // Minimum value for numeric fields
	Maximum *float64 // Maximum value for numeric fields
	Pattern string   // Regex pattern for string fields

	// Type Information
	SDKType   string   // Pre-calculated Go SDK type string (e.g., "*string", "[]common.Tag")
	IsPointer bool     // Whether the SDK type is a pointer
	TypeMeta  TypeMeta // Pre-calculated type-specific strings for templates

	// Ref support
	RefName       string // Ref name for object type
	SchemaSkip    bool   // Whether to skip this field in Terraform schema generation
	IsDataSource  bool   // Whether this field is part of a Data Source schema
	AttrTypeRef   string // Reference name for attribute type (helper function name)
	JsonTag       string // Custom JSON tag (optional)
	HasDefault    bool   // Whether field has a default value in OpenAPI schema
	UnknownIfNull bool   // Whether to use UnknownIfNull plan modifier
	TrimmedByAPI  bool   // The API strips surrounding whitespace; see config.FieldConfig
	StoredFrom    string // Read-only copy of this API field as the API stored it (stored_<name>)

	// LenientStringMap marks a map that Terraform presents as map(string) even
	// though the API does not constrain its value type. The Terraform schema and
	// the request struct stay map[string]string; only the response struct decodes
	// through JSONStringMap, so object, array and scalar values do not fail JSON
	// decoding. See the marketplace_order override in components/resource.
	LenientStringMap bool

	// Sensitive marks an attribute Terraform redacts in its output.
	Sensitive bool
}

// ResourceData holds all data required to generate resource/sdk code
type ResourceData struct {
	Name                  string
	Service               string // e.g., "openstack", "marketplace"
	CleanName             string // e.g., "instance", "order"
	Plugin                string
	Operations            config.OperationSet
	APIPaths              map[string]string
	CreateFields          []FieldInfo
	UpdateFields          []FieldInfo
	ResponseFields        []FieldInfo
	ModelFields           []FieldInfo
	IsOrder               bool
	IsDatasourceOnly      bool // True if this is a datasource-only definition (no resource)
	Source                *config.LinkResourceConfig
	Target                *config.LinkResourceConfig
	LinkCheckKey          string
	OfferingType          string
	UpdateActions         []UpdateAction
	StandaloneActions     []UpdateAction
	TerminationAttributes []config.ParameterConfig
	CreateOperation       *config.CreateOperationConfig
	CompositeKeys         []string
	NestedStructs         []FieldInfo // Only used for legacy resource generation if needed
	FilterParams          []FilterParam
	BaseOperationID       string // Base operation ID for actions
	HasDataSource         bool   // True if a corresponding data source exists
	PluralDataSourceName  string // Name of the plural (list) data source, if one is generated
	IsEphemeral           bool   // True for an ephemeral resource (its own package, nothing else)
	EphemeralTypeName     string // Terraform type name of an ephemeral resource
	EphemeralMethod       string // HTTP method of the ephemeral resource's operation
	EphemeralPathParams   []EphemeralPathParam
	SkipPolling           bool // True if resource does not need polling (e.g. Structure Project)
	TemplateFiles         []string
	ScopeType             string // For scoped_permission: API collection prefix, e.g. "projects"
	ScopeField            string // For scoped_permission: Terraform attribute name, e.g. "project"
}

// EphemeralPathParam binds a path parameter of an ephemeral resource's
// operation to the required Terraform argument that supplies it.
type EphemeralPathParam struct {
	Param     string // Path parameter, e.g. "uuid"
	Attribute string // Terraform argument, e.g. "id"
	FieldName string // Go field name of the argument in the model
	ArgName   string // Go parameter name in the generated client method
	InModel   bool   // The argument is already a field of the response model ("id")
}

// UpdateAction represents an enriched update action with resolved API path
type UpdateAction struct {
	Name      string // Action name (e.g., "update_limits")
	Operation string // OpenAPI operation ID
	Param     string // Terraform attribute whose change triggers the action
	// RequestParam is the key the attribute's value is sent under. It differs
	// from Param when the API names it differently, e.g. extend takes the
	// volume's size as disk_size.
	RequestParam string
	Path         string // Resolved API path from OpenAPI
	// BodyIsArray reports whether the operation's request body is a bare JSON
	// array rather than an object wrapping the param. Both shapes exist in the
	// Waldur API: openstack_security_groups_set_rules takes a bare array, while
	// openstack_instances_update_floating_ips takes {"floating_ips": [...]}.
	// This has to come from the request schema — the param's own type is an
	// array in both cases, so keying off that sends a bare array to endpoints
	// that expect a wrapper.
	BodyIsArray bool
	// ItemURLField: item property sent as a bare URL when the action takes URL strings (update_security_groups).
	ItemURLField string
}

// FilterParam describes a query parameter for filtering
type FilterParam struct {
	Name        string
	Type        string // String, Int64, Bool, Float64
	Description string
	Enum        []string // Allowed values for enum filters
}

// Clone creates a deep copy of FilterParam
func (p FilterParam) Clone() FilterParam {
	clone := p
	if p.Enum != nil {
		clone.Enum = make([]string, len(p.Enum))
		copy(clone.Enum, p.Enum)
	}
	return clone
}

// Clone creates a deep copy of FieldInfo
func (f FieldInfo) Clone() FieldInfo {
	clone := f
	if f.Enum != nil {
		clone.Enum = make([]string, len(f.Enum))
		copy(clone.Enum, f.Enum)
	}
	if f.ItemSchema != nil {
		clonedItem := f.ItemSchema.Clone()
		clone.ItemSchema = &clonedItem
	}
	if f.Properties != nil {
		clone.Properties = make([]FieldInfo, len(f.Properties))
		for i, prop := range f.Properties {
			clone.Properties[i] = prop.Clone()
		}
	}
	return clone
}
