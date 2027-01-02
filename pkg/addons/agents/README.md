# The agents add-on

Long-running assistants of a workspace: Agents that chat, run on a clock and
on events, talk on Telegram, Slack, Discord or email, and keep a memory. A
core add-on (`--core-addons=agents`): one installation, in
`root:railgrid:system:addons:agents`, bound by every workspace that wants it.

It **requires** `ai` and `edges` (`spec.requires` in `assets/addon.yaml`): an
Agent runs on the ai add-on's Models, Skills and ToolConnections, and a
harness Agent on an edges LinuxServer or MacOSServer. A workspace binds agents only where
both are bound, and `init` binds them in the add-on's own workspace, which is
where the claims on their kinds learn their exports' identities.

The turn loop (the model, the transcript, the tools, approvals) is the shared
assistant engine's, `pkg/addons/ai/assistant`. This add-on is everything
around it: who an Agent is and what it may use, what starts it unattended,
where its answers go, and the chat verbs that mount the engine on an Agent.
See [Chatting with an Agent](#chatting-with-an-agent) and
[The engine seam](#the-engine-seam).

API group `agents.ai.railgrid.ai/v1alpha1`, exported as
`agents.providers.railgrid.ai`. Every kind is cluster-scoped in the workspace
that binds it.

| Kind | What it is | Reconciled |
|------|------------|------------|
| `Agent` | Prompt, runtime (a `Model`, or a `Harness` on an edge), skills, tool connections per kind of turn, memory, limits, channels, autonomy | its ServiceAccount, and the role and binding granting it what the Agent names; `IdentityReady`, `ModelUsable`, `ToolConnectionsUsable`, `PermissionsReady`, `SkillsResolved`, `ChannelsResolved`, `BackendReady`, `Validated`, `Ready` |
| `Run` | One unattended turn of an Agent: what started it, where its answer goes, how it went | its turn is started through the engine; status is projected from the turn |
| `Schedule` | Runs an Agent on a cron expression, once at a time (`wakeup`), or on a heartbeat checklist | fires: each fire is a Run; `nextRun`, `lastRun`, `Validated` |
| `Webhook` | An inbound URL and the record of what arrived at it | `status.url`, `status.routes`, `Validated`; deliveries purged on delete |
| `Trigger` | Runs an Agent on what arrives at a Webhook, through a filter | `Validated` (agent, webhook, filter keys, task, channel) |
| `Channel` | A chat an Agent talks on: `telegram`, `slack`, `discord`, `smtp` | `Validated`, `CredentialResolved`, `Ready`, `agentRef`, `inboundURL` |

```yaml
apiVersion: agents.ai.railgrid.ai/v1alpha1
kind: Agent
metadata: {name: helper}
spec:
  displayName: Helper
  systemPrompt: You keep an eye on our deploys.
  runtime:
    type: Model
    model:
      modelRef: {name: gpt-5}             # an ai.railgrid.ai Model
      background: {name: gpt-5-mini}      # schedules and triggers run on this
  tools:
    interactive: {connections: [{name: github}], requireApproval: ["github:*"]}
    background: {connections: [{name: github}]}
  channels:
  - {name: primary, channelRef: {name: team-telegram}, primary: true}
---
apiVersion: agents.ai.railgrid.ai/v1alpha1
kind: Schedule
metadata: {name: morning}
spec:
  agentRef: helper
  type: cron
  schedule: "0 8 * * 1-5"
  timeZone: Europe/Vilnius
  task: Summarize what failed overnight.
```

## Identity: what an Agent may do

Every Agent has a ServiceAccount of its own in namespace `default`,
`agent-<name>-<hash of its UID>`, recorded in `status.serviceAccount`
(`pkg/addons/sdk/workloadidentity`). It is owned by the Agent and goes with
it; an Agent deleted and created again gets a new one, with nothing bound to
it. A turn calls kcp, and other add-ons' `mcp` resources, with a short-lived
token of the ServiceAccount, so it can do what was granted and nothing else.

**What the Agent names, the add-on grants.** With the ServiceAccount the
add-on keeps one ClusterRole and one ClusterRoleBinding, both named like the
ServiceAccount, labelled `railgrid.ai/owner: agents` and owned by the Agent
(kcp's garbage collector removes them with it). The role grants, by name and
nothing else:

- `use` on every Model the `Model` Agent names (`runtime.model.modelRef`,
  `background`, `fallbacks`), or on `runtime.harness.providerRef`
  (`ModelProvider`) when a `Harness` Agent names one;
- `use` on every ToolConnection it names (`tools.interactive` and
  `tools.background` connections, `runtime.harness.githubConnectionRef`);
- for a harness Agent, `get` on its LinuxServer or MacOSServer and `get`,
  `create`, `update` on `harness` of it (`linuxservers/harness`,
  `macosservers/harness`);
- `get`, `list` on `apis.kcp.io` `apibindings`, so a turn can find the
  add-ons bound in the workspace: the one rule without names
  (`workloadidentity.FindAddons`).

**Workspace access.** `spec.workspacePermissions` binds the ServiceAccount to
one of two ClusterRoles the hub keeps in every team workspace in step with the
add-ons bound there, with a ClusterRoleBinding of its own
(`<ServiceAccount>-<role>`, owned by the Agent):

- `Write` (the default): `railgrid:workspace-tools`, every verb of every bound
  add-on, so a turn can create and change what it is asked to (a deck, a
  document, a service). Whether a call waits for a person is `spec.autonomy`:
  `suggest` holds every call, `ask` only those a grant's `requireApproval`
  names.
- `Read`: `railgrid:workspace-access`, `get`, `list` and `watch` on every kind
  of each bound add-on, `create` on each one's `mcp` resource, the verbs it
  marks read-only, and what finding them takes. A tool that writes is checked
  again by its add-on, as the agent, and refused.

An add-on that narrows what an ordinary member gets (`MemberAccess`, see
`pkg/addons/sdk/addon`) is in either role only as far as a member holds it:
the role is something any member can bind to an agent, so it never holds
more than a member does. An agent is not itself a member: what add-ons give
every member through `railgrid:workspace-members` does not reach it. Such an
add-on grants an agent more per object, like it grants a person.
- `None`: neither. The agent then reaches only what people grant its
  ServiceAccount, and an add-on it was not granted is simply not offered.

Either role reaches a newly bound add-on with nothing done. Changing the level
empties the binding no longer asked for (the add-on deletes nothing).

The role follows the spec: a Model swapped leaves the role and its successor
enters, and a role or binding edited or deleted by hand is put back. A Model
deleted and created again under its name is usable again with nothing done,
since the role names it, not its UID. One whose `railgrid.ai/owner` label
was taken off is out of the add-on's reach: it is reported, not taken over.
The add-on writes these through its export (the claims on `clusterroles` and
`clusterrolebindings`, selected by that label); kcp forwards such a write
with a workspace admin's warrant, so whoever may create an Agent can have it
granted the use of any Model or ToolConnection of the workspace they name.

`ModelUsable` and `ToolConnectionsUsable` say whether each object is there
(and a Model Ready). `PermissionsReady` says whether the role and binding
grant what the Agent names and kcp, asked then and not from a cache, lets
the ServiceAccount do each of it; it names what is missing. The role and
binding are watched; the one wait on a clock is kcp's authorizer catching up
with a role just written, asked again every two seconds. `Ready` is False
until all of them are True, and until then a chat `turn` is
refused with 409 `not_ready`, naming the condition and why. A turn still asks
kcp (a SubjectAccessReview) when it starts.

Anything else the agent should reach is a person's grant, written with
their own credentials (kcp's escalation check applies): `create` on
`code.railgrid.ai` `repositories/checkout`, say, or other add-ons' tools
(below).

## Verbs

Every verb is a custom subresource kcp forwards to the add-on's server, at
`/clusters/<cluster>/apis/agents.ai.railgrid.ai/v1alpha1/<resource>/<name>/<verb>`,
authorized there with ordinary RBAC on `<resource>/<verb>`. Bodies and answers
are plain JSON (an error is a `Status`), the shapes the v1 console spoke:

| Verb | Body | Answers |
|------|------|---------|
| `POST agents/{name}/run` | `{task, sessionId?, session?: {title?, folder?, project?}, idempotencyKey?, expectedAgentUID?, model?, reasoningEffort?, repository?, wait?, callback?: {url, secret?}, resultSchema?}` | `{runId, phase, reused, run?}`; 202, or 200 for a reused key or a run that settled within `wait` seconds (at most 120), whose Run is then `run`. See [Runs](#runs) for `callback` and `resultSchema` |
| `GET\|POST\|DELETE agents/{name}/attachments[/{id}]` | `POST`: multipart `sessionID`, `file`, `clientAttachmentID?`, `draft?=true` | `GET ?sessionID=`: `{items: [receipt], inputCapabilities: {attachments, skills, resources, reason?}}`, the caller's uploads of the session and not yet sent; `POST`: the receipt `{id, filename, contentType, sizeBytes, sha256, createdAt}`, 201 (200 for a retried id); `GET /{id}?sessionID=`: the bytes; `DELETE /{id}?sessionID=`: 204, a draft only. See [Attachments](#attachments) |
| `GET agents/{name}/skill-catalog` | | `{skills: [{id, name, description, scope, packagePath, packageName, enabled, editable, version, digest, contentDigest, resources}], catalogDigest, warnings?, inputCapabilities}`: the workspace's Skills, enabled where the agent names them. The caller needs `list` on `ai.railgrid.ai` skills |
| `GET agents/{name}/skill-detail?skillID=[&resource=&offset=&limit=]` | | the skill whole, `{...skill, resources[].content, instructions}`, or a range of one resource, `{path, content, size, nextOffset?, truncated}`; also `get` on that Skill |
| `GET agents/{name}/inbox-item-list[?state=pending\|resolved\|canceled\|all]` | | `{items: [{id, agentName, runID, sessionID, turnID, kind: approval\|question, state, prompt, payload, response, ...}]}`, from the assistant store. Answering one is the engine's `respond` verb |
| `POST agents/{name}/mcp-app` | `{sessionID, itemID, seq}` | `{connection, resourceUri, mimeType, html, sha256, result, resultDigest, input?, inputDigest?}`: a tool call's reviewed MCP App, read again now; each refusal its own reason. See [MCP App views](#mcp-app-views) |
| `POST runs/{name}/cancel` | | `{runId, phase, cancelRequested}`: a started turn is interrupted through the engine (at once when it waits on a person) and the Run ends Aborted; a run with none, or one waiting for its next attempt, is Aborted |
| `GET runs/{name}/trace[?after=&limit=]` | | `{runId, sessionID, turnID, turn, items, events, next}`: the turn, its transcript items, its journal |
| `GET runs/{name}/wait[?timeoutSeconds=]` | | the Run, once it ended or waits on a person, or as it is after the timeout (default 60s, at most 300) |
| `GET runs/{name}/artifact-list` | | `{items: [{name, digest, size, mediaType, createdAt}]}`: the receipts of what a [repository run](#repository-runs) handed back |
| `POST runs/{name}/artifact` | `{name}` | `{name, digest, size, mediaType, data}`: one of them, `data` base64; 404 for a name it did not keep |
| `POST schedules/{name}/run` | | `{runId}`: fire it now |
| `POST schedules/{name}/enable`, `triggers/{name}/enable` | `{enabled}` | `{name, enabled}`: sets `spec.suspend` |
| `POST triggers/{name}/run` | `{deliveryID?}` | fire now (`{runId}`), or replay a recorded delivery through this trigger alone (`{deliveryID, status, reason, runID}`) |
| `POST triggers/{name}/evaluate` | `{filter?, deliveryID?\|request: {headers, body}}` | the filter's verdict per key, as the webhook would judge |
| `GET webhooks/{name}/deliveries[/{id}][?outcome=&trigger=&limit=]` | | `{items, retention}`, newest first, bodies previewed; one delivery whole |
| `POST webhooks/{name}/run` | `{deliveryID}` or `{headers, body}` | feed it to every routed trigger: `{deliveryID, status, reason, routes}`, 202 or 503 |
| `POST channels/{name}/test` | `{text?}` | `{ok, message}` |
| `POST channels/{name}/enable-inbound` | | `{webhookURL, registered, note}`: Telegram is told the URL; a Slack one is pasted into the app |
| `POST channels/{name}/authorize` | `{publicBaseURL?}` (v1's; ignored) | `{authorizeURL}`: where a person signs in to connect a Slack channel with OAuth ([Talking on a Channel](#talking-on-a-channel)) |

### Chatting with an Agent

The chat verbs are the shared assistant engine's (`pkg/addons/ai/assistant/verbs`),
mounted on `agents/{name}` next to the add-on's own and authorized by kcp the
same way. They speak the v2 verb wire: `POST {"input": {...}}`, answered with
an envelope carrying `result` or `error`; `events` is a `GET` that streams
the session's journal (server-sent events, `?sessionID=&afterSequence=`).

| Verb | Input | Result |
|------|-------|--------|
| `session-list` | `{archived?, limit?, continue?}` | `{items, continue}` |
| `create-session` | `{id?, title?, visibility?}` | the session |
| `edit-session` | `{sessionID, title?, visibility?, model?, archived?}` | the session (one-way `private` -> `shared` promotion) |
| `discard-session` | `{sessionID}` | `{}`; refused while a turn is active |
| `item-list` | `{sessionID, after?, before?, limit?}` | `{items}`: the transcript |
| `GET events` | `?sessionID=` | the journal, streamed |
| `turn` | `{sessionID, content, clientRequestID?, attachments?: [id]}` | `{turn}`; one active turn per session. `attachments` are the caller's uploads (the `attachments` verb) the message carries |
| `steer` | `{sessionID, content}` | `{item}`: taken before the next model request |
| `interrupt` | `{sessionID, turnID?}` | `{turn}` |
| `respond` | `{sessionID, requestID, approved? \| answer?, note?}` | `{request}`: what `inbox` lists |
| `turn-status` | `{sessionID, turnID?}` | `{turn, requests}` |

An Agent's human chat sessions start `private` to their creator (a caller
may pass `visibility: "shared"` on `create-session`, or promote one-way from
`private` to `shared` via `edit-session`). Shared sessions let everyone who may
call a chat verb on the Agent see and act in them. A Run's turn runs in the
session the Run names, else in a shared session of its own named `run-<run>`; a
Schedule continues one shared session, a channel's chat its own shared session.

### What a turn runs with

`engine/plan.go` builds every turn, and again on every resume, from the
Agent as it is then:

- **Model**: `runtime.model.modelRef`, or `background` for an unattended turn
  (`schedule`, `heartbeat`, `wakeup`, `event`, `api`), with its `fallbacks`,
  resolved through the ai add-on (`pkg/addons/ai/resolve`). The Agent's
  ServiceAccount is granted `use` on each (above), asked live; without it
  the turn fails before the model is called.
- **Prompt**: `systemPrompt`, who the agent is, whether nobody is watching,
  and up to `memory.maxNotes` memory notes — workspace-wide shared notes on
  shared sessions and unattended runs, or both workspace-wide shared notes and
  the creator's per-user private notes on private chat sessions.
- **Tools**, a tool whose name another already has being left out:
  - `memory_save`, `memory_list`, `memory_forget` while `memory.enabled`; in
    private chat sessions `memory_save` and `memory_forget` act only on the
    creator's per-user private notes while `memory_list` includes both private
    and read-only shared notes, whereas shared sessions and unattended runs
    read and write workspace-wide shared notes only;
  - `ask_user` in a chat (not a channel or an unattended run);
  - `skills_search` and `skills_read`, over the workspace's skill catalog
    (the platform's SharedSkills, the workspace's Skills and the skills the
    bound add-ons bundle, as the workspace's SkillSettings has them on; see
    the ai add-on's README). The prompt carries no listing of it: only the
    Agent's `skills` (pinned) and the skills picked in the composer, in
    full, and a shortlist of at most five one-liners for the tags of the
    page the person is on (the turn's `data.skillTags`, the first eight)
    and the Agent's `skillTags`, the skills carrying most of those tags
    first. A skill never fails a turn: a pinned one that is gone, turned
    off or unreadable is a line in the prompt saying so, a selection past
    eight is cut to eight, and when the catalog cannot be resolved the
    pinned Skills that can be read are still loaded and the prompt says the
    catalog is away;
  - `web_fetch` (public addresses only), and `web_search` through the first
    `websearch` ToolConnection the grant names;
  - each granted `mcp` ToolConnection's tools, `<connection>__<tool>`; a
    `github` one's are GitHub's MCP server's (`spec.url`, else
    `https://api.githubcopilot.com/mcp`) as the account of its token, named
    the same; an `http` one gives `<connection>__get` (a read) and
    `<connection>__request` (POST, PUT, PATCH, DELETE: a write) on paths
    under its `spec.url`, with its token as a bearer, redirects not
    followed, bodies cut at 64 KiB, link-local addresses refused;
  - **the tools of every other add-on bound in the workspace** that exports
    an `mcp` resource, `<add-on>__<tool>`. The turn finds them as the Agent,
    with a token of its ServiceAccount: the workspace's add-on bindings
    (APIBindings labelled `extensions.railgrid.ai/addon`) name the groups,
    API discovery the version, and each call goes to
    `/clusters/<cluster>/apis/<group>/<version>/mcp` with that token, so kcp
    decides it. The agents add-on's own tools are not offered.
- **Approval**, the Agent's `autonomy`: `suggest` makes every call wait for a
  person, `ask` the ones the grant's `requireApproval` names (a tool name, a
  `prefix*`, `*`, or `<connection or add-on>:<tool>` / `:*`), `auto` none.
  The memory tools, `ask_user`, `skills_search` and `skills_read` never wait. An
  unattended run waits too: its Run is `PendingApproval`, its channel is
  told, the `inbox` verb lists the request and `respond` answers it.
- **Limits**: `limits.maxToolTurns` and `limits.timeoutSeconds` (a turn that
  runs longer fails; time spent waiting on a person does not count).

A `Harness` Agent's turn runs on the assistant's harness runtime
(`pkg/addons/ai/assistant/runtime/harness`): Claude Code, Codex, or Antigravity on the
LinuxServer or MacOSServer `runtime.harness.edgeRef` names, selected by
`runtime.harness.harness` (`claude`, `codex`, or `antigravity`), with optional
`providerRef` (a `ModelProvider` of the matching harness type; omit for the
edge's host login), optional `defaultModel` and `backgroundModel` (model IDs
from the edge's live `status.harnesses[].models[]` catalog; a Run's
`harnessSettings` may override model or reasoning effort for a single run),
`workspace`, and the `githubConnectionRef`'s token as `GH_TOKEN` and
`GITHUB_TOKEN`. The turn reaches the edge as the Agent, with a token of its
ServiceAccount, which the add-on grants `get` on the edge and `get`,
`create`, `update` on its `harness` verb. The harness brings its own tools, so
none of the above are offered. For conversational turns, the Agent's
`spec.autonomy` maps to the harness's requested permission mode
(`suggest` → `default`, `ask` or unset → `acceptEdits`,
`auto` → `bypassPermissions`), always capped by the edge's
`spec.harness.permissionMode` ceiling (`acceptEdits` by default, or
`bypassPermissions`). Note that Codex CLI only supports `on-request` and
`never` approval policies, so on Codex both `suggest` and `ask` run with
`on-request`. Repository runs leave the permission mode unset so the
edge ceiling applies directly. Any permission prompts that remain park the
turn as approvals, answered with `respond`. `BackendReady` is False
(`HarnessNotReady`) while the edge's `status.harnesses` does not report that
harness ready. A run can also work on a code Repository instead of the
agent's workspace: see [Repository runs](#repository-runs). Known gaps of
the runtime: `steer` messages are dropped on harness turns.

A harness reaches the platform it runs for over MCP. A turn of an Agent
whose `workspacePermissions` is not `None` is given an MCP server named
`platform`: the add-on's own `mcp` resource, through kcp at
`RAILGRID_HUB_EXTERNAL_URL`, asking for the workspace's tools and naming the
turn (`.../mcp?tools=workspace&turn=<id>`), with the Agent's own token. The
add-on checks that the caller is an Agent's identity and the turn that
Agent's and still running, and serves it what a model turn of the same Agent
is given of its workspace: the tools of the add-ons bound there, named
`<add-on>__<tool>` and called as the Agent, and `skills_search` and
`skills_read`. The agents add-on's own `run_agent` is not among them, as it
is not for a model turn.

The add-on decides each call, by the Agent's posture, so `autonomy` and
`requireApproval` hold for these tools on a harness as they do on a model
runtime: under `auto` every call runs; under `ask` a call the grant's
`requireApproval` names, and under `suggest` every call, runs only when a
person approved exactly that call in the turn, and is otherwise refused with
a message that says so. Because the gate is the add-on's, the runner is told
every tool of the server is pre-approved, and Claude Code, Codex and
Antigravity are all given it, on any runner that advertises `remote-mcp-v1`,
for attended turns and unattended ones alike. What a turn reaches is opened
once and kept for three minutes per replica, so a change of the Agent's
posture or of the workspace's add-ons holds for a running turn within that.

Two things are not there yet. Nothing parks a harness turn on a call the
posture holds: the harness is refused and has to say what it wanted, and a
person raises the posture or does it themselves. And the token the harness
holds lives ten minutes (`workloadidentity.TokenTTL`) and is written once
per launch, so a turn that runs longer loses the server until it is resumed.

An Agent with `spec.workspacePermissions` `Write` (the default) or `Read` is
bound to a hub-kept workspace role and has all of this. One with `None`
reaches only what people grant its ServiceAccount: what finding the
add-ons takes, and the `mcp` resources of the add-ons it should use (or the
workspace's `railgrid:workspace-tools` role, which the hub keeps in step with
the bound add-ons and which every Token holds; of an add-on that narrows what
members get, it holds only what a member does):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: agent-addon-tools}
rules:
- apiGroups: [apis.kcp.io]
  resources: [apibindings]
  verbs: [get, list]
- nonResourceURLs: [/apis, /apis/*]
  verbs: [get]
- apiGroups: [edges.railgrid.ai, code.railgrid.ai]   # the add-ons whose tools it gets
  resources: [mcp]
  verbs: [create, get, list]
```

What a tool then does is checked again by its add-on, as the agent: `get` on
LinuxServers for the edges tools, and so on. With workspace access on, a
bound add-on whose `mcp` resource still refuses the agent is reported in the
transcript ("Some tools are unavailable for this turn"); with it off, one the
agent was not granted is left out in silence.

Every add-on's `mcp` endpoint also has a `list_<plural>` and a
`get_<singular>` tool for each of its kinds (`pkg/addons/sdk/readtools`):
`data-warehouse__list_tables`, `edges__get_linuxserver`, and so on. A list is
each object's name, age, phase, Ready and status conditions with their
reasons and messages; a get is the whole object. They read what kcp lets the
agent read, so an agent with workspace access can look at anything in its
workspace and say why it is not Ready.

The workspace's `mcp` resource has `list_agents`, `list_runs`, `get_run` and
`run_agent` (which calls the `run` verb as the caller). The `ui` resource
serves the add-on's pages (`portal/`, `make build-agents-portal`): v1's agents
console on the kube client, these verbs and the chat verbs, with the
console's conversation kit (`portal/src/agentkit`).

### Agent templates

`GET /clusters/<cluster>/apis/agents.ai.railgrid.ai/v1alpha1/agent-template-list`
(`list` on `agent-template-list`) answers `{templates, note}`: the built-in
catalog (`templates/builtin/*.yaml`: researcher, news-reporter,
workspace-assistant, code-reviewer), each whole, as an `AgentTemplate`
manifest (`apiVersion`, `kind`, `metadata.name`, `spec`). A template's
`spec.agent` is an Agent spec with the wired fields empty, its `parameters`
fill `{{key}}` in the prompt and the schedules' text, and its `wiring`
slots fill exactly one field each:

| Slot | Fills |
|------|-------|
| `model` | `runtime.model.modelRef`: a Model (Model runtime) |
| `channel` | `channels`: one `primary` role on a Channel |
| `connection` | both tool grants' `connections`: a ToolConnection of `connectionType` |
| `edge` | `runtime.harness.edgeRef`: `LinuxServer/<name>` or `MacOSServer/<name>` (Harness runtime) |
| `harness` | `runtime.harness.harness`: `claude`, `codex`, or `antigravity` |
| `harnessProvider` | optional `runtime.harness.providerRef`: a matching `claude-code`, `codex`, or `antigravity` ModelProvider |
| `githubConnection` | `runtime.harness.githubConnectionRef`: a github ToolConnection |

The create page instantiates one (`templates.Instantiate` is the same
function in Go) and creates the Agent, then its cron Schedules
(`<agent>-<name>`), with the kube client as the person. Nothing about a
template is stored.

## Runs

A Run is created by a Schedule's fire, a Trigger taking a delivery, a channel
message or the `run` verb, through `runs.Create`: the whole input is kept in
the add-on's store under the Run's name, the Run carries a preview, and a
name derived from what asked (the fire time, the idempotency key, the
sender's delivery id) makes asking again a no-op. The Run reconciler then
starts its turn through the engine, with the Run's name as the turn's client
request id, so a reconcile repeated after a crash gets the same turn. The
engine's end of the turn writes the outcome back (phase, timings, usage, the
opening of the answer), and the answer of an unattended run goes to the
channel its delivery names, once. A schedule continues one session of its
own; a trigger's fire starts a new one; a chat on a channel continues its
own.

What a `run` call asks beyond the task is kept beside the input until the
run ends (`store.RunOptions`), never on the Run: a callback carries its
signing secret.

- **`resultSchema`**: the final answer must be one JSON document matching
  this JSON Schema (at most 16 KiB, no `$ref`). The task the agent is given
  says so. When the turn completes the answer (one Markdown fence around it
  is forgiven) is judged: the `StructuredResult` condition is `Valid`, with
  the document's digest and size, or `Missing`/`Invalid`, and the run then
  fails.
- **`callback`**: when the run ends its outcome is POSTed to `url`
  (`{runId, agent, phase, output, message, usage, finishedAt}`), signed with
  `secret` as `X-Railgrid-Signature: sha256=<HMAC of the body>`. A private
  address is allowed, link-local never. Best-effort: three tries, then the
  `CallbackDelivered` condition says how it went; the Run is the record.
- **`wait`**: the answer waits for the run to end or park, up to 120s;
  `runs/{name}/wait` waits longer, or again.

**Retries.** An unattended run (`spec.delivery.kind` schedule, trigger or
channel) whose turn failed before anything ran (no model answered, no tool
was called: a provider down, an edge not up yet) is not failed. It goes back
to Pending (`TurnStarted` reason `RetryScheduled`, the message saying when)
and its next attempt is a new turn of the same Run, in the same session,
with client request id `run/<run>#<n>`: one minute after the failure, then
doubling to five, 24 attempts in all, the last failure final
(`RetriesExhausted`). The Run reconciler wakes at the time the failed turn
says. A turn that did anything is never run again. A Schedule's own
`spec.retry` is not there: the Schedule's schema cannot change in this
version.

**Deadlines.** The engine stops a turn that works longer than the agent's
`limits.timeoutSeconds`, counting from its start or its last resume. The Run
holds the same limit from outside, for a turn whose worker died and whose
recovery started the clock again: its `Working` condition's
`lastTransitionTime` is when the current stretch began, and past it plus the
limit (and 30s) the reconciler interrupts the turn and the run fails
(`DeadlineExceeded`). Time spent waiting on a person counts for neither.

## Repository runs

A Harness agent's run can work on a code add-on `Repository` of the
workspace instead of the agent's workspace on the edge: the `run` verb's
`repository` (the Run's `spec.repository`, immutable like the rest):

```yaml
repository:
  repositoryRef: app                  # a code.railgrid.ai Repository
  baseCommit: 0123...cdef             # 40 hex: what the attempt starts from
  commitMessage: Fix the flaky test   # optional: one line; the runner's own otherwise
  branch: fix/flaky                   # optional: where the result goes; agents/<run> otherwise
  pullRequest: {title: Fix the flaky test, body: ..., base: main, draft: false}   # optional
  artifacts:                          # optional, at most 8: files to hand back
  - {name: report, path: artifacts/report.md, mediaType: text/markdown}
  verification: {names: [...], commands: [...]}   # optional: what the runner checks first
  requiredToolchains: [go]            # optional
  environmentID: dev                  # optional: a reusable checkout on the runner
```

It runs unattended: no session (`sessionId` must be empty), no
`resultSchema`, and the harness's own permission mode decides (a question it
asks still parks the run). For every start and every resume of the turn the
add-on asks the code add-on for a short-lived, read-only clone token of the
Repository (`repositories/mint-clone-token`) and hands it to the runner with
the dispatch; it is never stored, on the Run or anywhere else. The runner
clones the base commit afresh and, when the harness is done, exports what it
changed as one snapshot commit: a git bundle described by `git-result.json`,
and the declared files from `artifacts/`, and `artifacts/screenshots/*.png`
as `screenshots.json`.

When the turn completes the Run stays `Running` while its result is
published (`ResultPublished` False, `Publishing`, saying what failed last,
which is tried again with the Run reconciler's backoff):

1. the attempt's artifacts are fetched from the runner through the edges
   harness verb, each held to the receipt's length and digest, and
   `git-result.json` to this attempt (task, attempt, epoch), the Run's
   `baseCommit`, and the bundle's digest. A result that is not one fails
   the run (`Unusable`, the message starting `git result unusable:`);
2. they are kept in the blob store, the Run holding the finalizer
   `agents.ai.railgrid.ai/run-artifacts` until they are deleted with it, and
   their receipts go on `status.artifacts`;
3. the bundle is staged with the code add-on (`repositories/stage-snapshot`)
   and published to the branch (`repositories/publish-snapshot`), which must
   not exist yet, or already be at the commit: a publish repeated after a
   lost answer, or by another replica, finds it there;
4. with `pullRequest`, a pull request from the branch is looked for
   (`find-pull-request`) and opened when there is none
   (`create-pull-request`), into `base` or the Repository's default branch.

Each fact is written on `status.result` as it is established (`baseCommit`,
`commit`, `tree`, `noChanges`, `resultDigest`, `bundleDigest`,
`bundleSize`, `snapshotRef`, `branch`, `pullRequest`), so whoever settles
the run next (the engine's end of the turn, the reconciler, another replica)
starts from there and nothing is published twice. The run then Succeeds
(`ResultPublished` True: `Published`, or `NoChanges` when the worktree still
matched the base, and nothing is published).

All of it is done **as the Agent**, with a token of its ServiceAccount: the
Repository's grant is a person's, not one the add-on derives. What the Run
names is not what the Agent names, and widening the Agent's reconciled role
for every Repository a Run names would let anyone who may start a run widen
the agent, and would churn its `PermissionsReady` with every run. So grant
it, with your own credentials, on the Repository and its Connection:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: agent-coder-app}
rules:
- apiGroups: [code.railgrid.ai]
  resources: [repositories]
  resourceNames: [app]
  verbs: [get]
- apiGroups: [code.railgrid.ai]
  resources: [connections]
  resourceNames: [github]            # the Repository's spec.connectionRef
  verbs: [get]
- apiGroups: [code.railgrid.ai]
  resources: [repositories/mint-clone-token, repositories/stage-snapshot, repositories/branch-head,
              repositories/publish-snapshot, repositories/find-pull-request, repositories/create-pull-request]
  resourceNames: [app]
  verbs: [create]
```

bound to the agent's `status.serviceAccount`. The `run` verb refuses a
repository run with 409 when the agent cannot read the Repository and its
Connection, and with 403 when the caller may not `get` the Repository.

`runs/{name}/artifact-list` lists the receipts and `runs/{name}/artifact` reads
one, base64 in JSON, from what the add-on kept and only after its bytes
hash to the receipt again; never from the runner, and never as itself, so
nothing a harness wrote is rendered on the add-on's origin. Both are
authorized like the other run verbs (`runs/artifact-list`, `runs/artifact`).
The console's run page shows the result and the artifacts, previews text,
JSON and PNG/JPEG/WebP images (screenshots too) only after it has hashed
what it decoded to the receipt, and downloads any of them.

## Delegation

An Agent hands a task to another one its `spec.delegates` names with the
tools `delegate` (hand it over and wait for the answer), `spawn` (hand it
over and carry on) and `join` (wait for spawned tasks and read their
answers). A task handed over is a Run of the delegate, trigger
`delegation`, whose `spec.parentRunRef` names the parent's agent, turn and
tool call (and its Run, when the parent was one), labelled
`agents.ai.railgrid.ai/parent-turn` and `.../parent-run`. It runs like any
Run: as the delegate's own identity, on its background Model and grant,
its approvals in the delegate's inbox. What the parent's identity holds is
`create` on `agents/run` of each delegate, by name, and the add-on asks kcp
exactly that before it creates the Run.

- The child's Run name is derived from the parent's turn and call, so a
  parent resumed after its worker died finds the Run it started.
- A child waiting on a person parks; the parent waits (up to the join
  timeout, 300s, then says so and may join later).
- A parent turn that is interrupted or fails cancels its unfinished
  children; one that completes leaves them to finish.
- A chain is at most two delegations deep and never revisits an agent.
- `spec.limits.maxSpawnsPerRun` (default 10, at most 20) bounds the tasks
  one turn hands over, `maxConcurrentSpawns` (default 4, at most 8) how
  many work at once; a spawn past either is refused.
- `DelegatesResolved` on the Agent says whether every delegate is there
  and Ready; it is not part of Ready.

## Self-configuration

With `spec.selfConfiguration.enabled`, an Agent changes, within its
`scopes` (`Prompt`, `Triggers` (its Triggers and Schedules), `Memory`;
none listed is all), its own prompt and description, the Triggers and
Schedules whose agentRef is itself, and its memory settings, with v1's
tools (`self_config_get`, `self_prompt_update`, `self_memory_update`,
`webhooks_list`, `triggers_list`, `trigger_create|update|delete`,
`schedules_list`, `schedule_create|update|delete`). `approval` (`Always`,
`Unattended`, the default, or `Never`) adds an approval to the changing
tools on top of autonomy, never takes one away.

The add-on writes the change as itself, after asking kcp whether the
agent's identity holds the scope's verb (`prompt`, `triggers`, `memory`)
on `agents/self-configuration` of its own Agent, which the add-on grants
from the spec. The identity is never given `update` on its Agent nor
`create` on Triggers: RBAC cannot say which fields a token may write, nor
scope a create by name, and a harness on an edge holds that token. A
Trigger or Schedule the agent creates is owned by its Agent and annotated
`agents.ai.railgrid.ai/created-by-agent`. Each change is in the turn's
tool-call ledger; the object changed carries
`agents.ai.railgrid.ai/self-configured-by` (the turn), and the Agent's
`SelfConfigured` condition says the last change and its turn.

A harness agent reaches the same tools as an MCP server named `agent`:
the add-on's `mcp` resource through kcp at `RAILGRID_HUB_EXTERNAL_URL`,
with the agent's own token, its URL naming the turn. The identity holds
`create` and `list` on that resource only when it is a self-configuring
harness agent. A gated change applies only when a person approved that
exact call (the harness's permission prompt for the tool, with those
arguments) in that turn.

## Attachments

A file attached to a chat is uploaded with the `attachments` verb (25 MiB at
most; a PNG, JPEG or WebP image up to 8 MiB, a UTF-8 text, config, data, log,
or source-code file up to 10 MiB, any other file opaque) and kept as a draft
for a day: a receipt in
the assistant store (`PutAttachment`) and the bytes in the blob store. A
turn whose message names it (`turn`'s `attachments`) binds it to the
session, which keeps it until the session is deleted; at most 8 per message.
The bytes reach a model only while it is asked (the engine's
`Plan.Hydrate`), never the transcript or a checkpoint: an image is shown,
on the Chat Completions, Responses and Messages wires alike; a text file up
to 32 KiB is read inline; a larger one through `read_chat_attachment`, in
ranges; any other file is named and not opened. Only the uploader's turns
see the bytes: in a shared session, somebody else's turn is told a file was
attached, and nothing more. A harness agent receives the uploader's attached
files for conversational turns via the edge runner's `input-files-v1` staging
API: the files are materialized into the attempt's input directory (outside the
repository for local folder workspaces so git status stays clean) and their
paths are appended to the turn prompt. Every replica collects, every ten minutes,
what expired or lost its session, receipt first, then bytes
(`DeleteExpiredAttachments`).

## MCP App views

A tool of an `mcp` ToolConnection may name an MCP App (`_meta.ui.resourceUri`,
a `ui://` HTML resource of type `text/html;profile=mcp-app`). A call of it keeps
an app receipt on its tool item: the connection, the resource, and the size and
SHA-256 of the result the model got. Never the HTML. The chat shows a view under
such a call only when the add-on's operator reviewed that app:
`AGENTS_MCP_APP_APPROVED_DIGESTS` is a JSON object from ToolConnection name to
the lowercase SHA-256 of each reviewed HTML (`{"reports":["9f86d0..."]}`; empty,
the default, shows none). It is the add-on's configuration and never a
tenant's object.

The `mcp-app` verb takes one tool item of a session the caller can see. It
refuses a connection with no reviewed app before asking the server anything.
It then reads the resource again, now, as the agent's identity (only while the
agent names the connection and may `use` it, and only while a tool of the
server still names the resource). It hands the HTML out only when its exact
SHA-256 is a reviewed digest of that connection, together with the result
(re-hashed against the receipt) and the recorded arguments without
credential-like keys, each with its digest. Each refusal is its own reason:
`NotFound`, `NoAppView`, `ConnectionNotOnAgent`, `AppNotReviewed`,
`ResultChanged`, `ConnectionUnavailable`, `AppNotAdvertised`, `AppInvalid`,
`AppUnavailable`, `AppDigestNotApproved`.

The console checks every digest again over the exact UTF-8 strings before it
shows anything. It frames the app two levels deep: the hub's proxy document
(`/mcp-app-sandbox.html`, served by the hub with its own
policy) and the app as `srcdoc` inside it. Both frames are
`sandbox="allow-scripts"` only, so both are opaque origins. The bridge is
read-only: the app gets its HTML, the arguments, the result, the theme and its
container size, may ask for a height (clamped to 96–1600 px) and may ping. Every
other request (tools, resources, prompts, sampling, links, downloads, messages,
model context, display modes) is refused. A scripted app can still navigate its
own frame, so only reviewed apps are shown, and an app, its arguments and its
results must hold no secret: the key-name filter is limited.

## The public listener

Webhooks and chat services post with no credential kcp knows, and their
headers (the event, the signature) are the request. kcp does not route that:
the hub's public route to an add-on, the one the code add-on's GitHub sign-in
callback uses, is the `ui` resource proxied as a GET with the headers
dropped. So the add-on has a listener of its own, `AGENTS_PUBLIC_ADDR`,
which whoever runs it exposes (an Ingress, a tunnel) at `AGENTS_PUBLIC_URL`:

    POST /webhooks/{cluster}/{webhook}/{token}
    POST /channels/{cluster}/{channel}/{token}
    GET  /oauth/callback

The token is an HMAC over what it is for, the workspace and the name, keyed
by `AGENTS_INBOUND_KEY`, else by the add-on's kubeconfig; nothing stores it.
The reconcilers write the URLs into `status.url` (Webhook) and
`status.inboundURL` (Channel). A Telegram update must also carry the secret
token the add-on registered (`enable-inbound`), a Slack event the app's
signing secret signature. The listener acts as the add-on in the workspace
the path names.

## Talking on a Channel

What people write on a Channel reaches `package chat`, from the public
listener (Telegram, Slack) or the Discord gateway. A message becomes a Run
of the Agent that talks on the Channel, continuing the chat's session; its
answer goes back to the chat when the turn ends. A slash command is answered
in the chat at once, with no model:

| Command | |
|---|---|
| `/help` | the commands |
| `/inbox` | the agent's pending approvals and questions, newest first, numbered |
| `/approve [N]`, `/deny [N]` | decide on an approval (the only one pending, or number N); its turn resumes |
| `/answer [N] <text>` | answer a question; its turn resumes |
| `/cancel [N]` | stop one of the agent's active runs, as `runs/{name}/cancel` does |
| `/status` | the agent's model and how many requests wait |
| `/new` | the next message starts a fresh session |

An answer is the engine's `respond`, as the system, recorded as resolved by
`channel/<channel>:<sender>`.

**Discord** delivers messages over a gateway WebSocket only. A discord
Channel with a bot token, a usable spec and an Agent that talks on it has
one connection open, on the leader replica: the Channel reconciler opens it,
replaces it when the token changes, and closes it when any of that stops
being true (`GatewayConnected` on the Channel says which, and why a
connection was refused; a refusal is retried with backoff). Every connection
closes when the leader's term ends; the next leader opens its own. The bot
answers in a direct message, where it is mentioned, and in the Channel's
`spec.target` channel; the reply goes to the Discord channel the message came
from. The application needs the privileged MESSAGE CONTENT intent.

**OAuth** connects a Slack channel without a pasted token. `authorize`
answers the sign-in URL; Slack sends the person back to
`AGENTS_PUBLIC_URL/oauth/callback`, which exchanges the code and writes the
bot token into the Secret `spec.secretRef` names, under `token` (created,
labelled `railgrid.ai/owner: ai`, when it is not there). The OAuth app is the
Channel's own (`client_id`, `client_secret` in its Secret) or the operator's
(`AGENTS_SLACK_OAUTH_CLIENT_ID`, `AGENTS_SLACK_OAUTH_CLIENT_SECRET`).
`spec.config` may set `oauthScopes` (comma-separated; default
`chat:write,channels:history,groups:history,im:history`), `oauthAuthorizeURL`
and `oauthTokenURL`. The state is signed with the inbound key and lasts 15
minutes. Writing the Secret is what the `create` and `update` verbs on the
export's Secrets claim are for. Slack bot tokens do not expire, so
nothing refreshes them.

## Credentials

A Channel's Secret is in namespace `default`, labelled
`railgrid.ai/owner: ai` like every assistant credential: an export claims
Secrets once, with one selector, and the agents export reads the same keys
the ai add-on's resolver needs for the Models an Agent runs on. `token` is
the bot token or SMTP password, `signing_secret` Slack's signing secret.
The export may create and update such Secrets, not delete them: a
channel's OAuth sign-in writes its token into the Secret the Channel names.

## Storage

`AGENTS_DATABASE_URL` (Postgres, the same database as the assistant store):
`store/postgres` holds memory notes, webhook deliveries, run inputs and options and which
session each chat continues; the assistant store holds sessions, turns,
transcripts and approvals. Without it both are in memory: one replica that
forgets on restart.

Attachments' bytes, and what repository runs hand back, are in the blob
store, `AGENTS_BLOB_STORE`: `file` (the
default) keeps them under `AGENTS_BLOB_DIR` (default a directory of the
system's temporary one), for one replica; `s3` in a bucket every replica
reaches, configured as the code add-on's store is (`AGENTS_S3_ENDPOINT`,
`_BUCKET`, `_REGION`, `_PREFIX`, `_ACCESS_KEY_ID`, `_SECRET_ACCESS_KEY`,
`_USE_SSL`, `_CREATE_BUCKET`; without keys, the AWS chain).

## The engine seam

`engine/` is the one place the assistant engine is mounted:

- `engine.Engine` is what the add-on calls: `Start(StartRequest)` (a turn in
  a session of the Agent, idempotent by client request id), `Interrupt` (a
  Run's cancel) and `Verbs()` (the engine's verbs, served next to the
  add-on's own).
- `engine.Hooks` is what the engine calls: private-by-default session visibility,
  `PrepareTurn` (the Agent's spec as a `TurnPlan`: model and fallbacks,
  system prompt, skills, tool connections and approvals for the kind of turn,
  memory notes, limits, a workspace reader and the Agent's token, after a
  live `use` check), `OnTurnStatus`/`OnTurnWaiting`/`OnTurnEnd` (the turn
  projected onto its Run, a request announced on the Run's channel, the
  answer delivered once).
- `engine.Adapter` is the assistant engine with those hooks; `plan.go` turns
  a `TurnPlan` into the engine's `Plan`. `serve.go` builds it on every
  replica, on the assistant store, with the model runtime, and runs its
  recovery of turns whose worker died every 10s.

## Running it

| | |
|---|---|
| `make build-agents` | `bin/railgrid-agents` |
| `make agents-init ADDON_KUBECONFIG=...` | install into the add-on workspace and write the server's kubeconfig |
| `make agents-dev-init` | the dev loop's: install as kcp's admin and bind it in the dev user's workspaces (after ai and edges) |
| `make run-agents` | serve on :8089 (what kcp forwards) and :8093 (the public listener), on the dev Postgres |
| `make docker-build-agents` | the image (`deploy/Dockerfile.agents`) |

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

| Variable | |
|---|---|
| `RAILGRID_PROVIDER_KUBECONFIG` | the server's kubeconfig, which `init --write-kubeconfig` wrote |
| `PORT` | what kcp forwards to (8089) |
| `AGENTS_DATABASE_URL` | Postgres; empty keeps everything in memory |
| `AGENTS_PUBLIC_ADDR`, `AGENTS_PUBLIC_URL` | the public listener, and the address it is reached at from outside |
| `RAILGRID_AGENTS_STUDIO_SEARCH_URL`, `RAILGRID_AGENTS_STUDIO_BROWSER_URL` | a SearXNG and the MCP endpoint of a Playwright MCP browser the operator runs; each also takes a bearer token in `..._SEARCH_TOKEN` / `..._BROWSER_TOKEN` if it asks for one. Unset, every Studio runs that service as an Instance of its own (`pkg/addons/apps/backend`) |
| `AGENTS_MCP_APP_APPROVED_DIGESTS` | the MCP App HTML an operator reviewed, by ToolConnection and SHA-256 ([MCP App views](#mcp-app-views)); empty shows none |
| `AGENTS_INBOUND_KEY` | the key of the public URLs' tokens; default derived from the kubeconfig |
| `RAILGRID_AGENTS_TLS_CERT_FILE`, `_KEY_FILE` | TLS for what kcp forwards |
