package resource

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/waldur/terraform-provider-waldur-generator/internal/config"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/common"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins/identity_bridge"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins/link"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins/order"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins/scoped_permission"
	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/plugins/standard"
	"github.com/waldur/terraform-provider-waldur-generator/internal/openapi"
)

// GenerateImplementation generates a resource file
func GenerateImplementation(cfg *config.Config, renderer common.Renderer, rd *common.ResourceData) error {
	return renderer.RenderTemplate(
		"resource.go.tmpl",
		rd.TemplateFiles,
		rd,
		filepath.Join(cfg.Generator.OutputDir, "services", rd.Service, rd.CleanName),
		"resource.go",
	)
}

// PrepareData extracts fields and info for a resource
func PrepareData(cfg *config.Config, parser *openapi.Parser, resource *config.Resource, hasDataSource func(string) bool, getSchemaConfig func() common.SchemaConfig) (*common.ResourceData, error) {
	ops := resource.OperationIDs()

	// 0. Construct SchemaConfig
	schemaCfg := getSchemaConfig()
	if schemaCfg.FieldOverrides == nil {
		schemaCfg.FieldOverrides = make(map[string]config.FieldConfig)
	}
	for k, v := range resource.SetFields {
		schemaCfg.FieldOverrides[k] = v
	}
	if schemaCfg.ExcludedFields == nil {
		schemaCfg.ExcludedFields = make(map[string]bool)
	}
	for _, f := range resource.ExcludedFields {
		schemaCfg.ExcludedFields[f] = true
	}
	for _, f := range resource.IncludedFields {
		delete(schemaCfg.ExcludedFields, f)
	}

	// 1. Choose builder
	var builder plugins.ResourceBuilder
	base := plugins.BaseBuilder{Parser: parser, Resource: resource, Ops: ops, SchemaConfig: schemaCfg}
	if resource.Plugin == "order" {
		builder = &order.OrderBuilder{BaseBuilder: base}
	} else if resource.Plugin == "identity_bridge" {
		builder = &identity_bridge.IdentityBridgeBuilder{BaseBuilder: base}
	} else if resource.Plugin == "scoped_permission" {
		builder = &scoped_permission.ScopedPermissionBuilder{BaseBuilder: base}
	} else if resource.Plugin == "link" || resource.LinkOp != "" {
		builder = &link.LinkBuilder{BaseBuilder: base}
	} else {
		builder = &standard.StandardBuilder{BaseBuilder: base}
	}

	// 2. Build Paths and Fields
	apiPaths := builder.GetAPIPaths()

	createFields, err := builder.BuildCreateFields()
	if err != nil {
		return nil, err
	}
	updateFields, err := builder.BuildUpdateFields()
	if err != nil {
		return nil, err
	}
	responseFields, err := builder.BuildResponseFields()
	if err != nil {
		return nil, err
	}

	// 3. Common Enriched Logic (Actions, Filters, etc.)
	// Resolve update action paths from OpenAPI schema
	var updateActions []common.UpdateAction
	actionNames := make([]string, 0, len(resource.UpdateActions))
	for name := range resource.UpdateActions {
		actionNames = append(actionNames, name)
	}
	sort.Strings(actionNames)

	for _, actionName := range actionNames {
		actionConfig := resource.UpdateActions[actionName]
		action := common.UpdateAction{
			Name:         actionName,
			Operation:    actionConfig.Operation,
			Param:        actionConfig.Param,
			RequestParam: actionConfig.RequestParam,
		}
		if action.RequestParam == "" {
			action.RequestParam = action.Param
		}
		if _, actionPath, _, err := parser.GetOperation(actionConfig.Operation); err == nil {
			action.Path = actionPath
		}
		if reqSchema, err := parser.GetOperationRequestSchema(actionConfig.Operation); err == nil {
			if reqSchema.Value != nil && reqSchema.Value.Type != nil {
				action.BodyIsArray = (*reqSchema.Value.Type)[0] == "array"
				if p := reqSchema.Value.Properties[action.Param]; p != nil && p.Value != nil && p.Value.Items != nil && p.Value.Items.Value != nil && p.Value.Items.Value.Format == "uri" {
					// Send the create item's only URI property, e.g. security_groups[].url.
					for _, f := range createFields {
						if f.Name != action.Param || f.ItemSchema == nil {
							continue
						}
						var uriProps []string
						for _, prop := range f.ItemSchema.Properties {
							if prop.Format == "uri" {
								uriProps = append(uriProps, prop.Name)
							}
						}
						if len(uriProps) == 1 {
							action.ItemURLField = uriProps[0]
						}
					}
				}
			}
			if err := checkActionRequestKey(resource.Name, action, reqSchema.Value); err != nil {
				return nil, err
			}
		}
		updateActions = append(updateActions, action)
	}

	// Resolve standalone actions
	var standaloneActions []common.UpdateAction
	for _, actionName := range resource.Actions {
		operationID := fmt.Sprintf("%s_%s", resource.BaseOperationID, actionName)
		action := common.UpdateAction{
			Name:      actionName,
			Operation: operationID,
		}
		if _, actionPath, _, err := parser.GetOperation(operationID); err == nil {
			action.Path = actionPath
		}
		standaloneActions = append(standaloneActions, action)
	}

	// Extract filter parameters
	var filterParams []common.FilterParam
	if op, _, _, err := parser.GetOperation(ops.List); err == nil {
		filterParams = common.ExtractFilterParams(op, common.Humanize(resource.Name))
	}

	// 4. Merge Fields for Model
	modelFields, err := builder.BuildModelFields(createFields, responseFields)
	if err != nil {
		return nil, err
	}

	// 5. Special Overrides (Marketplace Attributes, Path Params)
	if resource.Name == "marketplace_order" {
		// The response schema leaves attributes unconstrained
		// (additionalProperties: true) and real orders carry numbers, booleans and
		// lists in there. Flattening the field to map(string) below is what we want
		// for the Terraform schema and the create request, but the merged
		// definition is copied back onto responseFields further down, which would
		// otherwise leave the SDK decoding those values into map[string]string and
		// failing outright. Remember that the response has to decode leniently.
		lenientAttributes := false
		for i := range responseFields {
			if responseFields[i].Name == "attributes" && common.IsAnyMap(responseFields[i]) {
				lenientAttributes = true
			}
		}

		for i := range modelFields {
			if modelFields[i].Name == "attributes" {
				modelFields[i].GoType = common.TFTypeMap
				modelFields[i].ItemType = common.OpenAPITypeString
				modelFields[i].Type = common.OpenAPITypeObject
				modelFields[i].Properties = nil
				common.CalculateSDKType(&modelFields[i])
				modelFields[i].LenientStringMap = lenientAttributes
			}
		}
		for i := range createFields {
			if createFields[i].Name == "attributes" {
				createFields[i].GoType = common.TFTypeMap
				createFields[i].ItemType = common.OpenAPITypeString
				createFields[i].Type = common.OpenAPITypeObject
				createFields[i].Properties = nil
				common.CalculateSDKType(&createFields[i])
			}
		}
	}

	if resource.CreateOperation != nil && len(resource.CreateOperation.PathParams) > 0 {
		pathParamSet := make(map[string]bool)
		for _, v := range resource.CreateOperation.PathParams {
			pathParamSet[v] = true
		}
		for i := range modelFields {
			if pathParamSet[modelFields[i].Name] {
				modelFields[i].Required = true
				modelFields[i].ReadOnly = false
				modelFields[i].IsPathParam = true
			}
		}
		// Ensure path params are in createFields as well
		for _, name := range resource.CreateOperation.PathParams {
			found := false
			for _, f := range createFields {
				if f.Name == name {
					found = true
					break
				}
			}
			if !found {
				f := common.FieldInfo{
					Name: name, Type: common.OpenAPITypeString, Description: "Required path parameter", GoType: common.TFTypeString, Required: true, IsPathParam: true,
				}
				common.CalculateSDKType(&f)
				createFields = append(createFields, f)
			}
		}
	}

	// 6. Final Polish (ForceNew, Descriptions, Status)
	validUpdateFields := make(map[string]bool)
	for _, f := range updateFields {
		validUpdateFields[f.Name] = true
	}
	for _, action := range updateActions {
		validUpdateFields[action.Param] = true
	}

	common.FillDescriptions(modelFields, common.Humanize(resource.Name))
	for i := range modelFields {
		if !modelFields[i].ReadOnly && !validUpdateFields[modelFields[i].Name] {
			modelFields[i].ForceNew = true
		}
	}

	common.CalculateSchemaStatusRecursive(modelFields, createFields, responseFields)
	common.PrepareSetElementMatching(modelFields)

	// Update responseFields to use merged field definitions
	modelMap := make(map[string]common.FieldInfo)
	for _, f := range modelFields {
		modelMap[f.Name] = f
	}
	for i := range responseFields {
		if mergedF, ok := modelMap[responseFields[i].Name]; ok {
			responseFields[i] = mergedF
		}
	}

	// A string the API trims gets a read-only stored_<name> beside it.
	storedFields := common.StoredFields(responseFields)
	modelFields = append(modelFields, storedFields...)
	responseFields = append(responseFields, storedFields...)

	// Define a generic sorter
	sortByName := func(a, b common.FieldInfo) int {
		return strings.Compare(a.Name, b.Name)
	}

	slices.SortFunc(createFields, sortByName)
	slices.SortFunc(updateFields, sortByName)
	slices.SortFunc(responseFields, sortByName)
	slices.SortFunc(modelFields, sortByName)

	service, cleanName := common.SplitResourceName(resource.Name)
	skipPolling := true
	for _, f := range responseFields {
		if f.Name == "state" || f.Name == "status" {
			skipPolling = false
			break
		}
	}

	inputFields := make(map[string]bool)
	for _, f := range createFields {
		inputFields[f.Name] = true
	}
	common.ApplySchemaSkipRecursive(schemaCfg, modelFields, inputFields)
	common.ApplySchemaSkipRecursive(schemaCfg, responseFields, inputFields)

	rd := &common.ResourceData{
		Name:                  resource.Name,
		Service:               service,
		CleanName:             cleanName,
		Plugin:                resource.Plugin,
		Operations:            ops,
		APIPaths:              apiPaths,
		CreateFields:          createFields,
		UpdateFields:          updateFields,
		ResponseFields:        responseFields,
		ModelFields:           modelFields,
		IsOrder:               resource.Plugin == "order",
		Source:                resource.Source,
		Target:                resource.Target,
		LinkCheckKey:          resource.LinkCheckKey,
		OfferingType:          resource.OfferingType,
		UpdateActions:         updateActions,
		StandaloneActions:     standaloneActions,
		TerminationAttributes: resource.TerminationAttributes,
		CreateOperation:       resource.CreateOperation,
		CompositeKeys:         resource.CompositeKeys,
		FilterParams:          filterParams,
		SkipPolling:           skipPolling,
		BaseOperationID:       resource.BaseOperationID,
		HasDataSource:         hasDataSource(resource.Name),
		ScopeType:             resource.ScopeType,
		ScopeField:            resource.ScopeField,
	}

	seenHashes := make(map[string]string)
	seenNames := make(map[string]string)
	common.AssignMissingAttrTypeRefs(schemaCfg, rd.ModelFields, "", seenHashes, seenNames)
	common.AssignMissingAttrTypeRefs(schemaCfg, rd.ResponseFields, "", seenHashes, seenNames)
	rd.NestedStructs = common.CollectUniqueStructs(rd.ModelFields)
	rd.TemplateFiles = builder.GetTemplateFiles()

	return rd, nil
}

