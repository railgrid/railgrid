# The ai add-on

The model machinery of a workspace, shared by every add-on that runs an
assistant (agents, apps): where models are served and with what key, which
models may be used, reusable instructions, and the tool sources an assistant
may be granted. A core add-on (`--core-addons=ai`): one installation, in
`root:railgrid:system:addons:ai`, bound by every workspace that wants it.

API group `ai.railgrid.ai/v1alpha1`, exported as `ai.providers.railgrid.ai`.
Every kind is cluster-scoped. All but `SharedSkill` are objects of the
workspace that binds the add-on; SharedSkills live in the add-on's own
workspace and every bound workspace reads them.

| Kind | What it is | Reconciled |
|------|------------|------------|
| `ModelProvider` | An endpoint and the Secret holding its key: `openai-compatible`, `openai`, `anthropic`, `google`; or a coding-harness subscription login: `claude-code`, `codex` | probed: `status.models`, `lastProbeTime`, `Ready` |
| `Model` | One model of a provider: what an agent or an app selects, and the unit of permission | `Ready` against its provider; `Default` |
| `Skill` | A SKILL.md and the files it refers to: one of the workspace's own skills | no |
| `SharedSkill` | A skill of the platform, with whether it is on by default. Read-only in a workspace | no |
| `SkillSettings` | Which skills the workspace turned on or off. One per workspace, named `default` | no |
| `ToolConnection` | An MCP server, HTTP API, GitHub or web search, and its credential | `Ready` (spec and Secret; the source is not called) |

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: openai-key
  namespace: default
  labels: {railgrid.ai/owner: ai}   # without it the add-on cannot see the Secret
stringData: {apiKey: sk-...}
---
apiVersion: ai.railgrid.ai/v1alpha1
kind: ModelProvider
metadata: {name: openai}
spec:
  type: openai                      # baseURL defaults to https://api.openai.com/v1
  secretRef: {name: openai-key}     # key defaults to apiKey
---
apiVersion: ai.railgrid.ai/v1alpha1
kind: Model
metadata: {name: gpt-5}
spec:
  providerRef: {name: openai}
  model: gpt-5
  reasoningEffort: high
  default: true
```

## Keys

A key lives in a Secret in namespace `default` of the workspace, labelled
`railgrid.ai/owner: ai`. The export claims Secrets with that label only, and
only `get`, `list` and `watch`: the add-on reads keys the workspace's people
wrote and writes none. The portal writes the label (and an owner reference to
the provider, so the Secret goes with it); with kubectl, add it yourself. A
provider whose Secret lacks the label says so in its `Ready` condition.

The Secret entry is `spec.secretRef.key`, defaulting by type: `apiKey`;
`oauthToken` for claude-code (or `apiKey` for an Anthropic API key, and which
one it is tells the harness how to use it); `auth.json` for codex, which must
be a JSON object.

## Probing

The ModelProvider reconciler runs on a spec change and on any change to a
Secret a provider names (a watch). It reads the key and asks the provider for
its models: `GET {baseURL}/models` (Bearer) for openai and openai-compatible,
Anthropic's paginated Models API (`x-api-key`), the Gemini API's
`v1beta/models` (`x-goog-api-key`). Redirects are not followed; an error names
the address and the status, never the body or the key. The listing is sorted
and cut at 500. A Ready provider is asked again every 30 minutes (a key revoked
at the provider changes nothing anyone can watch); a failing one backs off
30s, 2m, 10m, 30m from when it started failing. A coding-harness credential is
never called: its Secret's shape is the verdict; claude-code lists the aliases
`haiku`, `opus`, `sonnet`, codex lists nothing and its Models may name any id.

A Model is Ready when its provider is there and Ready and lists the model id.
Of the Models marked `default`, the oldest (then first by name) is honoured;
each one's `Default` condition says whether it is, and if not which one is.

## Skills

A workspace's skills come from three sources, and one catalog
(`pkg/addons/ai/skills`, `Resolve`) lists them all:

| Source | Id | Kept as | Default |
|--------|----|---------|---------|
| Platform | `system:<SharedSkill name>` | `SharedSkill` objects in the add-on's own workspace | the SharedSkill's `spec.default` (`Enabled` unless it says `Disabled`) |
| Add-on | `addon:<binding>/<package>` | files a bound add-on bundles (`sdk/addon`, `Addon.Skills`), which whoever resolves the catalog fetches | on |
| User | `workspace:<Skill name>` | `Skill` objects of the workspace | on |

An id never comes from what a document calls itself: a platform or user
skill is named by its object, and an add-on's by the add-on's binding in the
workspace and the skill's directory in it. So an override keeps naming its
skill when a document is renamed, or when another add-on ships a skill of
the same name. A skill is also found by `<scope>:<name in its document>` and
by that name alone, while one skill answers to it.

Every skill is a SKILL.md: YAML frontmatter with `name`, `description` and
optionally `tags`, then the instructions. A name has no `:` in it, which is
what separates a scope from a name in an id. A skill is guidance, never
authority: frontmatter that would grant some (`context`, `agent`, `model`) is
refused.

**Tags** say what a skill is about, so that whatever needs one (a page, an
agent) asks by subject and not by name. `tags` is a sequence of strings;
each is lowercased and has to match `^[a-z0-9][a-z0-9-]{0,31}$`, at most 16
are kept, and one that is not a tag is dropped with a warning and never
fails the skill. The vocabulary is a recommendation, not a rule: `writing`,
`design`, `ui`, `slides`, `documents`, `sheets`, `data`, `code`, `apps`,
`addons`, `auth`, `planning`.

**Credit** is frontmatter too, so it stays out of the instructions a model
reads and the console shows it beside the skill: `license` (an SPDX id), and
under `metadata` the `author`, the `source` it was taken from (an http(s)
address; `repository`, `url`, `site` and `homepage` are read in its place)
and the `changes` made to it. Each is one line of text; one that is not is
left out, and none of it fails the skill. A skill taken from someone else's
work carries its credit this way, and its licence text, where the licence
asks for it, as a file beside the `SKILL.md` (`LICENSE.txt`).

```yaml
---
name: humanize
description: Rewrite AI-sounding text so it reads like the writer.
tags: [writing]
license: MIT
metadata:
  author: Siqi Chen
  source: https://github.com/blader/humanizer
  changes: Adapted for the Railgrid skills catalog.
