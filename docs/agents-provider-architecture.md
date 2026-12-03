# Agents provider — standalone skeleton design

Status: **Substantially implemented (2026-07-30). Chat with a tool loop
(core/web/github/mcp/edges), named model credentials, autonomous cron/heartbeat
firing, event-trigger webhooks with filters, sub-agent delegation, an approvals
inbox (portal + channel) with **durable pause/resume**, a **runs API with
step-level traces**, server-push events, run cancellation, channels in/out
(Telegram/Slack/Discord), OAuth connections, USD budgets, and a durable
Postgres store are built. Not built: the file workspace (needs the
infrastructure provider), context compaction, evals, and the hardening items in
[Implementation status](#implementation-status). Not yet driven end-to-end
against a running hub — integration bugs expected.**
Author: 2026-07-12 (status updated 2026-07-30)
Related: [`agents-provider-research.md`](./agents-provider-research.md) (the
research this design follows from), [`providers.md`](./providers.md),
[`mcp-architecture.md`](./mcp-architecture.md),
[`app-studio-template-sandboxes.md`](./app-studio-template-sandboxes.md)
(sandbox-runner deprecation the `agent-workspace` Template follows from),
`providers/quickstart/` (skeleton), `providers/app-studio/store/` (store
pattern to mirror, not import).

## Summary

A standalone `agents` provider hosting long-running personal AI agents — a
server-side, multi-tenant OpenClaw alternative. A tenant chats with their
agent from the portal or their own messaging channels (Telegram/Slack), the
agent runs scheduled jobs and heartbeats on its own clock, notifies the user
proactively, uses tools (built-in web/GitHub/files families plus arbitrary
MCP connections), and keeps durable memory, sessions, and a file workspace.

**Hard dependencies: the railgrid hub and Postgres. Nothing else.** The provider
must be fully functional on a hub that has no infrastructure provider, no
app-studio, and no connected edges. It does not use the Kubernetes layer to
execute anything — agent runs are in-process LLM turns, and cron scheduling is
an internal Go loop, not CronJobs. Where other providers *are* present, the
agents provider detects them and lights up optional integrations (file
workspace, claude-code runner, edge tools); their absence degrades features,
never core function.

## Implementation status

As of 2026-07-12 the provider (`providers/agents/`) is partially built. The
resource model (all five CRDs + Tier 1 fields) is complete; execution is split
between per-request paths that work today and background/autonomous paths that
are not wired yet. The portal has four tabs: Agents, Activity (runs + approvals),
Connections (incl. toolsets), Models — an agent's schedules, triggers, channels,
and tools are edited inside the agent, next to a live chat playground.

### Built and usable now

- **Provider skeleton** — boots against a bare hub, registered in both Tiltfiles
  (port 8087), Helm chart, `init` bootstrap, portal micro-frontend.
- **Chat** — streaming (SSE) single-turn conversations on the Eino engine, with
  transcript + resumable run records in the store (in-memory backend; see gaps).
- **Named model credentials** — a `ModelCredential` object per endpoint,
  referencing the tenant Secret that holds the key; listed/created/deleted on
  the Models tab and assigned/reassigned per agent. This is what an agent uses
  to reach its provider (OpenAI-compatible today). A reconciler resolves the
  Secret and calls `GET {baseURL}/models`, so `status.conditions` — not a
  button somebody pressed once — is what says whether the credential works,
  and `status.models` — the **curated agent model candidates** from what the endpoint
  served — is what the portal's model picker offers.
- **Schedules / Triggers / Connections CRUD** — full create/list/delete of the
  `AgentSchedule`, `AgentTrigger`, and `Connection` CRs from their tabs.
- **Run now / Fire now** — execute a schedule's or trigger's task as the
  calling user *asynchronously*: the endpoint returns `202 {runID}` and the run
  is followed in Activity (a synchronous variant would hit proxy timeouts on
  long tool loops).
- **Budgets** — per-agent monthly token/USD caps, enforced before every run
  (chat, run-now, fire-now); blocks with a clear message when exceeded.
- **Channel notify (outbound)** — Telegram / Slack / SMTP delivery via the
  `channels` package, with a per-connection **Test** button that sends a real
  message.
- **Approvals inbox** — list + approve/deny API, surfaced in Activity and
  pushed to the agent's channel. Resolving an approval **resumes the paused
  run** (see Durable approvals below).
- **Background executor + reconcilers** — schedules fire **autonomously**. The
  provider reads its APIExportEndpointSlice (via `RAILGRID_PROVIDER_KUBECONFIG`)
  to discover the APIExport virtual workspace. A leader-elected
  multicluster-runtime manager (`controller_manager.go`, one reconciler per CR
  under `controller/`) watches `Schedule`, `Connection` and `Agent` CRs across
  all bound tenant workspaces: a Schedule reconcile decides whether it is due,
  claims the fire with an optimistic status update (multi-replica safe), and
  sleeps on `RequeueAfter` until the next planned time — no periodic list of
  every tenant. Fires execute through an **interface-based executor**
  (`executor` package: serializable `Job` + `Handler`; in-process worker pool
  today, deliberately swappable for a durable engine like Temporal later),
  with a Pending run row recorded before the job is queued. Includes
  timezone-aware cron, one-shot wakeups, quiet heartbeats (notify only when
  actionable), disable-after-5-failures, and per-job watchdog timeouts. The
  only timer left (`AGENTS_SCHEDULER_INTERVAL`, ~30s) re-reads the endpoint
  slice and runs the stranded-run recovery sweep over Postgres.
- **Background notify** — output/failure of background runs is delivered to the
  agent channel named by the schedule/trigger's `channelRef`, else the agent's
  primary channel (`spec.channels[]`).
- **Webhooks (inbound)** — a `Webhook` owns one HMAC-tokenized URL
  (`status.webhookPath`, minted by the Webhook reconciler with the same
  derivation and `/services/providers/agents/webhooks/triggers/` prefix a
  trigger URL used to have, so a Webhook created under an old trigger's name
  answers the URL already pasted into GitHub). External `POST`s need no tenant
  auth. Any number of `Trigger`s route from one webhook by naming it in
  `spec.webhookRef`; every delivery is offered to each of them, and each
  judges it with its own pause switch, filter and task — one ROUTE per
  trigger, outcome `fired` (with its Run), `filtered` (with the failing key),
  `suspended`, `disabled`, `noTask` or `failed`. The sender gets 202 with
  `{deliveryID, status, reason?, routes}` unless a route failed (503, the
  only case a redelivery recovers anything); a delivery nobody routes from is
  `unrouted` and still acked. The webhook's `status.routes` lists the
  triggers naming it. Every fired route runs in its own session
  (`trigger:<name>/<delivery id>`, GitHub's `X-GitHub-Delivery` when present):
  events are independent work, and one session per trigger made each firing
  replay every earlier payload until the harness request outgrew the runner's
  2MiB limit. After five consecutive failed runs the provider sets the
  trigger's `status.disabledReason` and its route answers `disabled`; the
  Automation tab's Enable action (the `enable` verb) clears it once the cause
  is fixed.
- **Webhook delivery sink** — every authenticated POST to a webhook's URL is
  recorded ONCE (`agents_webhook_deliveries`) with all of its routes and a
  rollup outcome: `fired` if any route fired, else `failed` if any failed,
  else `unrouted` if there were no routes, else `filtered`. A bad token is not
  recorded — it is unauthenticated traffic. The sink is keyed by the
  webhook's UID (a recreated webhook starts clean, and the Webhook finalizer
  `agents.railgrid.ai/webhook-deliveries` purges it on delete), scoped to the
  workspace rather than an agent, and capped per webhook by the Webhook's
  `spec.deliveryRetention`, defaulting to the operator's
  `AGENTS_TRIGGER_DELIVERY_RETENTION` (200); `0` keeps nothing. Headers are
  kept minus hub/transport plumbing, with credential-looking values
  (`X-Hub-Signature-256`, anything named key/token/secret/auth) stored as
  `[redacted]`; the body is kept up to the 64 KiB read limit unless the
  Webhook says `spec.recordBodies: false`, which keeps headers, the extracted
  coordinates and every route's verdict but no payload. Anyone who passes the
  data-plane gate for the Webhook (`get`) can read its sink, bodies included;
  that is the switch for a sender whose payloads carry secrets or personal
  data. The inbound POST routes from the Webhook's reconciled `status.routes`
  (one GET per routed trigger, not a LIST of the workspace's triggers), and
  before routing it looks the sender's delivery id up in the sink: a route
  that already fired for that id — a redelivery after a 503 from another
  route failing — is carried forward with its earlier Run instead of fired
  again. `status.lastReceived` and `status.lastDelivery` summarise the newest
  delivery on the webhook (`{time, outcome, reason, deliveryID, routed,
  fired}`) and on each routed trigger (its own route outcome), written after
  the sender was answered as a merge patch of those two fields on the status
  subresource (so a reconciler writing `routes` or `Validated` at the same
  moment is not reverted) and coalesced (at most once a minute for a run of
  deliveries with the same outcome and reason), so "the filter drops
  everything" no longer looks like "nobody calls the URL". Read through
  `webhooks/{name}/deliveries` (list,
  narrowed by `outcome` or `trigger`, or one entry whole by id) and shown on
  the portal's Webhooks page, which refreshes on the `webhook-delivery` push
  event (published once per agent whose trigger was routed, carrying only
  that agent's routes, since every event stream is per agent).
- **Filter tester and replay** — `triggers/{name}/evaluate` dry-runs a
  candidate filter against a delivery recorded on the trigger's webhook (or a
  spelled-out request) with the one matcher the webhook uses
  (`internal/triggerfilter`), answering per key: wanted, what the delivery
  carried, matched or not, and whether the key is one the matcher knows. The
  trigger edit form re-evaluates the filter being typed against a picked
  delivery after a short debounce and paints each key green or red.
  `webhooks/{name}/run` re-feeds a recorded delivery (`{"deliveryID"}`) to
  every routed trigger, or injects a sample (`{"headers", "body"}`), and
  records it as a fresh delivery (`replayOf` set on a replay). A replayed
  route runs in a session of its own rather than continuing the original
  run's transcript: it is "run it again", not "carry on".
  `triggers/{name}/run` with `{"deliveryID"}` replays it through that one
  trigger only — pause switch and filter included — recorded as a sink row
  whose only route is that trigger.

- **Tool loop** — agents call tools mid-conversation via a real tool-call loop
  in the engine (bind → call → observe → continue, bounded by
  `limits.maxToolTurns`, default 16). Families shipped:
  - `core`: `memory_save/list`, `schedule_create`/`schedule_update`/
    `schedule_delete`/`schedules_list` (cron/wakeup — agents schedule and
    re-schedule *themselves*; update/delete are scoped to the calling agent's
    own schedules), `notify`, `ask` (posts a question to the inbox + channel).
  - `self` (not a grant — on whenever `spec.selfConfiguration.enabled`):
    `self_config_get`, `self_prompt_update`, `self_memory_update`,
    `webhooks_list`, `triggers_list`, `trigger_create`/`trigger_update`/
    `trigger_delete`, each present only for a scope in
    `spec.selfConfiguration.scopes` (`Prompt`, `Triggers`, `Memory`; empty =
    all). Trigger tools are scoped to the calling agent's own triggers, and a
    created trigger always drives the caller. `spec.selfConfiguration.approval`
    (`Unattended` default, `Always`, `Never`) adds the mutating tools to the
    run's `requireApproval` on top of autonomy; it can only add gates. The tool
    policy, autonomy, budget, limits, backend, delegates and the block itself
    are never self-configurable. Changes are stamped with
    `agents.railgrid.ai/self-configured-by-run` and apply from the next run.
    Spawned workers never get the family. A harness-backed agent reaches the
    same tools, plus the schedule tools, as a per-launch MCP server (see
    `docs/edge-harness.md`, "The agent's own MCP server").
  - `web`: `web_fetch` (SSRF-guarded at dial time — blocks private/loopback,
    defeats DNS rebinding) and `web_search`, backed by a `websearch`
    Connection speaking either a **self-hosted SearXNG instance** (no API key —
    the `searxng` infrastructure Template provisions one per tenant) or the
    Brave API. See [`agent-web-access.md`](./agent-web-access.md).
  - `mcp`/`github`: any `mcp` connection is dialed via the official MCP Go SDK
    and its tools exposed as `<connection>__<tool>`; a `github` connection with
    a PAT gets the hosted GitHub MCP server's full toolset with zero config.
  Per-trigger policy applies (tools are wired explicitly; an agent with nothing
  wired gets only `core`). **Every** tool — including MCP/edges tools, which
  expose only the rich executor — passes through one wrapper that gates
  approvals and writes the audit row, so no tool can dodge either. Calls render
  live in chat (`tool_start`/`tool_end`) and replay in the run trace.

- **Channel inbound** — chat with an agent *from* Telegram/Slack. Each
  messaging connection gets an HMAC-tokenized inbound webhook (**Inbound**
  button on the Connections tab; Telegram is registered automatically via
  `setWebhook`, Slack shows the URL to paste into Event Subscriptions).
  Messages route to the agent whose *notify* dropdown points at the connection
  (override: connection config `agent`), run with the full interactive
  toolset, and reply in the same chat. Loop protection (bot messages ignored),
  configured-chat-only security, and `/new` + `/status` session commands.

- **Approvals + questions over the channel** — approval requests push to the
  agent's channel; `/inbox` lists pending items, `/approve N` / `/deny N`
  resolve approvals (which **resumes the paused run**), `/answer N <text>`
  answers agent questions from Telegram/Slack/Discord. For a question group,
  the channel records the whole reply as free text and passes it to the run.
  Use the portal to answer or skip each prompt separately and save structured
  answer history.
- **Durable approvals (pause/resume)** — a gated tool call raises an engine
  *interrupt*: the loop stops, the conversation + un-executed calls are
  serialized into the run's `checkpoint`, and the run parks in
  `PendingApproval`. Approving resumes the loop in place and executes that call
  with the **exact arguments the user saw** (one approval = one call, bound to
  its run); denying feeds a refusal observation back so the model can react.
  Resumed runs that hit another gate check-point again.
- **Runs API + traces** — runs are objects: listing them, reading one and
  watching one are kube calls (Pillar 1), narrowed server-side by the
  `agents.railgrid.ai/agent` label. What is not on the object is the `trace`
  verb: `GET …/runs/{id}/trace` returns the step-level trace (each tool call's
  args, result, outcome, duration — secrets redacted), the answer,
  pending-approval state and delegated children. For harness-backed runs it
  also returns a live, bounded runner cleanup observation; an older or
  unreachable runner reports unknown without making the trace unavailable.
  `POST …/runs/{id}/cancel`
  aborts a live run and `GET …/runs/{id}/wait` long-polls one to a settled
  phase, for a caller with no watch to hold.
- **Server-push events** — the `events` verb (SSE) streams one agent's run phase
  changes and inbox activity, so the portal reflects background work without
  polling.
- **Durable background execution** — an unattended run survives a restart: the
  request is a `Run` object, not a job in memory, and the leader claims and
  executes it whenever it comes back. There is no periodic tick anywhere in the
  provider; virtual-workspace endpoints are rediscovered on demand.
- **Long-term memory injection** — saved notes are injected into every run's
  system context (bounded by `spec.memory.maxNotes`), so recall no longer
  depends on the model choosing to call `memory_list`.
- **Trigger filters** — `spec.filter` gates webhook deliveries on `eventType`
  (platform header or body `type`/`action`), `action` (body `action`),
  `repository` (body `repository.full_name`), `match` (payload substring), and
  `header.<name>`; the first three take a comma-separated any-of list.
  Filtered deliveries are acked, not run — and recorded in the webhook's sink
  with the failing key (see "Webhook delivery sink" above). Any other key is
  ignored by the matcher (fail-open, so a filter written for a future source
  never blocks every event); the Trigger reconciler reports it as
  `Validated=False/UnknownFilterKey` and the MCP write tools refuse it. The
  portal offers two flavours: a generic filter edited as `key=value` lines,
  and, on a `github` webhook, an event catalog with action and repository
  fields that write those keys; both re-evaluate the filter against a
  recorded delivery as it is edited.
- **Sub-agent delegation** — the `delegate` tool: agents listed in
  `spec.delegates` can be handed a scoped task; the child runs through the
  same execution path with `parentRunID` lineage, its usage rolls into the
  parent's budget, fan-out is capped at 3 per run, and delegated runs cannot
  delegate further (depth 1).
- **OAuth connections** — `auth: oauth` with GitHub/Google/Slack presets:
  bring your OAuth app (client id/secret), click **Connect**, authorize, and
  the callback stores access+refresh tokens in the connection Secret under
  the same `token` key the tool families read. The Connection reconciler
  refreshes tokens ~15min before expiry (requeued for each expiry, not
  polled). State is HMAC-signed (no server-side session).
- **Edges family** — the hub's aggregate MCP endpoint (kube clusters + SSH
  servers, MCPServer "default") exposed as `edges__*` tools, dialed as the
  calling user. Interactive runs only (background runs have no user token),
  and only where the request carried the user's bearer: the MCP class. The
  portal's chat is therefore the `chat` tool on the provider's own `/mcp`
  (`api/mcp_chat.go`) rather than the `agents/chat` verb — a verb carries no
  caller credential, so a chat run through it has nobody to dial the aggregate
  as. Both run the same turn (`chatTurn`); the tool streams the turn's events
  as MCP progress notifications and returns the terminal frame as its result.
  The tool is served only to direct callers of the provider's `/mcp` — the
  hub's service proxy stamps the resolved `X-Railgrid-User`, which the
  aggregate's federation never carries — so it is not on the federated
  surface: an agent run reaching the aggregate cannot call `agents__chat` to
  obtain another agent's interactive grant, and the tree cannot recurse.
- **Own MCP surface** — the provider serves `/mcp` (streamable HTTP,
  stateless, per-request identity), which the hub aggregate federates as
  `agents__*` tools. It covers the **whole configuration surface** — whatever
  the portal's settings screens can do, an MCP client can do:

  | Resource | Tools |
  | --- | --- |
  | Agents | `list_agents`, `get_agent`, `create_agent`, `update_agent`, `delete_agent` |
  | Schedules | `list_schedules`, `create_schedule`, `update_schedule`, `delete_schedule`, `run_schedule` |
  | Triggers | `list_triggers`, `create_trigger`, `update_trigger`, `delete_trigger`, `run_trigger` |
  | Webhooks | `list_webhooks`, `create_webhook`, `update_webhook`, `delete_webhook`, `list_webhook_deliveries` |
  | Toolsets | `list_toolsets`, `create_toolset`, `update_toolset`, `delete_toolset` |
  | Connections | `list_connections`, `create_connection`, `update_connection`, `delete_connection`, `test_connection` |
  | Model credentials | `list_model_credentials`, `save_model_credential`, `delete_model_credential`, `test_model_credential` |
  | Discovery | `list_tool_families` |

  Every mutating tool delegates to the same `apply*` helper as the REST
  handler (`applyAgentUpdate`, `applyScheduleCreate`/`Update`,
  `applyTriggerCreate`/`Update`, `applyToolsetCreate`/`Update`,
  `applyConnectionCreate`/`Update`, `applyCredentialUpsert`), so a change made
  over MCP is indistinguishable from the same change made in the portal:
  absent fields are untouched, list fields replace wholesale. Secrets are
  write-only on every tool — tokens and API keys can be set or rotated, never
  read back. Two things deliberately stay portal-only: the **OAuth Connect
  flow** (it needs a browser) and **resolving approval requests** (an agent
  must not be able to approve its own gated tool call). This is how an agent —
  or any MCP client on the aggregate — configures the whole system without the
  portal.

### Priority 0 — validate before building more

The whole stack builds, unit-tests pass, the Postgres backend is verified
against a live database, and every route boot-smokes. But the paths that
matter most have **never been driven against a running hub**: chat against a
real LLM, cron firing through the APIExport virtual workspace, the Telegram
round-trip (chat → tool → approval → `/approve` → retry), GitHub-MCP tools,
and the OAuth callback. Several depend on RBAC/VW behavior not verifiable in
isolation — does the provider SA read its own `APIExportEndpointSlice`, do the
`secrets` permission claims flow through the wildcard VW, does the hub forward
anonymous `/webhooks/*` and `/oauth/callback` with headers stripped. **An
end-to-end test session is expected to surface integration bugs, and fixing
those outranks new features.**

### Not yet implemented — functional (designed, no code)

1. **Files family + agent workspace (M9).** Blocked *outside this provider*:
   needs the `agent-workspace` Template in the **infrastructure provider** (PVC
   + file-access pod + Template-declared dataplane subresources — the
   sandbox-runner successor). The agents-side `files` tool family is small once
   that exists. Also blocks the claude-code runner.
2. **Context compaction.** No `/compact` and no automatic summarize-and-truncate
   — long-lived channel sessions will overflow the model window; `/new` is the
   only relief today. The `compaction` model purpose exists for this and is
   still unread.
3. **claude-code runner.** Only the in-process Eino loop exists. `spec.runner`
   was **removed from the schema** (it was a silent no-op); re-add it with the
   runner, which needs the workspace PVC (item 1) plus a `Runner` interface
   extraction.
4. **Evals / datasets.** No analog to LangSmith datasets or OpenAI trace
   grading. The run trace (steps + args + results) is now recorded, which is
   the substrate an annotation→dataset flow would build on.
5. **Cross-tenant skill sharing.** Workspace-local `Skill` packages and per-agent
   activation are implemented (see Conversation inputs below). Publishing skills
   across tenants remains deferred.
6. **Native Gemini/Vertex.** `llm.BuildModel` implements only the
   OpenAI-compatible path (covers OpenAI, Anthropic-compat, OpenRouter).
7. **Agent config versioning/drafts.** CR edits are live immediately; the field
   standard (Agent Builder versions, Copilot Studio publish, Dify app versions)
   is draft→publish with rollback.

### Not yet implemented — hardening (works, rough edges)

8. **At-rest encryption.** Message/memory content is plaintext in Postgres (the
   columns exist; the app-studio-style key wiring isn't ported).
9. **Retry backoff.** An unattended run (schedule, trigger, channel) refused
   before anything ran — the runner at capacity or not ready — is handed back
   to the queue instead of failed: the Run row and object go `Pending` with a
   `retryAt` (1m doubling to 5m) and a `retries` count, the Run reconciler
   wakes at `retryAt` and re-claims it, and the schedule's failure counter is
   left alone until an attempt settles. `schedule.spec.retry.maxAttempts`
   bounds it (default 24; triggers and channels use the default). Only a
   runner refusal flagged retryable with no receipt qualifies (`api/retry.go`);
   a turn that ran and failed, a transport error on Start, and LLM 429/5xx are
   still terminal, and a run-now from the portal (attended) is never retried.
   The runner has one slot, so a queue that wakes on one timer is a herd: all
   dispatched, one wins, the rest refused again with a longer wait, and the
   slot idle in between. Two things pace the queue at the runner's rate
   instead: a refused run's `retryAt` is staggered 15s per run already queued
   ahead of it, and when a run on the agent finishes, the oldest queued run's
   `retryAt` is moved to now (`wakeNextQueued`) — one run, not all, because
   waking them all is the herd again.
10. **Inbound hardening leftovers.** Slack signature verification, Telegram
    secret tokens, per-event de-duplication, and payload quarantine are built
    (see [`agents-multi-channel.md`](./agents-multi-channel.md#inbound-verification-de-duplication-and-quarantine)).
    Still open: the dedup set is per process (multi-replica durability via
    the store's run idempotency index), **trigger webhook idempotency**
    (`AgentTrigger` deliveries have no platform id to key on), **inbound
    email**, and **multi-chat routing** (one connection = one configured chat,
    with no per-user identity inside it).
11. **Per-tool grant granularity.** Grants stop at family/connection: granting
    `mcp` + a connection exposes every tool that server discovers, and the
    aggregate railgrid endpoint is all-or-nothing for interactive runs. There is
    also no cached tool inventory, so every run re-dials each MCP connection
    serially.
12. **Executor durability + fairness.** The in-process pool is 4 workers
    globally (not per-tenant) and has no persistence across restarts. A full
    queue no longer drops jobs — `Submit` waits on the caller's context and
    returns `ErrQueueFull` (503 + `Retry-After` on webhooks) — but the queue
    itself is still in memory.

### Milestone mapping

Built: M1 (skeleton), M2 (chat + store + **Postgres**), M3 (schedules + **cron
firing**), M4 (connections + **tool loop**: core/web/github/mcp/edges), M5
(inbox + **delegation** + channel approvals), M6 (channels + **inbound chat**),
M7 (triggers + **webhooks** + **OAuth**), M8 (**token budgets**). Not built:
M9 (workspace/files), the claude-code runner, and the hardening items above.
The [Milestones](#milestones) section lists the full plan.

## Design rules

1. **Own everything.** Own Postgres schema, own tenant credential Secrets,
   own memory store, own scheduler, own tool implementations. No imports from
   `providers/app-studio` or `providers/infrastructure` (mirror their
   patterns; do not link their modules).
2. **No k8s execution path in core.** The default runner executes the agent
   loop inside the provider process. Compute- and storage-backed capabilities
   (claude-code runner, `agent-workspace` filesystem) are optional plugins
   that only register when the infrastructure provider is installed.
3. **Optional capabilities are discovered, not assumed.** At startup (and
   periodically) the provider probes the hub catalog for `infrastructure`
   (workspace + compute runner) and for tenant `MCPServer` resources (edge
   tools). Absent → those tool families and runners simply don't register.
4. **Objects are kcp; the backend serves verbs.** `Agent`, `Schedule`,
   `Connection`, `Toolset`, `Trigger` and the tenant's credential Secrets are
   bound APIs in the tenant's own workspace, so every reader and writer —
   the portal, `kubectl`, another provider, the agent's own self-management
   MCP tools — goes to kcp for them. The provider's own HTTP surface carries
   only what kcp cannot answer: a chat turn, a run and its cancellation, a
   connection test, an OAuth authorize, a webhook delivery. This is the
   provider contract's Pillar 2/3 split, and it replaced an earlier rule
   ("all are REST first") that had the provider relaying CRUD the hub could
   not authorize per resource.

   The consequence is that **there are two writers and no gatekeeper between
   them.** Anything that must be true of a stored object regardless of who
   wrote it is a reconciler's `Validated` condition, not a check in a
   request handler; a handler-side check is a convenience for whoever is
   typing, and is mirrored in the portal for the same reason.
5. **Trigger-scoped trust.** What an agent may do depends on who is watching.
   Interactive chat can unlock risky tools behind approvals; scheduled,
   heartbeat, and wakeup runs default to read-only + notify-first. This is
   the primary prompt-injection mitigation: unattended runs read untrusted
   web/email content, so they don't get write-capable tools by default.

## APIExport resources (`agents.railgrid.ai`)

| Kind | Purpose |
|---|---|
| `Agent` | The persistent assistant: persona/system prompt, model profile refs (per purpose: `chat`, `background`, `compaction`), memory policy, tool grants (connection refs + toolset refs + built-in families) with per-trigger policy, limits (max tool turns, per-run timeout), **budget** (rolling token/USD cap), **`channels`** (named messaging bindings, one primary), **`autonomy`** (`suggest`/`ask`/`auto` — enforced at toolset assembly), and **`delegates`** (agent names this agent may spawn as sub-agents) |
| `Connection` | A named credential to an external system: `type` (`github`, `mcp`, `websearch`, `http`, `telegram`, `slack`, `smtp`), **`auth`** (`secret` default, or `oauth`), `secretRef` to a tenant-workspace Secret, non-secret config (base URL, allowed hosts, channel/chat IDs). For `auth: oauth`, an `oauth` block (provider, scopes) and a provider-run callback mint + refresh the token into the Secret. Connections turn tool families and channels on per agent |
| `ModelProviderConnection` | A reusable provider account (endpoint, provider, Secret reference) shared by model bindings. Owns connection readiness, discovery, and provider-created Secret lifetime. See [connection lifecycle and migration](agents-model-provider-connections.md). |
| `ModelCredential` | A selected model using `spec.connectionRef` and `spec.model`, or a harness identity. Legacy direct endpoints migrate automatically. Historically, a named model endpoint an agent runs on: `provider` (`openai-compatible` / `openai`), `baseURL`, a default `model` id, `secretRef` → the tenant Secret holding the API key, and `secretKey` (default `apiKey`). Status is the source of truth: `SecretResolved` (the Secret exists, carries the key, and is labelled `railgrid.ai/owner: agents`), `Reachable` (`GET {baseURL}/models` answered), `Ready` (both), plus `models` (the ids the endpoint served, ≤500), `lastProbeTime` and a bounded `lastProbeError`. The reconciler also makes the credential an owner of the labelled Secret it resolves, so deleting the credential — from the portal, MCP or kubectl — garbage-collects the Secret instead of leaving stale keys for the next credential of that name to inherit. Agents name one in `spec.models[purpose]` and `spec.modelFallbacks` |
| `AgentSchedule` | Time-based firing. `type: cron \| wakeup \| heartbeat`; cron spec (5-field) + **`timeZone`** (IANA name, like `CronJob.spec.timeZone`; default UTC) + task prompt (cron) or standing checklist ref (heartbeat) + `agentRef` + retry policy + `suspend`. Status: `nextRun`, `lastRun`, `consecutiveFailures`, `disabledReason` |
| `Trigger` | Event-based firing — the non-time half of automation. `spec.webhookRef` (the Webhook it routes from) + `filter` (`eventType`, `action`, `repository`, `match`, `header.<name>`) + `task` + `agentRef` + `channelRef` + `suspend`. Status: `lastFired`, `lastRunID`, `consecutiveFailures`, `disabledReason`, `lastReceived` / `lastDelivery` (its own route outcome), and `Validated` (reasons include `MissingWebhookRef`, `UnknownWebhookRef`, `UnknownAgentRef`, `UnknownFilterKey`) |
| `Webhook` | One inbound URL and its delivery sink, routed 1:n to Triggers. `spec.source` (`webhook` / `github`, the sender flavour) + `displayName` + `deliveryRetention` + `recordBodies`. A Trigger from before this kind existed (no `webhookRef`) is migrated by the Trigger reconciler to a Webhook of its own name, so its URL — keyed by name — keeps answering. Status: `webhookPath` (the hub-relative URL, minted by the provider), `routes` (`[{name}]`, the triggers naming it), `lastReceived` / `lastDelivery` (rollup with `routed` / `fired` counts), `Validated`. A finalizer purges the sink on delete |
| `Toolset` | A shareable bundle of tool grants (families, connections, approval rules) many agents can link, so wiring is written once |
| `Skill` | Workspace-owned SKILL.md guidance and named supporting text resources. `Agent.spec.skills` explicitly enables qualified catalog identities; skill content never grants tool permissions. |

| `Run` | One execution of an Agent: the identity the platform authorizes, lists, watches and garbage-collects it by. `spec` (agentRef, trigger, sessionID, parentRunRef, sourceName, idempotencyKey, a bounded inputPreview) is written once and never edited; `status` (phase, message, owner, startedAt/finishedAt/deadlineAt, transcriptRef, usage) is the provider's alone. The object's NAME is the run id |

**A Run is a projection, not the record.** The transcript, the step-level tool
trace and the resume checkpoint stay in Postgres, keyed by the object's name —
high churn, unbounded, and of no interest to an API server. What is on the
object is what a tenant needs to ASK about a run without the provider relaying
it: which agent, what started it, what phase, when, and what it cost. That
split is the projection carve-out.

Nobody writes a Run's spec but the provider: a Run is the record of something
that happened, so "create a Run to start a run" would be a second way to start
work, racing the `run` verb that already exists. Deleting one is ordinary and
meaningful — it is how a tenant discards a run — and the finalizer turns that
into a purge of the rows behind it. An ownerReference to the Agent means
deleting an agent garbage-collects its runs, and each one's finalizer purges
its own rows on the way out.

**Inbox items stay Postgres-only,** under the same carve-out, and deliberately:
an inbox item is a pause in a run, it has the lifetime of that run, and giving
it a CR of its own would mean a second object whose deletion semantics have to
be kept in step with the run's for no gain in what a tenant can authorize.
They are addressed as verbs on the agent that raised them
(`agents/{n}/inbox`, `agents/{n}/inbox-resolve/{id}`), which is the object a
tenant can actually grant approval rights over.

Tenant-facing permission claim: `secrets` (tenant-scoped), and nothing else.
Three names, all under this provider's own prefixes:

| Secret | Written by | Why the provider touches it |
|---|---|---|
| whatever a `ModelCredential`'s `spec.secretRef` names (this provider's own writers default it to `railgrid-agents-model-<name>`) | the tenant (portal, kube client) | read, to call the model on the tenant's behalf — by the ModelCredential reconciler and by unattended runs |
| `railgrid-agents-conn-<name>` | **the provider** | the OAuth callback stores access + refresh tokens; the Connection reconciler generates the Telegram `secret_token` / Slack signing secret that make an inbound webhook verifiable |

There are no `serviceaccounts` / `clusterroles` / `clusterrolebindings` claims:
an agent's unattended identity is **minted by the hub**, scoped to the exact
Instances that agent references, and TTL'd — the provider never writes RBAC
into a tenant's workspace. There are no `tokenreviews` / `subjectaccessreviews`
claims either: service callers use the same data-plane verbs and the same two
gates as everyone else, so the provider runs no reviews of its own.

**Per-agent identity.** An interactive run acts as the human driving it. An
unattended one asks the hub for an identity of its own
(`provider-sdk/identityclient`), with rules built from what the agent actually
references:

- `get` on the **named** Instances its Connections and Toolsets point at, and
  `create` on those instances' declared `{resource}/{verb}` subresources —
  which is how the data plane expresses "may exec/proxy this one";
- `get` on the workspace's APIBinding for the instance API group and `use` on
  its default `MCPServer`: the two objects the provider reads on the agent's
  behalf to find out *where* to send a call. An agent wired to nothing still
  gets these, because resolving an endpoint is not access to anything.

What that replaced is worth stating, because it was the sharpest edge in the
provider: a ServiceAccount the provider wrote into the tenant's workspace with
its own claimed credentials, holding a ClusterRole that granted `get`+`list` on
*every* resource in `infrastructure.railgrid.ai`, with a token that never
expired and rules that were create-if-absent so a grant never shrank. That
token, read out of the workspace, reached any instance there — including a
browser instance holding live logins the agent was never wired to. The rules
are now re-stated on every refresh, so removing a Connection removes the access
it carried, and the Agent's purge finalizer revokes the identity outright
rather than waiting out a TTL.

### Autonomy and the approvals inbox

`Agent.spec.autonomy` sets the default posture — `suggest` (draft only, never
act), `ask` (act after approval), `auto` (act freely within tool policy) — and
the per-trigger `requireApproval` lists refine it per tool. Autonomy is applied
when the toolset is assembled: `suggest` rewrites the approval list to `*`,
`auto` clears it, `ask` keeps the grant's own patterns. A small exempt set
(`notify`, `ask`, `memory_*`, `wait`, `schedule_list`) is never gated — under
`suggest` an agent must still be able to reach the user.

When a gated call comes up, the tool wrapper raises an **interrupt** rather
than executing: the engine unwinds the loop, the api layer serializes the
conversation and the un-executed calls into the run's `checkpoint`, parks the
run in `PendingApproval`, and writes an **inbox item** carrying the run ID and
the exact requested arguments. The inbox is a single cross-agent queue of
pending approvals and agent questions, surfaced per agent by the `inbox` verb,
merged in Activity, and pushed to the agent's primary channel.

Resolving it (portal button or channel `/approve`) **resumes the checkpointed
run in place**: the run is claimed (so a double-approve can't run it twice),
the loop rehydrates from the checkpoint, and the approved call executes with
the arguments the user actually saw — an approval authorizes exactly one call
and cannot be replayed onto different arguments. A denial feeds a refusal
observation back so the model can adapt instead of failing. Runs resumed into
another gate check-point again. This is what makes unattended agents safe to
grant real tools.

### Sub-agent delegation

An agent runs a flat loop by default. `Agent.spec.delegates` lists other agent
names it may spawn; a `delegate` tool in the `core` family starts a child
run (trigger `delegation`, `parentRunID` set) against the named agent
with a scoped task, streams its result back, and counts its usage against the
parent's budget. Eino's ADK/DeepAgent provides the sub-agent primitive; the
provider adds the run lineage and budget rollup. Depth and fan-out are bounded
by provider limits to keep a delegation tree from runaway spend.

## The route surface

Everything a tenant can ask this provider to DO is one shape — a kcp custom
subresource on the agents APIExport, reached on the hub's kcp front door:

```
/clusters/{clusterID}/apis/agents.railgrid.ai/v1alpha1/{resource}/{name}/{verb}[/{tail}]
```

`provider-sdk/serve` assembles the server from the closed list of Pillar 2
route classes, so the layout is not this provider's to invent:

| Path | Class | What |
|---|---|---|
| `/healthz`, `/readyz` | (c) | liveness; virtual-workspace readiness |
| `/mcp`, `/mcp/sse` | (b) | the MCP projection the hub's aggregate federates |
| `/clusters/{id}/apis/…/{resource}/{name}/{verb}` | (a) | every tenant verb, as the shard forwards it; kcp authorized the verb, the gate reviews visibility for the stamped caller |
| `/oauth/callback`, `/oauth/providers` | (d) | the browser OAuth popup flow |
| `/webhooks/triggers/…`, `/webhooks/channels/…` | (g) | signed inbound hooks |
| everything else | — | the portal bundle |

There is no `/api/*` and no `/s2s/*`. `serve.New` refuses to register the
first; the second was deleted rather than moved, and why is the interesting
part.

### The verbs

| Resource | Verb | Method | Notes |
|---|---|---|---|
| `agents` | `chat` | POST | one assistant turn, streamed (SSE) |
| `agents` | `run` | POST | start an unattended run |
| `agents` | `sessions` | GET | list chat sessions |
| `agents` | `session` | GET, PATCH, DELETE | `…/session/{sessionID}` — read/update chat model preferences, or erase the transcript and preferences |
| `agents` | `messages` | GET | one session's transcript |
| `agents` | `usage` | GET | this agent's cost/token/latency rollups |
| `agents` | `inbox` | GET | this agent's pending approvals and questions |
| `agents` | `inbox-resolve` | POST | `…/inbox-resolve/{itemID}` |
| `agents` | `events` | GET | this agent's activity, streamed (SSE) |
| `modelcredentials` | `test` | POST | probe the credential with a real chat round-trip; optional body `{"model": "<id>"}` probes that curated model candidate instead of the saved one |
| `modelcredentials` | `discover` | POST | list the curated agent model candidates the credential's endpoint serves, and refresh its status |
| `runs` | `trace` | GET | the run's step trace and answer (Postgres) |
| `runs` | `wait` | GET | block until the run settles |
| `runs` | `cancel` | POST | ask a run in flight to stop |
| `connections` | `test` | POST | send a test message |
| `connections` | `enable-inbound` | POST | register the inbound webhook |
| `connections` | `authorize` | POST | start the OAuth flow |
| `schedules` | `run` | POST | fire now |
| `schedules` | `enable` | POST | clear `status.disabledReason` and the failure count after repeated failures disabled it |
| `triggers` | `run` | POST | fire now (an arbitrary JSON payload bypasses the filter); `{"deliveryID"}` replays a delivery of its webhook through this trigger only |
| `triggers` | `enable` | POST | clear `status.disabledReason` and the failure count after repeated failures disabled it |
| `triggers` | `evaluate` | POST | dry-run a filter against a delivery recorded on the trigger's webhook, or a spelled-out request, per key |
| `webhooks` | `deliveries` | GET | the sink, newest first (`?limit=&outcome=&trigger=`); `…/deliveries/{id}` one entry whole |
| `webhooks` | `run` | POST | feed a recorded delivery (`{"deliveryID"}`) or a sample (`{"headers", "body"}`) to every routed trigger; answers like the inbound POST |

Every one of them is declared under `spec.export.resources[].verbs` on the
CatalogEntry — on the resource it is served on — in
`manifest.yaml` and the chart's copy. A Go test compares the two files
textually and both against the route table, because a verb that is served but
not declared cannot be granted to a workload identity, and one that is declared
but not served mints a capability whose calls 404.

### Attended chat questions

An attended `chat` MCP call can complete with `done`, fail with `error`, or
return `approval_required` when the run pauses. A pause ends the current
response stream while the run waits. Top-level API-backed chat pauses on
`ask` by default. Codex and Claude Code can also pause for clarification.
Background `ask` calls post to the inbox and let the run continue.

For `approval_required` with `data.kind: "question"`, use
`data.question` for a text prompt or `data.questions` for prompts with
stable IDs and optional choices. Submit the reply to the agent's
`inbox-resolve` subresource:

```text
POST /clusters/{clusterID}/apis/agents.railgrid.ai/v1alpha1/agents/{agent}/inbox-resolve/{inboxID}
```

Use the frame's `data.inboxID`. Send `{"decision":"answer","response":"My reply"}`
for a text prompt. For a question group, send one value per question ID, using
`null` for an explicit skip:

```json
{"decision":"answer","answers":{"location":"README","owner":null}}
```

A successful submission schedules continuation of the same run. Follow its
run events or reload the conversation for the eventual result.

### Chat model preferences

`GET agents/{name}/session/{sessionID}` returns `modelCredential` (empty means
inherit the Agent default), `selectedCredential`, `reasoningEffortByModel`,
`effortOptions`, and `defaultEffort`. The response exposes only the selected
credential's remembered effort. An explicit credential requires the caller's
`get` permission on that ModelCredential, in addition to access to the Agent.

`PATCH` accepts, for example,
`{"modelCredential":"fast-model","reasoningEffortByModel":{"fast-model":"low"}}`.
Only the selected credential's submitted effort can change; other remembered
values stay on the server and are restored when that credential is selected
again. An empty effort uses the model default. Preferences belong to the exact
organization, workspace, Agent, and session; they never update the Agent.
Admitted runs pin their own model settings.

Automatic Responses routing is limited to the official OpenAI endpoint. A
custom gateway uses Chat Completions by default unless an admitted run has a
pinned protocol. For Responses requests, an empty effort is omitted so the
model uses its own default. GPT-6 Luna no longer receives an implicit `none`;
an explicit effort, including `none`, is sent as selected.

A session may save preferences before its first message. The session list shows
the newest 100 conversations and newest 100 empty chats independently. Older
entries remain stored; after deleting visible drafts, reload to reveal older
drafts outside the displayed 100. Deleting any one saved empty chat frees a slot,
without silently evicting model choices from another open tab. Each scoped Agent can
store preferences for at most 1,024 session IDs; at the limit, existing entries
remain editable but new entries receive HTTP 429. Deleting a session removes
its preferences and frees a slot. `DELETE agents/{name}/session/{sessionID}` also
removes the transcript and generated title.

### Conversation inputs

Agents and App Studio use the canonical AgentKit rich composer, attachment
presentation, and command palette. Each provider supplies its own transport and
storage adapter. App Studio retains project-owned skills and filesystem assets;
Agents has a workspace library and explicit per-agent skill activation. The
shared Go parser/catalog and attachment format policy live in the provider SDK.

`Skill` is an ordinary workspace CR containing `spec.document` (SKILL.md) and
`spec.resources[]` (`name`, `content`). Packages are bounded to 512 KiB in total,
with a 32 KiB document and up to 64 supporting files of 64 KiB each. Invalid
packages produce bounded catalog warnings and cannot become runtime guidance.
The workbench supports create/edit/import/export/delete; provider-published
packages are read-only. `Agent.spec.skills: [{name: "workspace:example"}]` opts
that agent into the catalog identity for future chat and background turns. An
empty list exposes no skills. Selected turns pin the complete package digest,
including supporting resources. Guidance cannot expand tool policy or autonomy.
Provider-published packages are discovered with the caller or the existing
Agent-scoped identity. The hub checks its tenant, central identity record,
provider attestation, and current Agent UID for this read-only catalog access.

`GET agents/{name}/skill-catalog` returns effective availability and
`GET agents/{name}/skill-detail?skillID=...` returns guidance/resources. The
catalog and details require workspace library read permission in addition to
visibility of the Agent. The palette offers skills and provider resource
references; Plan/Review execution modes are not exposed by Agents.

`agents/{name}/attachments` accepts multipart uploads and lists receipts for a
session; its single-ID tail downloads or deletes an unbound draft. The server
checks tenant, current Agent UID, session, and uploader. Collection reads return
receipt metadata without loading blob bytes and reclaim up to 256 expired,
unbound drafts from the resolved workspace. Uploads become immutable when the
user message, Run, and attachment bindings are accepted atomically. Drafts
expire after 24 hours. Session/Agent cleanup removes their stored files.

Shared sessions retain attachment receipts with their originating uploader.
History from another uploader is metadata only for the current caller; byte
reads remain scoped to the original owner, session, and current Agent UID. If a
different actor approves or resumes a run, the provider drops that run's
attachment references and continues with metadata-only history. Caller
identity lookup happens before an inbox decision is changed or a run is claimed,
so a transient lookup failure leaves the decision available for retry. Denying
an approval needs no attachment lookup. Deleting a Run also invalidates its
session's compaction checkpoint before removing bound uploads. A session
generation fence rejects checkpoint writers that captured history before
deletion; fresh compaction uses the surviving transcript. Other sessions keep
their checkpoints.
Limits match App Studio: eight attachments / 50 MiB per turn, 8 MiB for readable
images, 1 MiB for readable text, and 25 MiB for an opaque file.

Attended chat continues through the existing MCP `chat` tool and accepts
optional `contentParts`, `skillRefs`, and `contextResources` alongside the legacy
message string. Receipts and selected identities are retained with the user
message; raw upload bytes and caller bearers are not checkpointed. Supported
images and small text are reopened for model invocations; larger text is read in
bounded ranges. PDFs and other opaque files are stored but their bytes are not
supplied for analysis. Resource selections retain coordinates and object UID,
are checked as the current caller when submitted, and grant no additional tool
access. Accepted coordinates remain quoted conversation context on continuation;
any later tool read uses its normal authorization checks.

Harness runners advertise `input-files-v1`. Supported images/text and skill
packages travel through the existing authenticated edge Service proxy, are
digest-checked, and are materialized in
attempt-owned directories; skill resource paths remain relative to their own
package. All enabled skill packages are available to the harness because it
does not use the model backend's lazy skill tools; a per-turn skill chip selects
guidance from that enabled set. Older runners retain plain-text and
coordinate-only chat for Agents with no enabled skills, and expose an explicit
unsupported state for file/skill inputs. This does not install skills into a
user's global harness configuration or alter its permission policy.

### Resource citations

An assistant reply links a platform object only when the conversation holds
evidence that the object was read. There is no workspace inventory and no
matching of names in prose: a name the agent never read stays plain text.

- **Evidence.** A provider MCP tool names the exact objects it read in
  `_meta.railgrid.sources` (build it with `provider-sdk/mcpsources`; the hub
  aggregate forwards it). Agents records the sources on the tool receipt. A
  resource the user attaches is re-read as the caller and recorded with its UID
  on the user message. Infrastructure (`get_instance`, `list_instances`), Edges
  (`list_edges`, `get_edge_status`) and Code (`list_repositories`,
  `list_connections`) emit sources today.
- **Reference.** Each object's reference is `o_` plus the first 12 hex digits
  of its UID (`resulttypes.ObjectCitationRef`, mirrored in
  `agentkit/resourceCitations.ts`). The engine lists the references with the
  tool result, and the attachment prompt lists the references for attached
  resources. The model writes a name it wants linked as
  `[checkout](#resource=o_1a2b3c4d5e6f)`.
- **Rendering.** The portal resolves a reference against the evidence in the
  loaded transcript and the provider's `spec.serving.ui.resourceRoutes`. An
  unknown, ambiguous (prefix collision), namespaced or unroutable reference
  renders as the plain name. Link text that does not contain the object's name
  is replaced with the name. Rendering reads no resources; the only request is
  one provider-catalog read per workspace while a transcript is visible.
- **Opening.** The link carries the cited UID as `expectedUID`. The host shell,
  not the chat, checks it when the destination opens
  (`portal/src/composables/useExpectedObjectCheck.ts`): it locates the object
  from the page's own route and the provider's declared resource route, reads
  it once as the viewer, and shows a notice above the page when the object was
  replaced (same name, different UID), deleted, or is not readable. Because the
  check runs on the destination, a click, a new tab, a copied link and a
  bookmark are all covered, and a provider cannot claim or suppress the notice.
  Cross-provider navigation accepts `expectedUID` only when it is well formed.
  The destination also carries `fromAgentThread=<agent>/<thread>/<message>`,
  so the host's back link returns to the citing message. A reply still
  streaming has no stored message id yet; its links return to the thread.
- **Channels.** Slack, Telegram, Discord and email cannot resolve a reference, so
  `channels.Split` sends the cited name as plain text.

### Why the service-to-service route is gone

`POST /s2s/clusters/{c}/agents/{n}/runs` existed because the rest of the
provider assumed a human: the hub authenticates the caller, resolves their
workspace and injects `X-Railgrid-*` headers, and that chain runs on a User CR
and a Membership. A caller with neither had no way in, so the provider grew its
own authentication (TokenReview against the token's home cluster), its own
authorization (SubjectAccessReview on an invented `agents/delegate`
subresource), a cluster→workspace map in Postgres to find the tenant, and a
review client built from the provider's own kubeconfig.

None of that is needed once the route carries the cluster in the PATH. A
ServiceAccount presenting its own bearer to the kcp front door passes the same
checks a human does — kcp's RBAC on the `agents/run` subresource, then the
gate's `get` review on the agent — evaluated by the tenant's own RBAC in the
tenant's own workspace. So the bespoke route, the
`agents/delegate` SAR, the `agents_tenants` lookup and the review client were
all deleted, and the `tokenreviews` / `subjectaccessreviews` permission claims
exist only until §8 PR 6 finishes retiring the last user of them.

Two things follow that are worth stating:

- **Who may start a run is not whose identity it runs with.** A run started
  through `agents/{n}/run` executes as the AGENT, through the APIExport virtual
  workspace, exactly as a scheduled run does — so authorizing a caller to start
  a run never lends the agent that caller's reach. Only `chat`, which is
  interactive and holds a stream open for a person, runs as the caller.
- **The org/workspace scope still has to come from somewhere.** It is read from
  kcp as the caller, as before; when that read is refused — a service identity
  minted for one verb has no business also holding a read on the workspace's
  `LogicalCluster` — the provider falls back to the cluster→workspace mapping
  it recorded the last time someone who could read it came through.

### What was dropped rather than moved

- **`/api/whoami`** — a debugging echo of the headers. The headers it echoed
  are no longer what addresses a request.
- **`/api/capabilities`** — "which providers can an agent here reach?". The
  provider used to answer it by dialling the hub's aggregate MCP endpoint and
  splitting tool names. The hub's own reconciler already computes it and writes
  it to `MCPServer.status.federatedProviders`, so the portal reads the object
  (Pillar 1) and the MCP discovery tool reads it through the same cached path.
- **`/api/catalog`** — the curated model catalog: compiled-in prices and
  context windows with no tenant content in them. It ships as a bundle asset
  (`portal/public/model-catalog.json`, regenerated by
  `go run ./internal/gencatalog`), and a Go test fails if it drifts from
  `llm.Catalog()` — the only way a user gets quoted one price and billed at
  another.
- **The hardcoded aggregate-MCP path.** `edgesEndpoint` composed
  `<hub>/services/mcpserver/<cluster>/apis/railgrid.ai/v1alpha1/mcpservers/default/mcp`
  — the hub's routing shape restated in a provider that has no business knowing
  it. It reads `MCPServer.status.URL` now.
- **The hardcoded infrastructure data-plane path.** `tools/tools.go` built
  `/services/providers/infrastructure/dataplane/clusters/…` by hand, which
  hardcodes both another provider's name and a grammar that no longer exists.
  It now calls the instance's `proxy` verb **as this provider**, through its
  own APIExport virtual workspace, at the URL `Callers.ExportVerbURL` renders
  (`{vw}/clusters/{cluster}/apis/infrastructure.railgrid.ai/v1alpha1/{resource}/{name}/proxy[/{tail}]`)
  with `Callers.ProviderHTTPClient()` — the claimed custom subresource kcp
  forwards to infrastructure under agents' identity. No provider name, no
  hub path, and no caller credential is involved: the claim
  (`spec.requires[]` on `infrastructure.railgrid.ai`, resource
  `"{resource}/proxy"` with no verbs of its own; the generated claim spells
  `verbs: ["*"]`) is what authorizes the hop.

## Storage (own, Postgres)

Mirror the app-studio `store` shape (interface + `postgres.go` + `memory.go`
dev backend), tables scoped by org/workspace/agent. Content is stored in
plaintext; at-rest encryption is the database's responsibility today
(application-level encryption is planned, see item 8 above):

- `agents_messages` — chat transcript per session, cursor pagination.
- `agents_agent_attachments` — immutable uploads scoped to tenant, Agent UID,
  session, and uploader; draft expiry, quotas, and accepted-run bindings.
- `agents_runs` — durable runs: phase, trigger, usage/cost, and an **opaque
  JSONB checkpoint** (Eino interrupt/resume state). Claim semantics
  (`ClaimRun`) so exactly one replica resumes an interrupted run.
- `agents_memories` — long-term memory: small titled markdown notes
  (OpenClaw-style), written/read by the agent through its `memory` tools,
  injected by recency/relevance. Plain rows + keyword search in v1.
- `agents_schedules` — scheduler working set (mirrors `AgentSchedule` specs,
  owns `next_fire_at` computed in the schedule's `timeZone`, claim + failure
  bookkeeping).
- `agents_triggers` — event-trigger working set (mirrors `AgentTrigger` specs,
  dedup/idempotency keys for delivered events, failure bookkeeping).
- `agents_inbox` — pending approvals and agent questions across all agents:
  run ref, kind (approval/question), payload, state (pending/approved/denied/
  answered), so the portal and channels render one queue.
- `agents_oauth` — OAuth state for `auth: oauth` Connections: encrypted refresh
  tokens, expiry, the short-lived `state` nonce for the callback handshake.
- `agents_tool_calls` — **audit log**: every tool invocation (agent, run,
  trigger, tool, arguments digest, outcome, duration). Multi-tenant table
  stakes, and the debugging surface for unattended runs.
- `agents_webhook_deliveries` — **webhook delivery sink**: every
  authenticated inbound POST per Webhook (UID-keyed, workspace-scoped), its
  rollup outcome and reason, the extracted eventType/action/repository,
  redacted headers, the body, and `routes` (JSONB: each routed trigger's
  outcome, reason and Run). Capped per webhook on insert
  (`spec.deliveryRetention`, default 200); purged by the Webhook finalizer.
- `agents_usage` — per-agent rolling usage for budget enforcement (tokens,
  cost, window).

The APIExport resources are the source of truth for *spec*; Postgres owns
*state* (transcripts, checkpoints, usage, run cancellation). Fire times are
the one piece of state that lives on the CR (`Schedule.status.nextRun` /
`lastRun` / `observedGeneration`), because that is what the reconciler claims
against. Runs are Postgres rows and deliberately **not** a CR.

## Scheduler (multicluster-runtime reconcilers)

Reconcilers, not a ticker. `controller_manager.go` builds a
multicluster-runtime manager over the provider's APIExport virtual workspace
(`provider-sdk/apiexportprovider`, one endpoint per kcp shard), gated by a
Lease in the provider workspace (`provider-sdk/leaderelection`) so a scaled
deployment keeps every CR single-writer. Readiness (`/readyz`) reports whether
the virtual workspace is reachable *and* being watched.

- `controller/schedule` — one reconcile per Schedule event or requeue.
  `internal/schedulepolicy` decides from spec + status whether it is due; a
  spec edit (generation bump) drops the stale `nextRun` and re-arms from the
  new cron/timezone/runAt. A due schedule is claimed by updating `status`
  against the resourceVersion read (a conflict means another replica or a
  newer event won — drop out, the watch re-delivers), then submitted to the
  executor, which records a Pending run row before queueing. The reconciler
  then returns `RequeueAfter` until the next planned fire (clamped to
  [1s, 1h]). A restart or leadership change re-derives the same answer from
  the same CR state, so a fire missed while nobody was watching fires on the
  first reconcile after, and a claimed fire is never claimed twice.
- `controller/connection` — the per-tick Connection housekeeping, now
  event-driven: Slack/Telegram inbound verification material (park a Slack
  connection without a signing secret in `Error`; generate a Telegram
  secret_token and re-register the webhook), OAuth refresh requeued at
  `expiry − 15m`, and the Discord gateway desired state (the socket map stays
  in-process; the reconciler adds and removes sessions). Credential Secrets
  are watched too, so an OAuth callback or a pasted secret re-triggers at
  once. Status `Ready`/`Error` for these concerns is written only here.
- `controller/agent` — stamps `phase: Ready` on agents that have none.
- `controller/run` — the durable queue for unattended work, plus each run's
  deadline and the purge of its store rows on delete.

  **The object is the queue.** A schedule fire, a trigger webhook or an inbound
  channel message writes a Pending `Run` and returns; nothing is enqueued in
  memory. This reconciler claims one by writing `status.owner` through the
  status subresource, and optimistic concurrency settles the race — a loser
  sees a conflict and drops the run rather than executing it twice. Two things
  the in-process channel could not do follow directly: a restart loses nothing
  (the watch re-delivers every Pending Run, so unclaimed work is picked up by
  definition), and a saturated pool no longer refuses an inbound delivery with
  503 + Retry-After, because a write that returns is the end of the producer's
  responsibility.

  Because only the leader reconciles, an owner that is not this process is a
  previous leader: a run still unstarted under one past `ClaimGrace` is
  re-claimed, and one left *executing* is handed to the recovery policy in
  `api/recover.go` — resume from its checkpoint, or close it honestly and tell
  whoever was waiting. `status.attempt` caps both, so a run that kills whatever
  picks it up is closed instead of taking the provider down on every restart.

  **The row goes in before the object** (`api/runprojection.go`, `saveNewRun`).
  The leader claims an object the moment the watch delivers it and its dispatch
  reads the store row for the task, so an object written ahead of its row is a
  run that is claimed and cannot be executed — a webhook-fired run on the
  non-leader replica was caught exactly so, 50ms apart. If the object write
  fails the row is deleted and the producer gets the error. **A failed dispatch
  hands the run back**: the owner is released, `status.retryAt` set
  (`dispatchRetry`, 30s) and the reason written to `status.message`, so the
  reconciler wakes and claims it again; unlike an executor's hand-back, the
  pickup series continues, so `MaxClaims` closes a run nothing can dispatch
  with that reason. A claim left standing after a failed dispatch would be
  unreachable — our own claim is never re-dispatched, the stranded path ignores
  Pending, and the deadline needs a start.

  A run a person is watching is never claimed here: it executes on the replica
  that served their request and carries no unattended delivery kind. That is
  the one distinction keeping a chat turn from being charged twice. The deadline is `status.startedAt` plus the agent's
  `spec.limits.timeoutSeconds` (default 30m, capped at 2h), written on the
  object when the run starts and then requeued to wake at exactly that instant
  — the sanctioned computed-deadline `RequeueAfter`, not a poll standing in for
  a watch. It reports the timeout rather than killing the run: the executor
  holds the run's context and is what stops it, and the two meet at the durable
  cancel flag the engine reads between tool rounds. The limit is read once, when
  the run starts, so editing an agent cannot shorten work already in flight.
- Timezone-aware cron (`timeZone`, DST included), one-shot wakeups, quiet
  heartbeats; immediate disable with `disabledReason` on permanent errors (bad
  cron, missing runAt) and after 5 consecutive failed runs; per-job watchdog
  timeout in the executor.
- Cancellation is durable: `POST …/runs/{id}/cancel` sets
  `cancel_requested` on the run row, which the engine checks between tool
  rounds on whichever replica is executing, a queued job checks before
  starting, and the recovery sweep honours instead of resuming.

Three schedule types, one table:

- **cron** — "do X at time T": task prompt, full run, output delivered via
  `notify` or run history.
- **wakeup** — one-shot ("check again in 2h"), created by the agent itself
  through its scheduling tools; a row with `next_fire_at` and no cron
  expression.
- **heartbeat** — the OpenClaw pattern that makes the agent feel autonomous
  rather than a cron wrapper: a periodic pulse (default ~30m) where the
  agent reviews a **standing checklist** (user-editable markdown: "anything
  in my inbox? PRs waiting on me?") using the cheap `background` model
  profile, with **output suppressed unless actionable** — it either does
  nothing quietly or escalates via `notify`. Read-only tool policy by
  default (rule 5).

## Runner, model profiles, budgets

```go
type Runner interface {
    // Start or resume a run; streams events (tokens, tool calls,
    // interrupts) and persists checkpoints via the store.
    Run(ctx context.Context, run *RunHandle) error
    Capabilities() RunnerCapabilities
}
```

- **`eino` (default, always available).** In-process loop:
  `adk.ChatModelAgent` + tools node, bounded tool turns, checkpoint
  interrupt/resume persisted to `agents_runs`.
- **`claude-code` (optional plugin).** Registers only when the
  `infrastructure` provider is detected. Provisions/attaches the agent's
  `agent-workspace` (below) and runs Claude Code headless
  (`claude -p --resume`, `stream-json`) in a pod with the workspace PVC
  mounted — session JSONL and files live on the same volume. For long
  autonomous tasks; Anthropic credentials required.
- `Agent.spec.runner: auto | eino | claude-code` — `auto` picks `eino`
  unless the task is marked long-running and `claude-code` is available.

**Model profiles.** Each endpoint is a `ModelCredential` object; the key stays
in the Secret it points at. Agents map purposes to credential names: `chat`
(strong), `background` (cheap — heartbeats, wakeups, summarization),
`compaction`, plus an ordered `spec.modelFallbacks`. BYO OpenAI-compatible,
per tenant, provider-agnostic.

The credential model was a Secret named by convention
(`railgrid-agents-model-<name>`, with the endpoint stuffed into its own keys)
until the kind landed. Two things were wrong with it and both were structural.
Nothing could validate it: a Secret has no status, so "is this key still good?"
had no answer on any object and every run rediscovered the failure for itself.
And the data-plane grammar addresses an OBJECT, so the probe verbs had to hang
off an Agent — which meant the first thing anyone does in a new workspace,
connect a model, had nothing to be addressed at. The portal papered over that
with an "untestable" notice and asked the user to type a model ID from memory.
A kind fixes both at once: the reconciler says what is true
(`SecretResolved` / `Reachable` / `Ready`, and the model ids the endpoint
serves), and `modelcredentials/{name}/test` and `.../discover` are verbs on the
thing being asked about.

**Discovery is curated, and the pick is proved before it is saved.** An
endpoint answers `GET /models` with everything the account can reach; OpenAI's
answer is ~130 ids, including non-chat modalities (speech, transcription,
embeddings, images, realtime, moderation) and specialized families served only
on `/v1/responses` — `*-codex`, `*-pro`, `*-deep-research`, `computer-use-*`.
On the official OpenAI endpoint, Agents routes the GPT-6 family through its
native Responses adapter, and routes some earlier catalog models through
Responses when a selected reasoning effort requires it. Custom gateways use
Chat Completions by default unless a run has a pinned protocol. This adapter
does not make every Responses-only family supported.
Discovery filters known specialized families Agents does not route, while an
exact catalog id can override a deny-list token (so `gemini-2.5-pro` survives
the `-pro` rule). `llm.FilterChatModels` runs inside `llm.DiscoverModels` — the
one call shared by the reconciler and the `discover` verb — keeping
`status.models` and the verb's answer the same curated candidate list. Catalog-
known ids come first in catalog order, then the rest alphabetically, and the
portal groups on that split.

Curation narrows the list; it does not prove compatibility. That is what the
`test` verb's optional `{"model": "<id>"}` body is for: the editor probes the
model a person just picked, with the endpoint and key taken from a
ModelCredential and its Secret, and "Save changes" stays disabled until it
answers. New endpoints and replacement keys use the temporary credential
lifecycle below, so a failed candidate never changes a working saved
connection. If a model becomes unavailable between the probe and a run,
`llm.ExplainModelUnavailable` keeps the provider's original error and identifies
the credential that may need a different model.

### Temporary model verification credentials

The editor creates a temporary ModelCredential first, then its Secret, with
`railgrid.ai/owner=agents`, `agents.railgrid.ai/credential-probe=true`, and the
same unique `agents.railgrid.ai/credential-probe-id` annotation. The Secret's
owner reference names the exact ModelCredential UID. Only the Secret contains
the key. The existing `test` and `discover` verbs verify this candidate; saving
the named connection remains a separate user action.

The portal deletes the pair after the verb completes. If Secret cleanup fails,
it retains the ModelCredential so the controller can retry. Closing a browser
or changing workspace cannot bypass the host authority guard to perform cleanup.
Instead, the existing leader-elected, multicluster ModelCredential controller
owns a bounded retention deadline for marked probes. This is the narrowly
approved exception to the ordinary requeue cadence in AGENTS §5.8; it is not a
workspace sweep or a substitute for watching another KRM object.

The maximum deadline is the ModelCredential's server `creationTimestamp` plus
ten minutes. The optional RFC3339 `agents.railgrid.ai/credential-probe-expires-at`
annotation may shorten it, never extend it. Missing or malformed annotations
use the server-derived maximum, including probes created before the annotation
was introduced. Reconciliation after a restart derives the same deadline from
persisted metadata. Marked probes skip normal background model readiness calls.

At expiry, cleanup uses only the request's tenant client. A dedicated finalizer
retains the credential while a conditional delete reserves it for cleanup;
concurrent edits that remove its probe markers cannot lose their Secret through
a stale reconcile. The controller verifies the Secret's provider label, probe
marker and ID, and exact owner reference before deleting it with UID and
resource-version preconditions. It removes the credential's finalizer only after
the provider's scoped view reports no Secret at that name. A failed read, ownership mismatch, terminating
Secret or failed deletion retains the credential for retry; saved connections
and unrelated Secrets are not eligible.
Deadline cleanup requires an available controller and kcp; failed API calls retry
when service recovers. No new permission claim is needed: the existing Secret
claim already permits deletion only of Secrets labelled for Agents.
Because that claim filters reads by label, NotFound can also mean the owner
label was removed. Such a hidden dependent is handled by kcp garbage collection
through its exact owner reference; the provider does not broaden its access or
delete an unrelated hidden Secret.
The browser rechecks the candidate's identity, endpoint and deadline after
creating its Secret. If a delayed Secret creation finishes after its owner has
already expired, the owner reference also makes it eligible for kcp garbage
collection; no browser cleanup bypasses the workspace authority guard.

**Agents report their credentials.** The Agent reconciler resolves every name
in `spec.models` and `spec.modelFallbacks` and sets
`ModelCredentialsReady`, naming the offending credentials. It is a condition of
its own rather than another `Validated` reason because a rotated key leaves the
agent's spec perfectly correct — the agent is right and the model is
unreachable, and a reader has to be able to tell those apart.

**Budgets.** Every run records usage into `agents_usage`; each turn checks
the agent's rolling window against `spec.budget`. On breach: suspend
schedules + heartbeats, refuse new background runs, notify the user, keep
interactive chat available with an explicit warning (the user can raise the
cap in the portal). An always-on agent spends money while you sleep; the
hard stop is not optional.

## Agent workspace (files) — infrastructure-backed

Agents doing real work need a filesystem: downloaded files, drafts, reports,
scratch state. This is **not** built into the core provider (rule 2) — it is
the first consumer of a new minimal infrastructure Template, and the natural
successor to the deprecated `sandbox-runner`:

- **`agent-workspace` Template** (lands in
  `providers/infrastructure/install/templates/agent-workspace.yaml`): a
  minimal persistence unit — a **PVC** plus a small file-access pod (no dev
  server, no ingress, no URL). The Template declares dataplane subresources
  (`read`, `write`, `list`, `stat`, `archive`) following the Template-declared
  data-plane contract from the app-studio runtime decoupling work.
- The agents provider provisions one instance per agent on demand (via the
  infrastructure API as the calling user) and reaches files through the
  instance's declared verbs as custom subresources
  (`…/clusters/{cluster}/apis/infrastructure.railgrid.ai/v1alpha1/instances/{name}/{verb}`),
  addressed with `Callers.ExportVerbURL` — never a direct kube client.
- Exposed to the agent as the `files` tool family (`file_read`, `file_write`,
  `file_list`, `file_delete`), and to the user in the portal (browse +
  download).
- The same PVC is the claude-code runner's volume: one workspace per agent,
  shared by both runners, so a task started in-process and continued by
  claude-code sees the same files.
- **When infrastructure is absent**: the `files` family doesn't register;
  agents still have memory notes. No core feature breaks.

## Tool families (built-in, in-process Go)

Registered per-agent from its grants; every family is optional and
independently testable. In-process registry (similar in spirit to
`providers/mcp/aggregate.RegisterToolFamily`) — the core tools do not require
the hub MCP endpoint.

| Family | Backing | Notes |
|---|---|---|
| `core` | store | `memory_write/list/read`, `schedule_create/list/cancel`, `wakeup`, `trigger_create/list/cancel` (register an event automation), `sessions_list/history`, **`notify`** (deliver a message to the agent's default channel connection), **`delegate`** (spawn a sub-agent run against a name in `spec.delegates`), **`ask`** (post a question to the approvals inbox and await the user) |
| `web` | Go stdlib + readability extraction | `web_fetch` (SSRF-guarded: the URL comes from the model, so private ranges are refused), `web_search` via a `websearch` Connection (`config.provider`: `searxng` self-hosted, or `brave`) whose baseURL is user-authored configuration and so may be private/in-cluster. Link-local is refused on both paths — that range carries cloud instance-metadata. A real browser is not in this family: the `browser` infrastructure Template runs Playwright MCP and is wired as an ordinary `mcp` Connection |
| `github` | `github` Connection | Remote GitHub MCP endpoint with the tenant's PAT, or a bundled `github-mcp-server` binary (Go/static) over stdio. Pre-wired instead of hand-configured MCP |
| `mcp` | `mcp` Connection | Arbitrary remote MCP server (URL + auth header from the Secret), client via the official `modelcontextprotocol/go-sdk`. The extensibility escape hatch |
| `files` | infrastructure `agent-workspace` | Optional (see above) |
| `edges` | hub MCP virtual endpoint | Optional: aggregate kube/SSH tools when the tenant has `MCPServer` resources |

**Per-trigger tool policy** (rule 5): `Agent.spec.tools` grants each family
per trigger class — `interactive` (chat/channel: full grants, risky tools
behind approval) vs `background` (schedule/heartbeat/wakeup: read-only +
`notify` by default; write-capable tools only if the user explicitly opts a
schedule in). Every call lands in `agents_tool_calls`.

## Surfaces: portal, channels, notifications

**Portal — agent-first** (like app-studio's project model): the left sidebar
lists agents (the starting point) plus a footer of workspace-shared resources.
Selecting an agent opens *its* Chat / Schedules / Triggers / Channels /
Settings — schedules and triggers are filtered and created for that agent (no
agent picker), Channels sets the agent's notify/inbound connection, and
Settings edits display name, model credential, system prompt, autonomy, monthly
budget, and delegates. The shared footer holds **Models** (credentials),
**Connections** (secrets — created once, referenced by agents), and the
cross-agent **Inbox**. This keeps per-agent config inside the agent and shared
secrets outside it, mirroring app-studio. (Vite + `railgrid.ready`/`railgrid.context`
handshake; streaming chat with tool-call rows + approval prompts.)

**How the portal reads and writes.** The micro-frontend has two data paths,
and `portal/src/api.ts` is the single entry point to both. Objects go to kcp
through portalkit's kube client (`portal/src/resources.ts`,
`createKubeClient({ fetch: providerFetch(ctx), cluster: ctx.tenant })`):
creates are a plain `create` so a duplicate name is still a 409, edits are JSON
merge patches — which replace list and map fields wholesale, matching what the
Go patch helpers did — and Secrets are server-side applied. Verbs go to the
same front door as custom subresources,
`/clusters/{cluster}/apis/agents.railgrid.ai/v1alpha1/{resource}/{name}/{verb}`
(portalkit `kubeVerbPath`), addressed by the same `ctx.tenant` cluster ID the
kube half uses, so both halves move together on a workspace switch. The read
shapes did not change in the move: the deleted
CRUD handlers returned the raw CRs, so the portal's `Agent`, `Schedule`,
`Connection`, `Toolset` and `Trigger` types were already the Kubernetes
objects.

Because the grammar addresses an object, the feeds that have no object of their
own — inbox, usage, the event stream — are per-agent verbs, and `api.ts` fans
out over the agents the caller can see and merges. That is the honest shape: a
caller sees exactly the agents they may see. Activity is no longer among them —
a run IS an object, so the feed is a kube list with a label selector and the
provider serves no route for it at all.

Two consequences worth stating plainly. A model credential's Secret now reaches
the browser on a list, exactly as `kubectl get secret` would for the same user
in the same workspace — the key is the user's own and the provider no longer
stands between them; `listCredentials` projects it away immediately and no view
ever sees it. And a `Trigger`'s `status.webhookPath` is minted by the Trigger
reconciler rather than by whoever created the object, because the token is an
HMAC the provider keys and the browser must never hold.

**Sidebar sub-nav.** `CatalogEntry.spec.serving.ui.children` declares Agents, Activity
and Connections. The portal composes each as `/providers/agents/<builtinRoute>`
and pushes the trailing segment back as `railgridContext.subPath`, which
`portal/src/router.ts` (`routeForSubPath`) maps onto this element's own hash
route. Schedules and triggers are deliberately not children: they are edited on
an agent's Automation tab, not as a workspace-level collection, so there is no
route to point a sidebar entry at.

**OAuth connections.** For `auth: oauth` Connections the portal starts the flow
with the `authorize` verb on the Connection (redirect to the provider, e.g.
GitHub App / Google / Slack). The provider's callback
`/services/providers/agents/oauth/callback` exchanges the code, stores the
refresh token in the connection Secret + `agents_oauth`, and refreshes before
expiry so tool calls always get a live token. This replaces pasted PATs for the
integrations that require OAuth.

**Event triggers.** `AgentTrigger` webhook sources expose a hub-routed inbound
endpoint (`/services/providers/agents/triggers/{trigger-id}`, signature/secret
verified); a delivered event that passes `filter` starts an `event`-triggered
run with the payload as input. `github`/`connection` sources subscribe through
the relevant Connection instead of a raw webhook. Idempotency keys in
`agents_triggers` drop duplicate deliveries.

**Channels — the feature that makes it an assistant instead of a portal
tab.** OpenClaw's core value is living where you already chat; v1 ships
**Telegram and Slack** as Connection types (bot token in the Secret,
chat/channel ID in config):

- *Inbound*: the provider exposes one webhook endpoint per channel
  connection through the hub proxy
  (`/services/providers/agents/webhooks/{connection-id}`, secret-path +
  signature verification per platform). An inbound message resolves
  connection → agent → session and starts a `channel`-triggered run; replies
  stream back to the same chat. Session commands work from the channel:
  `/new` (fresh session), `/compact` (summarize + truncate via the
  `compaction` profile), `/status`.
- *Outbound*: the `notify` tool and budget/schedule alerts deliver to the
  same connection. Long outputs get summarized for the channel with a link
  to the full run in the portal.
- *Approvals over channels*: when a run hits a tool gated by approval, the
  approval request goes out on the channel ("agent wants `github: merge PR
  #42` — approve?") and the reply resumes the checkpointed run — the
  interrupt/resume machinery already required for chat approvals, pointed at
  a different surface.
- `smtp` Connection covers outbound email notifications; inbound email is
  post-v1.

**Context compaction** is automatic as sessions approach the model's window
(summarize with the `compaction` profile, keep memory notes + recent turns),
and on demand via `/compact`. Long-lived chats are the norm here, not the
exception.

## Repository skeleton

```
providers/agents/
  main.go            # init/serve subcommands (quickstart pattern)
  init_cmd.go        # provider-sdk/install bootstrap: schemas, APIExport,
                     # endpoint slice, bind grant, CatalogEntry
  provider.yaml      # admin Provider record
  manifest.yaml      # CatalogEntry (dev loopback URL, own port)
  apis/v1alpha1/     # Agent, Connection, AgentSchedule, AgentTrigger,
                     # AgentRun (+AgentSkill)
  api/               # dataplane.go is the whole route table; the rest are the
                     # verb handlers it dispatches to (NOT object CRUD — see
                     # design rule 4): chat SSE, run, runs, sessions, messages,
                     # usage, inbox, events on an agent; test/discover on a
                     # model credential;
                     # test/enable-inbound/authorize on a connection; run on a
                     # schedule or trigger. Plus the OAuth callback, the signed
                     # webhooks, and the MCP tools, which are the one place the
                     # apply*Create/apply*Update builders still run
  channels/          # telegram/, slack/: webhook verify, inbound routing,
                     # outbound delivery, approval round-trips
  triggers/          # event sources (webhook/channel/email/github/connection),
                     # filter eval, idempotency
  oauth/             # authorize + callback flows, token refresh per connection
  inbox/             # cross-agent approvals + questions queue
  engine/            # eino loop: model profiles, callbacks, events,
                     # checkpoints, compaction, sub-agent delegation
  runner/            # Runner interface; eino/, claudecode/ (optional)
  scheduler/         # cron/wakeup/heartbeat loop, tz handling, claims,
                     # backoff, watchdog
  store/             # store.go, postgres.go, memory.go, encryption.go
  tools/             # core/, web/, github/, mcpconn/, files/, edges/
  client/            # tenant dynamic client (cluster-ID addressed)
  portal/            # Vite micro-frontend
  install/schemas/   # APIResourceSchemas
  deploy/chart/
  Dockerfile
  go.mod             # own module; no app-studio/infrastructure imports
```

Plus one deliverable **in the infrastructure provider**:
`install/templates/agent-workspace.yaml` (PVC + file-access pod + dataplane
subresource declarations).

## Milestones

The Tier 1 resource model (autonomy, delegation, `AgentTrigger`, OAuth) is
baked into the schema from milestone 1 so later work doesn't retrofit it; the
*behavior* for each lands in the milestone noted below. Tier 2 (RAG, tracing,
quiet hours, egress controls) is staged as milestones 9–10. Status markers below
reflect the 2026-07-12 state (see [Implementation status](#implementation-status)):
✅ done · ◑ partial (per-request built, autonomous/background not) · ⬜ not started.

1. ✅ **Skeleton** — quickstart-derived scaffold, APIExport with all five
   resources (`Agent`, `Connection`, `AgentSchedule`, `AgentTrigger`,
   `AgentRun`) including the Tier 1 fields, portal shell, heartbeat, chart.
   Boots against a bare hub.
2. ◑ **Chat + store** — eino runner, SSE chat, messages/runs in the store.
   **Done** except: Postgres backend (in-memory only), tool approvals in chat
   (needs the tool loop), at-rest encryption. Model creds became the
   `ModelCredential` kind — one object per endpoint, referencing the Secret
   that holds its key — not a single shared Secret.
3. ✅ **Scheduler** — CRUD + tab + Run now, and **autonomous firing** via the
   Schedule reconciler + background executor: timezone-aware
   cron/wakeup/heartbeat, optimistic status claims, watchdog timeout,
   disable-after-5-failures, durable cancel. (Exponential retry backoff between
   failures is simplified to fail-and-count.)
4. ✅ **Tools + policy** — the tool loop executes `core`/`web`/`github`/`mcp`
   families with per-trigger policy defaults, `requireApproval` gating through
   the inbox, and audit logging; tool calls render live in chat. (`autonomy`
   field not yet enforced beyond the interactive/background split.)
5. ◑ **Delegation + inbox** — inbox API + tab done and now *populated* (the
   `ask` tool and approval-gated tools post items). **Not done:** sub-agent
   delegation (`delegate`, `parentRunID` lineage, budget rollup) and
   pause/resume on approval.
6. ✅ **Channels + heartbeats** — outbound notify (Telegram/Slack/SMTP), Test
   send, background-run delivery, quiet heartbeats, **inbound chat from
   Telegram/Slack** (webhook + routing + replies), and `/new`/`/status`
   session commands. (Approvals *over the channel* and `/compact` remain.)
7. ◑ **Event triggers + OAuth** — CRUD + tab + **Fire now** + **inbound
   HMAC-tokenized webhooks** (external POST → run, URL shown in the UI) done.
   **Not done:** filters/idempotency, channel/connection event subscriptions,
   and the entire OAuth flow (authorize + callback + refresh, `agents_oauth`).
8. ✅ **Budgets** — per-agent token/USD caps enforced before every run, with a
   clear over-budget message. (Compaction and usage *alerts* not built.)
9. ⬜ **Workspace + GitHub** — `agent-workspace` Template in infrastructure,
   `files` family over the dataplane, portal file browser; `github` family
   (bundled stdio binary + remote-endpoint mode).
10. ⬜ **Optional integrations** — `edges` family behind MCPServer detection;
    `claude-code` runner sharing the workspace PVC; `AgentSkill` resource.
13. ✅ **Agent templates** — built-in catalog, portal Start-from step, MCP
    tools (see "Agent templates" above). **Not done:** tenant-owned templates
    and Save as template (phase 2).
11. **Tier 2 — knowledge + observability** — document/URL ingestion with
    chunked retrieval (RAG) beyond memory notes; per-run trace view (steps,
    tool I/O, tokens, latency).
12. **Tier 2 — safety + notifications** — egress/exfiltration controls
    (outbound-with-data approval, egress allowlists, secret redaction in tool
    args/logs); quiet hours + notification digest batching.

## Agent templates

A **template** is a curated starting point a user instantiates into an ordinary
`Agent` (plus the `Schedule`s it needs) by wiring in only what the template
cannot know about their workspace. Nothing about the runtime changes: the
result is the same objects the blank form or `create_agent` would write.

- **Shape.** An `AgentTemplate` manifest (`agents.railgrid.ai/v1alpha1`,
  Go type `providers/agents/templates/types.go`): `spec.agent` is a real
  `AgentSpec` with the wired fields required empty; `spec.parameters` declares
  `{{key}}` placeholders (string / text / list, with defaults) substituted into
  the prompt, description and schedule text; `spec.wiring` declares typed slots
  (`modelCredential`, `channel`, `connection` of a `connectionType`, `edge`,
  `harnessCredential`, `githubConnection`), each mapping onto exactly one Agent
  field; `spec.schedules` are cron schedules created with the agent, named
  `<agent>-<name>`. `templates.Validate` enforces all of it (every placeholder
  declared and used, backend-appropriate slots, known families, no pre-wired
  field) and `TestBuiltinCatalog` runs it on every shipped file.
- **Where they live.** Shipped content, not tenant state: YAML under
  `providers/agents/templates/builtin/`, embedded for the MCP tools and
  rendered by `internal/gentemplates` (`make gen-agents-templates`, part of
  `make codegen-agents-provider`) into `portal/public/agent-templates.json`
  plus one parity fixture per template under
  `portal/src/test/fixtures/agent-templates/`. `templates.TestAssetsAreFresh`
  fails on a stale copy. Tenant-owned templates ("save as template") are
  phase 2 in `docs/roadmap/agents-templates.md`.
- **Instantiation is a pure function, twice.** `templates.Instantiate` (Go,
  used by `create_agent`) and `portal/src/agent-template.ts` (used by the
  create view, writing through the kube client); the fixtures hold both to the
  same output. Flat `create_agent` fields double as wiring (`modelCredential`,
  the primary `channels` entry) and every explicit field overrides the
  template. The provider additionally checks a wired connection exists and has
  the slot's type (`verifyTemplateWiring`); the portal only offers the right
  type. The agent is created first, then its schedules; a failed schedule is
  reported (`warnings`), not rolled back.
- **Surfaces.** Portal: a **Start from** card step on `#/create/agent`
  (`#/create/agent/<template>` preselects one), parameter fields, the
  template's slots as the form's pickers, a read-only rendered prompt with
  **Customize instructions**, and starter cards in the empty list state. MCP:
  `list_agent_templates`, `get_agent_template`, and `create_agent(template,
  parameters, wiring)`.
- **Catalog (v1).** `code-reviewer` (harness, GitHub connection),
  `news-reporter` (web, daily cron to the primary channel), `researcher` (web,
  spawn, visualization), `workspace-assistant`.

## Out of scope (v1)

Voice, canvas/device nodes and local-device control (OpenClaw's local-first
identity — a server-side multi-tenant platform shouldn't compete there),
headless browser (chromedp), inbound email.

## Tier 3 backlog (post-v1, deliberately deferred)

Agent presets/gallery (one-click "PR reviewer", "inbox triage" and onboarding);
team/shared agents (multi-user access to one agent, org-scoped); cost/usage
dashboards + chargeback beyond the per-agent budget hard-stop; data export +
delete (GDPR: export transcripts, forget-me); manual dry-run of a schedule
before enabling; cross-tenant skill catalog (the `AgentSkill` sharing story,
once the resource exists).
