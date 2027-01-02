## Using another add-on

An add-on can build on another one, a core add-on (`edges`, `code`,
`infrastructure`, ...) or another add-on of the organization (`addon-...`):
read its kinds and call its verbs, as itself, in the workspaces that bind both.

1. **Declare it once**, in `Uses` in `main.go`. A `Use` names the add-on, its
   API group and what is used of it; init turns it into `spec.requires` and
   the claims, and refuses a claim on a group no required add-on serves:

   ```go
   Uses: []addon.Use{{
       Addon: "edges", Group: "edges.railgrid.ai",
       Resources: []addon.UsedResource{
           {Resource: "kubernetesclusters", Verbs: []string{"get", "list", "watch"}},
           {Resource: "kubernetesclusters/k8s", Verbs: []string{"get"}}, // a verb: <plural>/<verb>
       },
   }},
   ```

   A verb's Kubernetes verb is the one kcp names its HTTP method with: `get`
   for a GET, `create` for a POST, `update`, `patch`, `delete`. A verb needs
   its kind with `get` beside it: the other add-on asks whether you may get
   the object. Do not put that group in `Claims` too.
2. **What binding grants.** A workspace binds this add-on only where the
   other one is bound. Binding it there accepts what it claims and lets its
   server use exactly that in that workspace: nothing more, nowhere else. A
   claim added later applies on the next init, with no re-bind. The add-on
   runs with the identity the hub minted (`railgrid-addon-server`); one made
   with `--write-kubeconfig` reads the kinds but is refused the verbs.
3. **Read its kinds** with the workspace's client: in a reconciler
   `cl, _ := mgr.GetCluster(ctx, req.ClusterName)` and `cl.GetClient()` with
   `unstructured.Unstructured`, or `dynamic.NewForConfig(cl.GetConfig())`; in
   a verb `call.Workspace`. Both are the add-on's own export, so they serve
   the claimed kinds of bound workspaces only.
4. **Call its verb** with `verbcall.Call(ctx, config, gvr, name, verb, in,
   &out)`, `verbcall.CallWithOptions` (`WithTimeout`, `WithMaxResponseBytes`,
   `WithHeader`), or `verbcall.Do` (for one that answers with a stream or a
   page), where `config` is `cl.GetConfig()` or `call.Config`.

### Watching kinds from an optional `Use`

When your objects reference another Railgrid add-on's kinds (such as
`code.railgrid.ai` `PullRequest`s) and need live status updates, react with a
watch rather than `RequeueAfter` polling:

1. Include `"watch"` in the `Use`'s `Resources` verbs (`{"get", "list", "watch"}`).
2. Because `init` prunes claims for `Optional: true` add-ons that are absent
   on the platform, check which groups appear in your published `APIExport`'s
   `spec.permissionClaims` (`apis.kcp.io/v1alpha2`, `apiexports`, using
   `mgr.GetLocalManager().GetConfig()`) at controller setup before calling
   `Watches`.
3. Register `b = b.Watches(unstructuredObj, enqueueReferencingOwners)` only
   for groups present in `permissionClaims`. In the reconciler, read the
   foreign object with `cl.GetClient()` (ignoring `NotFound` / `NoMatch` /
   `Forbidden` in workspaces that did not bind the optional add-on) and write
   the observed fields into your object's `status` — never back into `spec`.

### Edges: CPU and memory of a workspace's clusters

`github.com/railgrid/railgrid/pkg/addons/sdk/edges` has it ready:
`Uses: []addon.Use{edges.UseKubernetesClusters()}`. A reconciler of a kind of
yours (one object per tracked cluster, say) then:

- lists the workspace's `edges.KubernetesClusters` (dynamic client on
  `cl.GetConfig()`), and skips one whose `status.connected` is false;
- builds a client of the edge cluster with
  `cfg, _ := edges.KubernetesConfig(cl.GetConfig(), name)` and
  `kubernetes.NewForConfig(cfg)`: capacity and allocatable from
  `CoreV1().Nodes().List`, usage from the metrics API
  (`/apis/metrics.k8s.io/v1beta1/nodes`, a dynamic client on the same
  `cfg`) when the cluster serves it; a cluster without metrics-server answers
  404 there, which is "no usage", not an error;
- keeps the latest sample in the object's `status` and, with a database,
  appends every sample to a table keyed by workspace and cluster;
- returns `ctrl.Result{RequeueAfter: time.Minute}`: an edge cluster cannot be
  watched from here, so this is the one place a reconciler paces a poll. An
  edge with no agent answers 502: record it in a condition and requeue.

### Typed SDKs (`pkg/addons/sdk/`)

Combine one `addon.Use` per group (see GoDoc for methods):

- `infrastructure`: `UseTemplatesRead`, `UseInstancesExec`, `UseSandboxInstances`
- `code`: `UseRepositoriesRead`, `UseCloneTokens`, `UsePullRequests`, `UseReviews`, `UseSnapshotPublish`
- `agents`: `UseAgentsRead`, `UseAgentsRun`, `UseRunTraces`, `UseWebhookDeliveries`
- `sandbox`: `Uses`, `UseFull`
