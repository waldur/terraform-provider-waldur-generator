package generator

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"text/template"

	"github.com/waldur/terraform-provider-waldur-generator/internal/generator/common"
)

// renderDefine renders a single named template from the embedded FS, using the
// same file set the corresponding plugin builder passes to RenderTemplate.
func renderDefine(t *testing.T, define string, files []string, data *common.ResourceData) string {
	t.Helper()
	tmpl, err := template.New("resource.go.tmpl").Funcs(GetFuncMap()).ParseFS(templates, files...)
	if err != nil {
		t.Fatalf("parsing templates: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, define, data); err != nil {
		t.Fatalf("executing %q: %v", define, err)
	}
	return buf.String()
}

func standardFiles(extra string) []string {
	return []string{"templates/shared/*.tmpl", "components/resource/resource.go.tmpl", extra}
}

// block is a brace-balanced region of rendered Go source.
type block struct {
	Body string
	End  int
}

// blocksAfter returns every brace-balanced block opened by one of the given
// headers at or after `from`, in source order.
func blocksAfter(src string, from int, headers ...string) []block {
	var out []block
	for i := from; i < len(src); i++ {
		matched := false
		for _, h := range headers {
			if strings.HasPrefix(src[i:], h) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		depth, start := 0, -1
		for j := i; j < len(src); j++ {
			switch src[j] {
			case '{':
				if depth == 0 {
					start = j
				}
				depth++
			case '}':
				depth--
				if depth == 0 && start >= 0 {
					out = append(out, block{Body: src[start : j+1], End: j + 1})
					i = j
					goto next
				}
			}
		}
	next:
	}
	return out
}

// remoteObjectExistsFrom returns the offset at which the remote object is known
// to exist: past the create call and past the create call's own error check.
// Everything after that point runs with an object already created remotely.
func remoteObjectExistsFrom(t *testing.T, body, createCall string) int {
	t.Helper()
	created := strings.Index(body, createCall)
	if created < 0 {
		t.Fatalf("create call %q not found in rendered body:\n%s", createCall, body)
	}
	own := blocksAfter(body, created+len(createCall), "if err != nil {")
	if len(own) == 0 {
		t.Fatalf("create call %q has no error check", createCall)
	}
	return own[0].End
}

// A resource whose remote object was created but whose completion wait or
// follow-up read failed must still be written to state. Returning an error
// diagnostic without State.Set makes the framework drop the resource, orphaning
// the created object: it exists remotely, Terraform stops tracking it, and the
// next apply creates a duplicate. For marketplace orders that is a duplicate
// billable order per retry.
func TestCreate_PersistsStateOnPostCreateFailure(t *testing.T) {
	tests := []struct {
		name       string
		data       *common.ResourceData
		files      []string
		createCall string
	}{
		{
			name: "standard resource",
			data: &common.ResourceData{
				Name:     "openstack_network",
				APIPaths: map[string]string{"Create": "/api/openstack-networks/"},
			},
			files:      standardFiles("plugins/standard/resource.tmpl"),
			createCall: "r.client.Create(ctx",
		},
		{
			// marketplace_order takes a dedicated branch in the standard plugin
			// that waits on the order rather than on the resource.
			name: "marketplace_order",
			data: &common.ResourceData{
				Name:     "marketplace_order",
				APIPaths: map[string]string{"Create": "/api/marketplace-orders/"},
			},
			files:      standardFiles("plugins/standard/resource.tmpl"),
			createCall: "r.client.Create(ctx",
		},
		{
			name: "order plugin",
			data: &common.ResourceData{
				Name:     "openstack_tenant",
				Plugin:   "order",
				IsOrder:  true,
				APIPaths: map[string]string{"Create": "/api/openstack-tenants/"},
			},
			files:      standardFiles("plugins/order/resource.tmpl"),
			createCall: "r.client.CreateOrder(ctx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := renderDefine(t, "resource_create", tt.files, tt.data)
			after := remoteObjectExistsFrom(t, body, tt.createCall)

			blocks := blocksAfter(body, after, "if err != nil {", "} else {")
			checked := 0
			for _, b := range blocks {
				if !strings.Contains(b.Body, "resp.Diagnostics.AddError(") || !strings.Contains(b.Body, "return") {
					continue
				}
				checked++
				if !strings.Contains(b.Body, "resp.State.Set(ctx, &data)") {
					t.Errorf("error path after create returns without persisting state:\n%s", b.Body)
				}
			}
			if checked == 0 {
				t.Fatal("no post-create error paths found; the test is not exercising anything")
			}
			t.Logf("verified %d post-create error paths", checked)
		})
	}
}

// The pre-create failure path must NOT set state: nothing exists remotely yet,
// so writing state there would invent a resource.
func TestCreate_DoesNotPersistStateBeforeRemoteCreate(t *testing.T) {
	data := &common.ResourceData{
		Name:     "openstack_network",
		APIPaths: map[string]string{"Create": "/api/openstack-networks/"},
	}
	body := renderDefine(t, "resource_create", standardFiles("plugins/standard/resource.tmpl"), data)

	created := strings.Index(body, "r.client.Create(ctx")
	if created < 0 {
		t.Fatal("create call not found")
	}
	if strings.Contains(body[:created], "resp.State.Set(ctx, &data)") {
		t.Error("state is written before the remote object is created")
	}

	// The create call's own error check runs when the remote create failed, so
	// there is nothing to track; writing state there would invent a resource.
	own := blocksAfter(body, created+len("r.client.Create(ctx"), "if err != nil {")
	if len(own) == 0 {
		t.Fatal("create call has no error check")
	}
	if strings.Contains(own[0].Body, "resp.State.Set(ctx, &data)") {
		t.Errorf("the failed-create path writes state:\n%s", own[0].Body)
	}
}

// A zero-valued timeouts.Value carries no attribute types, so it converts to
// tftypes.Object[] while the schema declares an object with create/update/delete.
// Import builds a fresh model and writes it straight to state, so without an
// explicit initialisation it fails the framework type check with a Value
// Conversion Error.
func TestImport_InitialisesTimeouts(t *testing.T) {
	for _, tt := range []struct {
		name  string
		data  *common.ResourceData
		files []string
	}{
		{
			name: "standard",
			data: &common.ResourceData{
				Name:     "openstack_network",
				APIPaths: map[string]string{"Create": "/api/openstack-networks/"},
			},
			files: standardFiles("plugins/standard/resource.tmpl"),
		},
		{
			name: "order plugin",
			data: &common.ResourceData{
				Name:     "openstack_tenant",
				Plugin:   "order",
				IsOrder:  true,
				APIPaths: map[string]string{"Create": "/api/openstack-tenants/"},
			},
			files: standardFiles("plugins/order/resource.tmpl"),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := renderDefine(t, "resource_import", tt.files, tt.data)

			set := strings.Index(body, "resp.State.Set(ctx, &data)")
			if set < 0 {
				t.Fatalf("import does not write state:\n%s", body)
			}
			init := strings.Index(body, "data.Timeouts = timeouts.Value{")
			if init < 0 {
				t.Fatalf("import does not initialise Timeouts:\n%s", body)
			}
			if init > set {
				t.Error("Timeouts is initialised after the state write, so the write still fails")
			}
		})
	}
}