---
```

**SkillSettings** is how a workspace turns a skill of any source on or off:

```yaml
apiVersion: ai.railgrid.ai/v1alpha1
kind: SkillSettings
metadata: {name: default}        # the only name there is
spec:
  overrides:
  - {id: "system:grill-me", enabled: false}
  - {id: "addon:worksuite/worksuite-slides", enabled: false}
```

An override wins over the skill's default; removing it returns the skill to
its default. Without the object nothing is overridden, so a skill a release
or an add-on adds is there without anyone acting. The catalog keeps the
skills that are off (the skills page shows them); what an assistant searches
and reads is the ones that are on.
A caller who may not read the SkillSettings is refused the catalog, since
it could not be told which skills are off.

**Finding a skill** is two tools, the same wherever an assistant runs:
`skills_search` (`query`, `tags`, `source`, `limit`: the matching skills'
ids, descriptions, tags and file names, never their bodies) and `skills_read`
(`id`, and `path` for one of its files). The workspace's MCP endpoint
(`/services/mcp/clusters/<cluster>/mcp`) serves them to any client, as the
caller, and the agents add-on gives them to every turn. No catalog is listed
to a model up front, so the number of skills costs no context; a turn's
prompt carries only what its Agent pinned, what the person selected, and a
shortlist for the tags of the page in view (see the agents add-on's README).
The console reads the whole catalog, the skills that are off included, as
JSON beside the endpoint: `GET /services/mcp/clusters/<cluster>/skills`
(`?q=`, `?tags=a,b`), and `?id=<id>` for one skill with its instructions.

**The platform's skills** reach a workspace the way the infrastructure
add-on's Templates do. `SharedSkill` is a CRD of the add-on's own workspace.
`init` creates a `ClusterCachedResource` of the SharedSkills and its
`ClusterCachedResourceEndpointSlice`, both named `sharedskills`, and the
export's `sharedskills` resource names that slice as its virtual storage, so
a workspace that binds the add-on lists them, read-only. `init` then seeds
the skills the binary ships (`builtinskills/`: `build-app`, `build-addon`,
`build-skill`, `generative-ui`, `grill-me`, `humanize`, `learn`, `railgrid-auth`, `slide-design`),
each as a SharedSkill named by
its directory and labelled `ai.railgrid.ai/seeded: "true"`. A later `init`
brings a seeded one's document and files to the ones shipped and keeps its
`spec.default`, which is an operator's to change, and deletes a seeded one
the binary no longer ships; a SharedSkill without the label is an operator's
own and is never touched. `--seed-skills=false`
(`AI_SKIP_SEED_SKILLS=true`) skips seeding. One SharedSkill may be 1 MiB,
document and files together; a larger one is left out of the catalog with a
warning.

The add-on's workspace binds its own export too, so the console can read the
`ui` resource there. That binding stays not Ready: the SharedSkill CRD holds
`sharedskills` in that workspace, and kcp reports `NamingConflicts` for that
one resource while binding the rest. The server's workspace manager only
engages Ready bindings, so it reviews callers of its own workspace directly
(`sdk/virtualworkspace`, `OwnWorkspaceReviews`), with the two review grants
`init` gives it there (the `ai:server` role, which also lets it seed).

## Using a Model from another add-on

`github.com/railgrid/railgrid/pkg/addons/ai/resolve`:

```go
settings, err := resolve.Model(ctx, client, "gpt-5")   // client.Reader for the workspace
name, err := resolve.Default(ctx, client)               // the honoured default Model
```

`Settings` carries the type, base URL (the type's default when unset), model
id, reasoning effort, wire (`chat`, `responses` or `messages`, defaulting by type), the
context window, max output tokens and price when the Model says (unset is
unknown), and the credential with the Secret entry it came from. It refuses a
Model, provider or Secret that is not there (`resolve.ErrNotFound`) and a Model
whose `Ready` is False for its current spec or whose Secret is malformed
(`resolve.ErrNotReady`). The client must have the `ai.railgrid.ai` kinds and
core/v1 in its scheme, and reach the labelled Secret.

## Served through kcp

| Path below `/clusters/{id}/apis/ai.railgrid.ai/v1alpha1/` | |
|------|---|
| `modelproviders/{name}/test` | POST `{"input": {}}` tests the saved provider; `{"input": {"type", "baseURL", "secretKey", "apiKey"}}` tests a draft (`{name}` need not exist). Answers the models listed. Writes nothing. |
| `modelproviders/{name}/usage` | POST `{"input": {}}` asks the saved provider how much of its credential's allowance is left and when it comes back: a Switchboard (an openai-compatible endpoint that serves `GET {baseURL}/usage`) or OpenRouter (`GET {baseURL}/key`). Any other provider answers `supported: false`, and so does an endpoint that answers `/usage` with a redirect or a 4xx other than 402 and 429. Asked when called; writes nothing. |
| `mcp` | `list_models`, `list_skills` and `get_skill` (the platform's and the workspace's skills, with their tags and whether each is on), `validate_skill`, `create_skill` and `update_skill` (validate, create and partially update workspace skills as the caller; platform and add-on skills are read-only), `list_tool_connections`, as the caller |
| `ui/main.js` | the pages, ported from v1's agents portal: models (cards or table, add from a provider's models or by id, settings, default, who may use it), provider connections and harness identities (connect with discovery through the test verb, rotate the key, models served, health), the skills library (create, edit, import, export) and tool connections (per-type forms, who may use it) |

## Running it

```sh
make ai-init ADDON_KUBECONFIG=addon.kubeconfig   # install, write .kcp/ai.kubeconfig
make run-ai                                      # serve on :8085 (PORT)
make ai-dev-init                                 # dev loop: install as kcp admin, bind for the dev user
```

Run as a Kubernetes Job, `init` cannot leave a file for the server:
`--write-kubeconfig-secret [<namespace>/]<name>` writes the same kubeconfig
to a Secret of the cluster the Job runs in, under the key `kubeconfig`, for
the server's Deployment to mount (`RAILGRID_PROVIDER_KUBECONFIG`). The
namespace defaults to the pod's own. `init` writes it with the pod's service
account, which needs `get`, `create` and `update` on Secrets in that
namespace; it still installs with `RAILGRID_PROVIDER_KUBECONFIG`, kcp's
admin. A Secret that exists keeps its labels, annotations, owner references
and other keys. Both flags may be given. The kubeconfig carries the server
address of the kubeconfig `init` ran with, so that address must be one the
server's pod reaches too.

`init` takes `--seed-skills` (`AI_SKIP_SEED_SKILLS`), see "Skills".

`serve` takes `RAILGRID_PROVIDER_KUBECONFIG`, `PORT`,
`RAILGRID_AI_TLS_CERT_FILE`/`_KEY_FILE`, `RAILGRID_METRICS_LISTEN` and
`RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS`.

A base URL is a workspace user's, and the probe and the test verb dial it from
inside the platform's network, so they refuse loopback, private and
unspecified addresses (checked when dialed, which defeats DNS rebinding) unless
`RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=true`, and link-local always
(`pkg/addons/ai/netguard`). `make run-ai`, so Tilt, and the e2e suites set it:
their model servers are on the same machine. Tilt
runs it as the `ai` resource; `deploy/Dockerfile.ai` builds the image.
Codegen: `make codegen` (the `ai` entry of `hack/update-codegen.sh`).
