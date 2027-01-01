# Rules for coding agents working in this repository

## API types

The hub's kinds live in `apis/<group>/v1alpha1`, an add-on's in
`pkg/addons/<name>/apis/v1alpha1`. Every type that embeds `metav1.TypeMeta`
is one of the two shapes below. Do not invent a third.

### Stored kinds: `Kind` and `KindList`

A kind that kcp stores, or that a virtual workspace serves as objects, is
always a pair.

```go
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type Connection struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ConnectionSpec   `json:"spec"`
	Status ConnectionStatus `json:"status,omitempty"`
}

// ConnectionList is the standard k8s list wrapper.
//
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Connection `json:"items"`
}
```

- The list is named `<Kind>List`, and its `Items` is `[]<Kind>`, tagged
  `json:"items"`. It has no other field.
- `Spec` is `<Kind>Spec` and `Status` is `<Kind>Status`. Nothing else sits
  beside them at the top level.
- Both types carry
  `+k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object`.
  `+kubebuilder:object:root=true` is not used in this repository.
- Both are registered with `AddKnownTypes`, in the package's
  `groupversion_info.go` or the file's own `init`.
- A kind's name is a singular noun, and never ends in `Request`, `Response`
  or `List`: those suffixes mean the shapes below. `Request` and
  `AddonRequest` in `apis/extensions` and `PullRequest` in the code add-on
  predate this rule and are stored kinds; do not add another.

### Verb bodies: `<Verb>Request` and `<Verb>Response`

A verb (`<resource>/<verb>` in an add-on's APIExport) stores nothing. Its
types describe what goes over the wire, one type per direction.

```go
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +kubebuilder:storageversion
// +kubebuilder:resource:path=branch-list,scope=Cluster
type BranchListRequest struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Input runtime.RawExtension `json:"input,omitempty"`
}

type BranchListResponse struct {
	Result runtime.RawExtension `json:"result,omitempty"`
}
```

- The verb's name is kebab-case, and the types are its PascalCase plus the
  suffix: `mint-clone-token` is `MintCloneTokenRequest` and
  `MintCloneTokenResponse`. `pkg/addons/sdk/install` derives the same kind
  for SDK add-ons, so a name that breaks this breaks the match between the
  two.
- A verb that only lists a collection is named `<kind>-list`: `branch-list`,
  `session-list`, `file-list`, giving `<Kind>ListRequest` and
  `<Kind>ListResponse`. Never a bare plural (`branches`) and never
  `list-<kind>`. A verb that also takes other methods, reads one item by a
  path below it, or streams is not a list verb and keeps a noun of its own
  (`deliveries`, `attachments`, `events`).
- `<Verb>Request` is the kind the verb's APIResourceSchema is generated from
  (`+kubebuilder:resource:path=<verb>`), so it embeds `TypeMeta` and
  `ObjectMeta` and is registered. It holds only what the caller sends.
- `<Verb>Response` is a plain struct that holds only what the add-on answers.
  It is not a kind, has no schema and is not registered.
- Never put the request and the response in one type, and never give a verb a
  `Kind`/`KindList` pair. The generated schema still names a
  `<Verb>RequestList` as `listKind`: that is controller-gen's default and
  names no Go type.
- A new verb needs its entry in the add-on's `assets/kcp/apiexport.yaml`, its
  route in the add-on's verb table and its caller in the console in the same
  change. Renaming a verb is a change of the wire: sweep `portal/`,
  `pkg/addons/*/portal`, `pkg/addons/sdk`, the MCP servers, `pkg/hub/kcp`
  (token grants), `test/e2e`, the READMEs and the `providers` repository.

### Generated files

`zz_generated.deepcopy.go`, `config/`, `pkg/addons/*/assets/kcp/apiresourceschema-*.yaml`
and the `schema:` names in each `apiexport.yaml` are written by `make codegen`
after the Go types change, never by hand. A renamed verb leaves its old
`apiresourceschema-<verb>.<group>.yaml` behind: delete it.