// The null object's attribute types have to match the schema's timeouts block.
// If the block ever gains or drops an option, a stale null_timeouts produces the
// same Value Conversion Error it was added to prevent.
func TestNullTimeouts_MatchesSchemaBlock(t *testing.T) {
	data := &common.ResourceData{
		Name:     "openstack_network",
		APIPaths: map[string]string{"Create": "/api/openstack-networks/"},
	}
	rendered := renderDefine(t, "null_timeouts", standardFiles("plugins/standard/resource.tmpl"), data)

	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(create|update|delete)":\s*types\.StringType`).FindAllStringSubmatch(rendered, -1) {
		keys[m[1]] = true
	}

	schemaTmpl, err := templates.ReadFile("components/resource/resource.go.tmpl")
	if err != nil {
		t.Fatalf("reading resource template: %v", err)
	}
	block := regexp.MustCompile(`timeouts\.Block\(ctx, timeouts\.Opts\{([^}]*)\}`).FindSubmatch(schemaTmpl)
	if block == nil {
		t.Fatal("timeouts.Block not found in the resource schema template")
	}
	opts := map[string]bool{}
	for _, m := range regexp.MustCompile(`(Create|Update|Delete):\s*true`).FindAllSubmatch(block[1], -1) {
		opts[strings.ToLower(string(m[1]))] = true
	}

	if len(opts) == 0 {
		t.Fatal("no enabled timeouts options parsed; the test is not exercising anything")
	}
	for opt := range opts {
		if !keys[opt] {
			t.Errorf("schema enables the %q timeout but null_timeouts omits it", opt)
		}
	}
	for key := range keys {
		if !opts[key] {
			t.Errorf("null_timeouts declares %q but the schema block does not enable it", key)
		}
	}
}