// GenerateModel creates the shared model file for a resource
func GenerateModel(cfg *config.Config, renderer common.Renderer, res *common.ResourceData) error {
	return renderer.RenderTemplate(
		"model.go.tmpl",
		[]string{"templates/shared/*.tmpl", "components/resource/model.go.tmpl"},
		res,
		filepath.Join(cfg.Generator.OutputDir, "services", res.Service, res.CleanName),
		"model.go",
	)
}

// checkActionRequestKey fails generation when an update action would send its
// value under a key its object request body does not have. The API rejects such
// a request with a 400 that only shows up at apply time.
func checkActionRequestKey(resourceName string, action common.UpdateAction, reqSchema *openapi3.Schema) error {
	if reqSchema == nil || reqSchema.Type == nil || (*reqSchema.Type)[0] != "object" || len(reqSchema.Properties) == 0 {
		return nil
	}
	if _, ok := reqSchema.Properties[action.RequestParam]; ok {
		return nil
	}
	props := make([]string, 0, len(reqSchema.Properties))
	for name := range reqSchema.Properties {
		props = append(props, name)
	}
	sort.Strings(props)
	return fmt.Errorf("resource %s: update action %s sends %q, but %s takes %s; set request_param",
		resourceName, action.Name, action.RequestParam, action.Operation, strings.Join(props, ", "))
}
