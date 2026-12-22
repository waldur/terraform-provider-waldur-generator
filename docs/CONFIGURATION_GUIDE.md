# Configuration Guide: Waldur Terraform Provider Generator

The generator is controlled by a `config.yaml` file. This guide explains every available configuration option to help you tune the generated provider.

## Global Generator Settings

```yaml
generator:
  openapi_schema: "waldur_api.yaml"  # Path to the OpenAPI spec
  output_dir: "output"               # Where to generate code
  provider_name: "waldur"            # Name of the provider
  
  # Fields to exclude globally from all resources and data sources
  excluded_fields:
    - "created"
    - "modified"
    
  # Fields to force as types.Set instead of types.List (globally)
  set_fields:
    - "tags"
```

## Resource Configuration

Resources are defined in the `resources` list.

### 1. Basic Resource

```yaml
- name: "structure_project"
  base_operation_id: "projects"
```

Uses convention-based lookup for `projects_list`, `projects_create`, etc.

### 2. Custom Operations

If your resource doesn't follow the `{base}_{op}` naming convention:

```yaml
- name: "openstack_security_group"
  base_operation_id: "openstack_security_groups"
  create_operation:
    operation_id: "openstack_tenants_create_security_group"
    path_params:
      uuid: "tenant"  # Maps the resource ID or a field to a path param
```

### 3. Plugins

Plugins switch the internal logic of the resource.

* **`order`**: For Waldur Marketplace resources.

    ```yaml
    - name: "openstack_instance"
      plugin: order
      offering_type: OpenStack.Instance
    ```

* **`link`**: For relationship resources (join tables).

    ```yaml
    - name: "openstack_volume_attachment"
      link_op: "openstack_volumes_attach"
      unlink_op: "openstack_volumes_detach"
    ```

### 4. Specialized Update Actions

If a resource has "Action" endpoints (POST to a sub-resource) that should be mapped to Terraform fields:

```yaml
update_actions:
  update_limits:
    operation: "marketplace_resources_update_limits"
    param: "limits"            # The Terraform attribute; changing it calls the action
  extend:
    operation: "openstack_volumes_extend"
    param: "size"
    request_param: "disk_size" # The request body key, when the API names it differently (defaults to param)
```

Generation fails if the request key is not a property of the operation's request body.

### 5. Standalone Actions

Custom POST operations that don't map to fields (exposed as `terraform apply` triggers or just handled internally):

```yaml
actions:
  - "start"
  - "stop"
  - "pull"
```

### 6. Fine-grained Field Overrides

You can override specific attribute properties:

```yaml
set_fields:
  rules.ethertype:
    computed: true
    unknown_if_null: true # Forces (Unknown) if API returns null, preventing drift
```

When the API stores a top-level string with its surrounding whitespace removed
(a DRF `CharField` trims by default), mark it `trimmed_by_api`. The attribute
then keeps the configured value when it differs from the stored one only by that
whitespace, instead of failing apply with "Provider produced inconsistent result",
and a read-only `stored_<name>` attribute holds what the API stored:

```yaml
set_fields:
  user_data:
    trimmed_by_api: true
```

`sensitive: true` marks an attribute sensitive, so Terraform redacts it in plan
and state output; a `stored_<name>` copy is as sensitive as its source.

To keep a globally excluded field on one resource, list it under `included_fields`:

```yaml
- name: "structure_customer"
  base_operation_id: "customers"
  included_fields:
    - "latitude"   # excluded globally, settable on customers
```

### 7. Termination Attributes

For resources that require extra parameters during deletion:

```yaml
termination_attributes:
  - name: delete_volumes
    type: boolean
```

## Data Source Configuration

Data sources are simpler and usually only require the `base_operation_id`.

```yaml
data_sources:
  - name: "openstack_flavor"
    base_operation_id: "openstack_flavors"
```

The data source looks one object up, by `id` or by `filters`, and fails unless exactly one matches.
Its `filters` are the list operation's query parameters. A multiple-choice parameter (an array of
scalars, such as `?state=OK&state=Erred`) is offered as a single-valued filter of the item type.

### Plural Data Source

Set `plural_name` to also generate a data source that returns every match of its filters, across
all pages, as a list under `items`:

```yaml
data_sources:
  - name: "marketplace_resource_api_key"
    base_operation_id: "marketplace_resource_api_keys"
    plural_name: "marketplace_resource_api_keys"
```

```hcl
data "waldur_marketplace_resource_api_keys" "s3" {
  filters = {
    resource_uuid = waldur_marketplace_order.s3.marketplace_resource_uuid
    state         = "OK"
  }
}
```

## Ephemeral Resource Configuration

An ephemeral resource (Terraform 1.10+) calls one operation every time Terraform opens it, and its
result is never written to the plan or the state. Use it for an operation that reveals a secret.

```yaml
ephemeral_resources:
  - name: "marketplace_resource_api_key"                # Terraform type, without the provider prefix
    operation_id: "marketplace_resource_api_keys_reveal"
    path_params:
      uuid: "id"                                        # path parameter -> required argument
    sensitive_fields:
      - "api_key"                                       # response attributes Terraform redacts
```

* The operation is a GET or a POST without a request body. Its response becomes computed attributes.
* Every path parameter must be bound to an argument, and every binding must name a path parameter.
  Binding to `id` uses the object's UUID attribute; any other argument must not be a response attribute.
* An ephemeral resource has its own namespace in Terraform, so it may share its name with a data
  source. It is generated into a package of its own (`services/<service>/<name>_ephemeral`).

## Tips for Best Results

1. **Iterative Generation**: Start with a minimal config, run the generator, check the `output/`, and then add overrides as needed.
2. **Use `excluded_fields`**: Always exclude metadata fields like `created`/`modified` to avoid noisy Terraform diffs.
3. **Check `unknown_if_null`**: If Terraform keeps showing a diff for a field even when it hasn't changed, it might be because the API returns `null` but Terraform expects an empty value. Use `unknown_if_null` to resolve this.