func orderPluginData() *common.ResourceData {
	return &common.ResourceData{
		Name:     "openstack_instance",
		Plugin:   "order",
		IsOrder:  true,
		APIPaths: map[string]string{"Create": "/api/openstack-instances/"},
		ModelFields: []common.FieldInfo{
			{Name: "marketplace_resource_uuid", Type: "string", GoType: "types.String"},
		},
	}
}

// When Create stops waiting for its order (create timeout), the half-created
// resource is written to state without a resource UUID. The order UUID has to go
// with it, or the next refresh cannot find the resource Waldur creates later: it
// drops the entry and the next apply orders a duplicate.
func TestOrderCreate_RecordsPendingOrderWhenWaitFails(t *testing.T) {
	body := renderDefine(t, "resource_create", standardFiles("plugins/order/resource.tmpl"), orderPluginData())

	wait := strings.Index(body, "common.WaitForOrder(")
	if wait < 0 {
		t.Fatalf("order wait not found:\n%s", body)
	}
	own := blocksAfter(body, wait, "if err != nil {")
	if len(own) == 0 {
		t.Fatal("order wait has no error check")
	}
	b := own[0].Body
	record := strings.Index(b, "resp.Private.SetKey(ctx, common.PendingOrderKey, common.EncodePendingOrder(*orderRes.Uuid))")
	if record < 0 {
		t.Fatalf("failed order wait does not record the order:\n%s", b)
	}
	set := strings.Index(b, "resp.State.Set(ctx, &data)")
	if set < 0 || set < record {
		t.Errorf("failed order wait must record the order and persist state:\n%s", b)
	}
	if nulls := strings.Index(b, "common.NullUnknownValues(&resp.State)"); nulls < set {
		t.Errorf("unknown values must be nulled after the state is written:\n%s", b)
	}

	// The wait running out is a warning, so the entry is not tainted.
	timeout := blocksAfter(b, 0, "if common.IsWaitTimeout(err) {")
	if len(timeout) != 1 {
		t.Fatalf("no timeout branch in the failed order wait:\n%s", b)
	}
	tb := timeout[0].Body
	if !strings.Contains(tb, "resp.Diagnostics.AddWarning(") || !strings.Contains(tb, "*orderRes.Uuid") || !strings.Contains(tb, "return") {
		t.Errorf("timeout branch must warn, name the order and return:\n%s", tb)
	}
	if strings.Contains(tb, "AddError(") {
		t.Errorf("timeout branch must not report an error:\n%s", tb)
	}

	// Anything else (an erred, rejected or canceled order, an API error) stays an
	// error, so the entry is tainted.
	rest := b[strings.Index(b, tb)+len(tb):]
	if !strings.Contains(rest, `resp.Diagnostics.AddError("Order Failed", fmt.Sprintf("Order %s: %s", *orderRes.Uuid, err))`) {
		t.Errorf("a failed order must still be an error:\n%s", b)
	}
}

// Read must look the pending order up before it reads the resource by UUID: the
// UUID is empty until the order is done, and reading "" ends in RemoveResource.
func TestOrderRead_ResolvesPendingOrderBeforeReading(t *testing.T) {
	body := renderDefine(t, "resource_read", standardFiles("plugins/order/resource.tmpl"), orderPluginData())

	lookup := strings.Index(body, "req.Private.GetKey(ctx, common.PendingOrderKey)")
	get := strings.Index(body, "r.client.Get(ctx, data.UUID.ValueString())")
	if lookup < 0 || get < 0 || lookup > get {
		t.Fatalf("pending order must be resolved before the resource read:\n%s", body)
	}
	pending := body[lookup:get]
	for _, want := range []string{
		`case state == "done":`,
		"data.UUID = types.StringValue(uuid)",
		"case common.IsOrderFailed(state):",
		"resp.State.RemoveResource(ctx)",
		"resp.Diagnostics.AddWarning(",
	} {
		if !strings.Contains(pending, want) {
			t.Errorf("pending-order branch lacks %q:\n%s", want, pending)
		}
	}
	// While the order runs, the prior state must be kept as is.
	if strings.Contains(pending, "resp.State.Set(") {
		t.Errorf("pending-order branch rewrites state:\n%s", pending)
	}
}

// Destroying a half-created resource must terminate what the order created, not
// post a termination for an empty UUID.
func TestOrderDelete_ResolvesPendingOrderBeforeTerminating(t *testing.T) {
	body := renderDefine(t, "resource_delete", standardFiles("plugins/order/resource.tmpl"), orderPluginData())

	lookup := strings.Index(body, "req.Private.GetKey(ctx, common.PendingOrderKey)")
	terminate := strings.Index(body, "r.client.Terminate(ctx")
	if lookup < 0 || terminate < 0 || lookup > terminate {
		t.Fatalf("pending order must be resolved before terminating:\n%s", body)
	}
	if !strings.Contains(body[lookup:terminate], "data.MarketplaceResourceUuid = types.StringPointerValue(order.MarketplaceResourceUuid)") {
		t.Errorf("marketplace resource UUID is not taken from the order:\n%s", body[lookup:terminate])
	}
}

// A string Waldur trims keeps the configured value, its stored_<name> copy gets
// what Waldur stored, and the copy is not decoded from a JSON key of its own.
func TestTrimmedByAPI_Mapping(t *testing.T) {
	userData := common.FieldInfo{Name: "user_data", Type: "string", GoType: "types.String", TrimmedByAPI: true}
	common.CalculateSDKType(&userData)
	fields := append([]common.FieldInfo{userData}, common.StoredFields([]common.FieldInfo{userData})...)
	data := &common.ResourceData{Name: "openstack_instance", ResponseFields: fields}

	mapper := renderDefine(t, "mapResponseToModel", standardFiles("plugins/order/resource.tmpl"), data)
	for _, want := range []string{
		"model.UserData = common.KeepUntrimmed(model.UserData, apiResp.UserData)",
		"model.StoredUserData = common.StringPointerValue(apiResp.UserData)",
	} {
		if !strings.Contains(mapper, want) {
			t.Errorf("mapper lacks %q:\n%s", want, mapper)
		}
	}

	tmpl, err := template.New("sdk").Funcs(GetFuncMap()).ParseFS(templates, "templates/shared/*.tmpl")
	if err != nil {
		t.Fatalf("parsing templates: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "sdkResponseStructFields", map[string]interface{}{"Fields": fields, "Prefix": "OpenstackInstance", "Package": "instance"}); err != nil {
		t.Fatalf("rendering response struct: %v", err)
	}
	if !strings.Contains(buf.String(), `json:"user_data`) || strings.Contains(buf.String(), "stored_user_data") {
		t.Errorf("response struct must decode user_data and nothing for stored_user_data:\n%s", buf.String())
	}
}

// Update on a resource whose creation order still runs has no UUID to work with;
// reading "" back would 404 and drop the entry, so the next apply orders a
// duplicate. It must stop before touching the API.
func TestOrderUpdate_RefusesWithoutResourceUUID(t *testing.T) {
	body := renderDefine(t, "resource_update", standardFiles("plugins/order/resource.tmpl"), orderPluginData())

	guard := strings.Index(body, `if state.UUID.IsNull() || state.UUID.ValueString() == "" {`)
	if guard < 0 {
		t.Fatalf("update has no guard for a missing resource UUID:\n%s", body)
	}
	for _, call := range []string{"r.client.Update(ctx", "r.client.Get(ctx"} {
		if i := strings.Index(body, call); i >= 0 && i < guard {
			t.Errorf("%s runs before the missing-UUID guard", call)
		}
	}
	if b := blocksAfter(body, guard, "if state.UUID.IsNull()"); len(b) == 0 || !strings.Contains(b[0].Body, "AddError(") {
		t.Errorf("missing-UUID guard must report an error")
	}
}

// A trimmed_by_api field that forces replacement must only do so when it changes
// beyond its surrounding whitespace; other force-new fields keep RequiresReplace.
func TestTrimmedByAPI_ReplacesOnlyOnRealChange(t *testing.T) {
	render := func(f common.FieldInfo) string {
		common.CalculateSDKType(&f)
		return renderField(t, f)
	}
	trimmed := render(common.FieldInfo{Name: "user_data", Type: "string", GoType: "types.String", ForceNew: true, TrimmedByAPI: true})
	if !strings.Contains(trimmed, "common.RequiresReplaceIfTrimmedDiffers()") || strings.Contains(trimmed, "RequiresReplace(),") {
		t.Errorf("trimmed force-new field must use RequiresReplaceIfTrimmedDiffers:\n%s", trimmed)
	}
	plain := render(common.FieldInfo{Name: "name", Type: "string", GoType: "types.String", ForceNew: true})
	if !strings.Contains(plain, "stringplanmodifier.RequiresReplace(),") || strings.Contains(plain, "RequiresReplaceIfTrimmedDiffers") {
		t.Errorf("plain force-new field must keep RequiresReplace:\n%s", plain)
	}
}

// renderField renders the plan modifiers of one field.
func renderField(t *testing.T, f common.FieldInfo) string {
	t.Helper()
	tmpl, err := template.New("schema").Funcs(GetFuncMap()).ParseFS(templates, "templates/shared/*.tmpl")
	if err != nil {
		t.Fatalf("parsing templates: %v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "plan_modifier_list", f); err != nil {
		t.Fatalf("rendering plan modifiers: %v", err)
	}
	return buf.String()
}

// A destroy whose termination wait ran out must remember the order, and the next
// destroy must resume it rather than post a second termination, which Waldur
// refuses (409/400) while the first is open.
func TestOrderDelete_ResumesTerminationOrder(t *testing.T) {
	body := renderDefine(t, "resource_delete", standardFiles("plugins/order/resource.tmpl"), orderPluginData())

	lookup := strings.Index(body, "req.Private.GetKey(ctx, common.TerminationOrderKey)")
	terminate := strings.Index(body, "r.client.Terminate(ctx")
	if lookup < 0 || terminate < 0 || lookup > terminate {
		t.Fatalf("stored termination order must be looked up before terminating:\n%s", body)
	}
	resume := body[lookup:terminate]
	for _, want := range []string{
		`if state == "done" {`,
		"if !common.IsOrderFailed(state) {",
		"orderUUID = previousUUID",
	} {
		if !strings.Contains(resume, want) {
			t.Errorf("resume branch lacks %q:\n%s", want, resume)
		}
	}
	guard := blocksAfter(body, lookup, `if orderUUID == "" {`)
	if len(guard) == 0 || !strings.Contains(guard[0].Body, "r.client.Terminate(ctx") {
		t.Fatalf("termination must only be submitted when no open order is resumed:\n%s", body)
	}

	wait := strings.Index(body, "common.WaitForOrder(")
	own := blocksAfter(body, wait, "if err != nil {")
	if wait < 0 || len(own) == 0 {
		t.Fatalf("termination wait has no error check:\n%s", body)
	}
	timeout := blocksAfter(own[0].Body, 0, "if common.IsWaitTimeout(err) {")
	if len(timeout) != 1 || !strings.Contains(timeout[0].Body, "resp.Private.SetKey(ctx, common.TerminationOrderKey, common.EncodePendingOrder(orderUUID))") {
		t.Errorf("a timed-out termination wait must store the order:\n%s", own[0].Body)
	}
	if !strings.Contains(own[0].Body, `resp.Diagnostics.AddError("Termination Order Failed"`) {
		t.Errorf("a failed termination wait must stay an error:\n%s", own[0].Body)
	}
}

// An erred creation order leaves its marketplace resource in Waldur (state
// Erred), so dropping the entry must not be silent: Read and Delete warn with
// the order and its error message. Rejected and canceled orders stay silent.
func TestOrderReadDelete_WarnOnErredCreationOrder(t *testing.T) {
	for _, define := range []string{"resource_read", "resource_delete"} {
		t.Run(define, func(t *testing.T) {
			body := renderDefine(t, define, standardFiles("plugins/order/resource.tmpl"), orderPluginData())
			failed := strings.Index(body, "common.IsOrderFailed(state)")
			if failed < 0 {
				t.Fatalf("no failed-order branch:\n%s", body)
			}
			erred := blocksAfter(body, failed, `if state == "erred" {`)
			if len(erred) == 0 || !strings.Contains(erred[0].Body, `resp.Diagnostics.AddWarning("Creation Order Erred", common.ErredOrderDetail(orderUUID, order)`) {
				t.Fatalf("erred creation order must be reported with a warning:\n%s", body[failed:])
			}
			if define == "resource_read" {
				if remove := strings.Index(body[erred[0].End:], "resp.State.RemoveResource(ctx)"); remove < 0 {
					t.Errorf("the entry must still be dropped after the warning")
				}
			}
			if strings.Contains(body, "Nothing was created") {
				t.Errorf("an erred order may have created something")
			}
		})
	}
}
