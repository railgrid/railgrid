# Local runner runbook

`railgrid-runner` is a single-execution runner for a host that is already enrolled
by its operator. The host can be a Linux or MacOS edge; the runner binary and
its protocol are the same on both. It exposes the `runner/v1` protocol on a loopback-only HTTP
listener and uses a bearer token for every request. The default listener is
`127.0.0.1:8787`; the listener cannot be configured to a non-loopback address.

The runner is an explicit operations surface. It has no scheduler, automatic
cross-machine migration, Git publication, or deployment/publishing workflow.
The caller must provide an approved task envelope and must observe the durable
receipt and events for its outcome.

## Managed or manual

This runbook describes the **manual** path: an operator installs the binary,
writes the enrollment JSON, generates the bearer token, prepares the Codex home,
and starts the process themselves. Use it for a local fixture, an unmanaged
host, or when debugging.

The **managed** path is the default and needs none of this page. An edge's
`spec.harness` defaults to `auto`, so the agent already on the host detects
every installed harness, renders the same enrollment, generates the token,
supervises the process as a dedicated non-root account, and publishes the
`Service` a caller reaches. Nothing here is done by hand. See
[edge-harness.md](edge-harness.md).

Prefer the managed path on any host that already runs a railgrid agent.

The same binary serves both: `railgrid runner run` is byte-for-byte the
behaviour of `railgrid-runner`, including its refusal to run as root and its
loopback-only listener. Everything below applies to either spelling.

## Prepare the host

Run the binary as the dedicated non-root account that owns the runner state.
The command refuses to start as root. Build the runner for the host with:

```sh
make build-runner
```

For Linux and MacOS hosts, build both supported architectures and install the
binary that matches the host:

```sh
make build-runner-linux
# bin/railgrid-runner-linux-arm64
# bin/railgrid-runner-linux-amd64

make build-runner-darwin
# bin/railgrid-runner-darwin-arm64
# bin/railgrid-runner-darwin-amd64
```

For a disposable acceptance check on a Linux or MacOS host, place the matching
binary under the name `railgrid-runner` beside
[setup.sh](../hack/runner-acceptance/setup.sh) and run `sh setup.sh`. It creates a tiny local Git source, token, and
configuration below `~/.railgrid-runner-preview`, then prints login and launch
commands. It requires Git, OpenSSL, Python 3, and Codex. It does not enroll a
Service, send credentials, or start a coding task. Its setup can be repeated
without replacing the token or resetting the fixture repository.

On Linux, also complete the [Codex sandbox prerequisites](edge-harness.md#codex-sandbox-prerequisites-on-linux),
including Ubuntu's Bubblewrap/AppArmor setup and a namespace smoke test as the
runner account. These host prerequisites apply to standalone runners too.

Install the Codex executable for this dedicated account. Create the runner's
Codex home as a new owner-only directory, then use the supported Codex login
flow with `CODEX_HOME` set to that directory. Do not copy an interactive
developer home into it. By default the runner accepts any Codex version and
checks readiness through the app-server handshake. To require an exact version,
pass `--version-pin <codex-version>` to `railgrid-runner` (see the run examples
below); a mismatch leaves the harness not ready.

Unpinned readiness does not validate the full attempt protocol: methods used
later in a task may still be incompatible. No supported version range is
asserted by this check. For controlled deployments, validate an end-to-end task
with the installed release and pin that version explicitly.

The runner checks the executable version and app-server handshake during
startup without making a model call. It checks the caller's Codex credential
when each attempt starts. A failed version or handshake check leaves
capabilities unready; an unusable caller credential is reported on that
attempt.

Generate one local bearer value, register that value with the tenant's existing
Service credential flow, and provide the same value to the runner through an
owner-only file. The tenant stores the Service credential in its auth Secret.
Do not put the token in the JSON configuration, a command-line argument, a
checked-in file, request instructions, or logs.

```sh
install -m 600 /path/to/locally-generated-token /path/to/runner-token
```

The exact Secret retrieval and mounting mechanism belongs to the tenant
deployment. The local binary only reads the token file and compares the
presented `Authorization: Bearer` value with it. The local runner has no
bootstrap endpoint for creating this credential.

## Expose the runner through an edge

The runner listens only on loopback, so the hub reaches it through the host's
Edges agent tunnel. Connect the host as a **Linux** edge (`--type server`, see
[the CLI reference](cli/railgrid_edge_create.md)) or a **MacOS** edge
(`--type macos`, see [MacOS edges](macos-edges.md)), then declare a Service on
that edge that points at the runner's loopback port:

```yaml
apiVersion: edges.railgrid.ai/v1alpha1
kind: Service
metadata:
  name: build-box-runner
  labels:
    edges.railgrid.ai/edge: build-box
spec:
  edgeRef:
    kind: LinuxServer   # or MacOSServer
    name: build-box
  host: 127.0.0.1
  type: generic
  scheme: http
  port: 8787
```

In the portal, open the edge, choose **Manage services**, then **Add service**.
On Linux edges, declared Services sit next to the Services the agent discovers
on its own. The discovery loop never removes a declared Service. Attach the
runner's bearer token to the Service with the existing credential flow.

On Linux, run the runner as the dedicated account under a user-level systemd
unit (or an equivalent supervisor), for example with
`python3 manage.py run -- --config ...` as `ExecStart`. The Edges agent itself
is installed by `railgrid agent join --type server` and supervises only the
tunnel, not the runner.

## Enroll configuration

Use an absolute, private state directory and an absolute token-file path.

`repositories` is optional, and for a managed runner it is normally absent.
The coordinator names the repository's remote with each attempt, and the
runner keeps its own clone of it below `stateDir/repositories`; nothing has to
be checked out on the host beforehand. See [Repositories the runner clones for
itself](#repositories-the-runner-clones-for-itself).

Enroll a repository when the host has something of its own to say. `source`
names an existing checkout to work from instead of cloning, `fetchRemoteURL` a
remote to fetch from when an attempt supplies none, and `baseCommit` pins the
single commit this runner will accept for that repository. An enrolled
checkout is read-only to the runner: when an approved commit is missing from
it (its base branch moved on after a merge), the runner refreshes it from its
own `origin` — with the operator's Git configuration and credentials for that
checkout, hooks disabled and prompts off; only remote-tracking refs move — and
serves the task clone from it.

```json
{
  "protocolVersion": "runner/v1",
  "runnerID": "<runner-id>",
  "stateDir": "<absolute-private-state-directory>",
  "tokenFile": "<absolute-private-token-file>",
  "toolchains": ["<toolchain-name>"],
  "environment": ["<approved-environment-capability>"],
  "verificationCapabilities": ["<verification-capability>"],
  "maximumCapacity": 1,
  "attemptRetentionHours": 168,
  "parkedAttemptRetentionHours": 720,
  "maxRetainedAttempts": 200,
  "repositories": {
    "<repository-id>": {
      "source": "<absolute-local-git-source>",
      "fetchRemoteURL": "<git-url>",
      "baseCommit": "<40-character-commit>"
    }
  },
  "resources": {
    "<resource-name>": {
      "kind": "<preconfigured-resource-kind>",
      "capacity": 1
    }
  }
}
```

`runnerID` and map keys use the identifier form accepted by the protocol. The
runner defaults `runnerID` to a platform-qualified value, `stateDir` to the
user configuration directory followed by `railgrid-runner`, and `maximumCapacity`
to one. It rejects a capacity greater than one. A `source`, when given, is
resolved at startup and the directory must exist. The requested full commit
must then already exist in that checkout, or be reachable from its `origin` or
from `fetchRemoteURL`; either way the fetch lands in the task-owned clone and
the enrolled checkout is never updated.

The runner stores durable state as a protected file below `stateDir`, takes a
single-process lock for that directory, and places task workspaces below
`stateDir/worktrees/<taskID>/<attemptID>`. Keep this directory on durable
storage on the same machine. Do not share one state directory between runner
instances.

The runner retains finished and parked attempts for a bounded time and then
drops them with everything it kept for them: the state records, the event
journal, the artifacts and the attempt's own worktree. A workspace attempt's
persistent directory and a warm environment's checkout are not touched. The
defaults are 7 days for a terminal attempt (`attemptRetentionHours`), 30 days
for one parked in `needs_input` (`parkedAttemptRetentionHours`) and at most 200
retained attempts at once, oldest first (`maxRetainedAttempts`); the sweep runs
at startup, when an attempt is accepted and every ten minutes. A dropped
attempt answers `inspect` and `resume` with "attempt not found", so a caller
that parks an attempt on a question must resume it within the parked window.

### Allow an enrolled repository to fetch a missing commit

Set `fetchRemoteURL` on the repository enrollment when the local `source` may
not contain every approved commit. This field is operator configuration; a
start request cannot supply or change it. The existing `baseCommit` pin is
still enforced when it is set, and every start request must still name one
full 40-character commit.

The remote can be a local path, a `file://` URL, public `https://`, or an
ordinary SSH URL (`ssh://...` or `user@host:path`). Embedded credentials,
HTTPS query or fragment options, and interactive HTTPS authentication are not
allowed. For example:

```json
{
  "repositories": {
    "app": {
      "source": "/srv/repos/app",
      "baseCommit": "<40-character-commit>",
      "fetchRemoteURL": "ssh://git@example.com/acme/app.git"
    }
  }
}
```

Before enrolling an SSH remote, the operator should test access and the
expected host key with the same key and `known_hosts` configuration. Fetch
uses strict host-key checking, batch mode, and disables agent forwarding and
other forwarding. It may use an operator-provided SSH key or agent for this
fetch operation only. The coding harness does not receive the SSH agent,
GitHub tokens, API keys, or other Git credentials, and its execution remains
network-disabled by default; the runner-local `sandbox_workspace_write.network_access`
setting can enable it (see [Codex build caches](edge-harness.md#codex-build-caches-and-dependency-access)).

The runner always advertises `git-fetch-v1` in `verificationCapabilities`,
because it fetches for itself in either mode. Remote validation still applies.
Git fetch command failures return fixed bounded messages (`git fetch failed`,
`git fetch timed out`, or `git fetch canceled`) instead of remote command
output.

### Repositories the runner clones for itself

When a repository is not enrolled with a `source`, the start request carries
where to get it:

```json
{
  "repository": {
    "remoteURL": "https://github.example/acme/app.git",
    "username": "x-access-token",
    "token": "<short-lived read-only credential>"
  }
}
```

The runner keeps a bare clone per repository at
`stateDir/repositories/<repository-id>.git`, creating it on first use. It
fetches the approved commit by ID — which is what reaches a pull-request head
no branch points at — and falls back to fetching the remote's branches. Later
attempts on a commit it already has never go back to the remote.

`remoteURL` obeys the same rules as an enrolled `fetchRemoteURL`: HTTPS or an
ordinary SSH URL, no embedded credentials, no query or fragment options. A
`token` is only accepted with an HTTPS remote and is sent as a basic
authorization header scoped to that remote's host, passed to Git through the
environment so it never appears in the process table or in the repository's
Git configuration.

The credential is dispatch data, not approved attempt input. The runner strips
it before the request is fingerprinted or persisted, so it never reaches
durable state and a retry that carries a freshly minted credential is still
the same request rather than an idempotency conflict. The coding harness never
receives it.

## Start the runner

```sh
./bin/railgrid-runner \
  --config <absolute-runner-config.json> \
  --codex-binary <codex-executable>
```

On a host that already has the railgrid CLI, the same thing with the same
refusals:

```sh
railgrid runner run \
  --config <absolute-runner-config.json> \
  --codex-binary <codex-executable>
```

One runner process serves one coding harness, selected with `--harness`:
`codex` (the default, and what every command line that predates the flag keeps
doing) or `claude`. See "Claude Code harness" below.

The command also accepts `--state-dir`, `--listen`, `--token-file`, and
`--codex-home`. If `--codex-home` is omitted, it is
`<stateDir>/codex-home`. The Codex home is created with owner-only permissions
and must be dedicated to the runner account. The adapter rejects symlinks and
interactive configuration entries in that home. The CLI permits a bounded
`config.toml` containing only project `trust_level` records (`trusted` or
`untrusted`) for existing task/attempt directories under its managed
`stateDir/worktrees` root. Parent paths, symlinks, and additional settings are
rejected. When this configuration exists, a launch also rejects `.codex`
entries from the managed worktree root through the task checkout, preventing
project trust from enabling local configuration or hooks. Library consumers
must explicitly supply `codex.Config.WorktreeRoot` to enable this exception.
The runner preserves the trust file and existing authentication/session state.
Codex-owned `plugins` cache and staging directories may remain in the dedicated
home. Every app-server launch explicitly disables apps, plugins, and hooks,
including readiness probes and resumed sessions. A symlink or non-directory
`plugins` entry is rejected; the runner does not remove cache files.
It runs Codex with a sanitized
environment: the runner-owned home is used for `HOME`, `CODEX_HOME`, and XDG
directories, while GitHub tokens, API keys, SSH-agent settings, and global Git
configuration are removed.

These boundaries isolate configuration and task workspaces, not the operating
system account or all filesystem reads. Use an appropriate worker account or
host boundary for production execution.

Check readiness through an authenticated loopback request:

```text
GET http://127.0.0.1:8787/runner/v1/capabilities
Authorization: Bearer <runner-token>
```

The response reports the protocol version, runner identity, OS and
architecture, harness readiness and version, configured capabilities, capacity,
and readiness reasons. A readiness response does not mean a task has completed.

## Claude Code harness

`--harness claude` runs headless Claude Code instead of Codex. Everything else
on this page — the enrollment file, the bearer token, the protocol, the
receipts — is unchanged; only the harness differs.

### Credentials

**The runner holds none.** There is no credential flag, no credential file and
no login on the host. Every `runner/v1` start and resume carries the CALLER's
harness identity, and the adapter puts it in front of the child for exactly one
turn:

| `harnessCredential.kind` | How the child receives it | Where the caller gets it |
| --- | --- | --- |
| `claude-oauth` | `CLAUDE_CODE_OAUTH_TOKEN` | `claude setup-token` (requires a Claude subscription) |
| `claude-apikey` | `ANTHROPIC_API_KEY` | an Anthropic API key |
| `codex-auth` | written as the home's `auth.json` for the length of one launch, then removed | a `codex login` session file |

A start with no credential, or one of a kind this harness cannot use, is refused
with `invalid_request` and starts nothing. There is no fallback to anything on
the machine, deliberately: a runner that had one would be a shared billable
identity. The value never reaches the runner's durable journal, an event, a
blocker, a log line or a command line.

Because it is held only in memory, a runner restart parks an in-flight attempt
as `needs_input`, and the resume that revives it must carry the credential
again.

### Start the runner

```sh
railgrid runner run \
  --config <absolute-runner-config.json> \
  --harness claude \
  --claude-binary <claude-executable> \
  --claude-model sonnet
```

`--claude-home` defaults to `<stateDir>/claude-home` and becomes the child's
`CLAUDE_CONFIG_DIR`. It is created `0700` and must be dedicated to the runner:
the adapter refuses a home containing `settings.json`, `hooks`, `plugins`,
`mcp.json`, `skills`, `agents`, `commands`, `output-styles` or any symlink.

`--version-pin` applies to whichever harness is selected. Neither Codex nor
Claude Code has a default pin. Set one explicitly if you want an exact version
checked; readiness still checks the harness protocol without a pin.

The capabilities response advertises a single harness entry named
`claude-code`, with the executable's version and its readiness reasons.

### What isolation is, and is not, enforced

Enforced by flags (verified against `claude --help`, 2.1.273):

| Flag | Effect |
| --- | --- |
| `--print` | non-interactive; no trust dialog |
| `--output-format stream-json --verbose` | machine-readable per-turn records |
| `--permission-mode dontAsk` | never prompts |
| `--permission-prompts none` | anything that would prompt is **denied**, not parked |
| `--safe-mode` | disables CLAUDE.md, skills, plugins, hooks, MCP servers, custom commands/agents, output styles and workflows — every project-controlled code path. Auth, model selection, built-in tools and permissions still work. |
| `--strict-mcp-config` | with no `--mcp-config`, no MCP server loads at all |
| `--disable-slash-commands` | no skills |
| `--no-chrome` | no browser integration |
| `--setting-sources ""` | no user, project or local settings files (see the caveat below) |
| `--resume` / `--session-id` | the session identity is the runner's, never discovered |

Enforced by environment: `CLAUDE_CONFIG_DIR` pins the config directory;
`DISABLE_AUTOUPDATER`, `DISABLE_TELEMETRY`, `DISABLE_ERROR_REPORTING`,
`DISABLE_BUG_COMMAND`, `DISABLE_COST_WARNINGS` and
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` turn off self-update and
non-essential traffic. The IDE integration is opt-in (`--ide`), so not passing
it is the disabled state. The child's environment is built from the runner's
with an explicit deny list that removes the ENTIRE `ANTHROPIC_*` and `CLAUDE_*`
space before the one credential variable is injected — an operator's exported
`ANTHROPIC_API_KEY` can never authenticate a tenant's turn, and an inherited
`ANTHROPIC_BASE_URL` can never redirect it.

**Caveat on `--setting-sources ""`.** The flag and its three accepted values
(`user`, `project`, `local`) are documented; that an *empty* list is accepted as
"none" has not been verified against a running binary. If a release rejects it,
the harness fails to start on the first turn — loudly, rather than silently
loading settings. Check this first if a freshly configured Claude Code runner
never becomes ready.

**Not available, and therefore not enforced:**

- **No turn limit.** This release has no `--max-turns`, so a turn is bounded by
  the runner's own execution limits and by cancellation, not by the harness.
- **No network sandbox.** Unlike the Codex adapter's `workspace-write` sandbox
  with network disabled by default, Claude Code has no flag that disables network access
  for a turn. `--restricted` would remove Bash along with it, which makes a
  coding runner useless, so it is not used.
- **No filesystem sandbox beyond the working directory.** File tools are
  confined to the cwd (no `--add-dir` is passed), but Bash can reach anything
  the runner account can.

The privilege boundary is therefore the dedicated non-root account the runner
runs as — exactly as stated at the end of "Start the runner" above.

### Clarifications

Headless Claude Code asks for input using a clarification block. On every turn,
the adapter tells the model to use the block for questions that need a reply.
It should ask when the answer materially affects the work and cannot be inferred
or looked up, or when the user asks it to gather their input. If a reasonable,
reversible assumption resolves the ambiguity, the model should proceed. To ask,
the model ends its final message with one block.

```text
<<<RAILGRID_CLARIFICATION>>>
the question
<<<END_RAILGRID_CLARIFICATION>>>
```

The block becomes a `needs_input` receipt with a `clarification` only when it
appears exactly once and closes the final message; the question is the text
between the delimiters. The model may explain itself before the block, and that
explanation is not carried into the question. Anything else is ignored — a
second marker, a block followed by more work, or prose that merely mentions the
marker — because a false clarification would park work forever on a question
nobody asked.

## Run an operation

All JSON requests use `protocolVersion: "runner/v1"`. Mutation requests carry a
`requestID`, `taskID`, `attemptID`, and positive `attemptEpoch`. A repeated
request with the same identity and content returns the durable prior result; a
reused request ID with different content is an idempotency conflict. An older
attempt epoch is stale and cannot mutate the newer attempt.

| Operation | Request |
| --- | --- |
| Discover | `GET /runner/v1/capabilities` |
| Stage one input file | `PUT /runner/v1/attempts/<attempt-id>/inputs/<file-id>` |
| Start | `POST /runner/v1/attempts` |
| Inspect | `GET /runner/v1/attempts/<attempt-id>` |
| Events | `GET /runner/v1/attempts/<attempt-id>/events?after=<cursor>` |
| Cancel | `POST /runner/v1/attempts/<attempt-id>/cancel` |
| Resume | `POST /runner/v1/attempts/<attempt-id>/resume` |
| Artifact | `GET /runner/v1/attempts/<attempt-id>/artifacts/<artifact-id>` |

### Stage files for a persistent workspace attempt

The runner advertises `input-files-v1` in the `verificationCapabilities` field
from `GET /runner/v1/capabilities`. Check for this capability before uploading
or including `inputFiles` in `POST /runner/v1/attempts`; older runners may not
understand the manifest or be able to serve the staged bytes. This feature is
for persistent workspace attempts only: set `workspaceID` on Start and omit
`repositoryID`, `baseCommit`, and `environmentID`.

Upload each file before Start with the runner bearer token. The URL's `file-id`
must equal the metadata object's `id`, and the body contains exactly the file
bytes:

```text
PUT http://127.0.0.1:8787/runner/v1/attempts/<attempt-id>/inputs/<file-id>
Authorization: Bearer <runner-token>
Content-Type: application/octet-stream
X-Railgrid-Input-Metadata: <unpadded-base64url-of-one-InputFile-JSON-object>

<file bytes>
```

The header value is the compact JSON encoding of one `InputFile`, encoded with
URL-safe Base64 without `=` padding. For example, the decoded JSON has this
shape:

```json
{"id":"diagram-1","name":"diagram.png","groupID":"guide-1","relativePath":"assets/diagram.png","mediaType":"image/png","digest":"sha256:<64-lowercase-hex>","size":12345}
```

`name` is the final filename; when `relativePath` is present it must end in
that name. The runner checks the declared size and SHA-256 digest against the
received bytes and checks them again when Start consumes the upload. If the
request includes `Content-Length`, it must equal `size`. Include the file in
Start's `inputFiles` array; the manifest supplies the final filename and
grouping metadata, and its size and digest must match the staged bytes.

The manifest is limited to 1,024 files, at most 32 MiB per file, and 64 MiB in
total for an attempt. These limits are per attempt; the runner does not impose
a global staging quota across attempt IDs. Related files can share a `groupID` and safe
`relativePath` values to preserve their layout; a file cannot also be the
parent directory of another file in the same input destination. Ungrouped
files receive private directories based on their file IDs.

Before Start, uploading the same file ID and bytes again is idempotent,
including when the first response was lost. Reusing that ID with different
bytes while the staged copy exists is rejected. The `inputFiles` manifest on
Start supplies the final filename and grouping metadata and must declare the
same size and digest as the staged bytes. Once Start is accepted, a re-upload
for that attempt must match the accepted metadata and bytes. If an upload or
Start has an ambiguous transport outcome, inspect the attempt before repeating
Start. If Start explicitly reports a retryable missing-input failure, stage the
same bytes again and retry the same Start request; correct metadata or digest
errors instead of retrying them.

On accepted Start, the runner copies the files under
`.railgrid/inputs/<attempt-id>/` in the persistent workspace and removes the
staging copies under `stateDir`. The files remain available for that attempt's
resume. Staging data for an attempt that never reaches Start is removed by the
normal retention sweep after `attemptRetentionHours` (7 days by default).
When the retained attempt is dropped, its per-attempt input directory is
removed while the persistent workspace itself stays in place.

A start request must include a `repositoryID`, the full 40-character
`baseCommit`, non-empty instructions, and a non-empty JSON `approvedInput`
object containing `provenance`, `manualAuthorization`, or `authorization`. It
carries `repository` as well unless the repository is enrolled with a local
`source`. The approved commit must resolve exactly in the source the runner
works from, whether that is an enrolled checkout or the clone it keeps itself.
The runner clones that source with fixed, non-interactive Git settings into the
task-owned worktree, fetches the approved commit if the clone lacks it, and
checks out the commit detached. It does not use `git worktree add` and does not
modify an enrolled source checkout.

The request may additionally require configured capabilities, toolchains,
environment entries, a named ready harness, verification names or commands,
named resources, execution limits, and logical artifact paths. Resource values
are names only. A configured resource reserves capacity; the runner does not
provision ports, containers, clusters, or other infrastructure.

For a local fixture, use a repository enrolled by absolute path and authorize
one explicit start request. Keep the commit equal to the enrolled commit:

```json
{
  "protocolVersion": "runner/v1",
  "requestID": "<request-id>",
  "taskID": "<task-id>",
  "attemptID": "<attempt-id>",
  "attemptEpoch": 1,
  "repositoryID": "<repository-id>",
  "baseCommit": "<same-40-character-commit-as-config>",
  "instructions": "<task instructions>",
  "approvedInput": {
    "manualAuthorization": {
      "operator": "<operator-reference>",
      "scope": "<approved-task-scope>"
    }
  },
  "limits": {"maxTurns": 1},
  "verification": {"names": ["<verification-name>"]}
}
```

This example is an authorization envelope for a local fixture. It does not
activate a scheduler, create a publication, or grant the harness credentials
to another system.

The Codex adapter starts one app-server process, one thread, and one turn per
execution. By default, its turn runs with workspace-write access restricted to
the task worktree and runner-owned cache/scratch directories, with network
access disabled. The runner-owned Codex config may explicitly enable network
access or select `danger-full-access`; see [operator policy](edge-harness.md#codex-build-caches-and-dependency-access).
The runner's single execution slot and any configured resource reservations are released when the attempt reaches
a terminal phase.

### Per-agent model and reasoning effort

Harness-backed Agents accept `spec.backend.harness.model` and optional
`spec.backend.harness.reasoningEffort`. For example, a Codex Agent can select
`gpt-6-luna` with `reasoningEffort: max`. Blank fields retain harness defaults.
Explicit effort is supported only by Codex. The adapter checks the selected
model's advertised efforts through the installed app-server's `model/list`
before starting a turn; unsupported combinations fail with the supported values.

The Agents `run` verb accepts optional `model` and `reasoningEffort` overrides.
Omitted fields inherit the Agent; explicitly empty fields select the harness
default. Agents persist these resolved choices in `spec.harnessSettings` on the
Run and in the durable run store. Retries and recovery use that snapshot, and
run details show both choices. Runner `Start` carries `reasoningEffort` alongside
`model`; the saved start request retains it through restart and resume.
Codex receives `effort` on every `turn/start`, including resumed turns. No
`model_reasoning_effort` key is added to the runner's managed configuration.

Overrides are covered by the existing permission to invoke the Agent's `run`
verb; they do not grant access to other credentials, machines, or tools. Existing
run admission and budgets still apply. Values are trimmed; reasoning effort
must be empty or a lowercase identifier of at most 32 characters. A non-empty
effort also requires the Agent credential to name Codex; the run verb rejects
other harnesses with HTTP 400 before creating a Run. Model-specific effort
support is checked later against the runner's installed Codex catalog.

Only harness-backed Agents acquire this snapshot at submission. Model-backed
runs have no harness snapshot. If their Agent changes to a harness backend while
queued, the first harness execution resolves the current choices. Similarly,
legacy stored runs with NULL settings resolve the current Agent on their first
execution after upgrade. The first non-NULL snapshot then remains fixed; even
an explicitly empty snapshot is preserved. This does not freeze the Agent's
entire backend configuration.

The generated Factory permission policy requires Factory's Agent-delegation
migration ([providers PR #75](https://github.com/railgrid/providers/pull/75),
manifest commit
[`f663ccf`](https://github.com/railgrid/providers/commit/f663ccf723291e6f18f9218b290887e02f31011b)).
That manifest replaces the Edges requirement with Agents; the policy intentionally
matches it. Deploy that Factory migration before applying this policy. Then
upgrade runners and Agents before enabling Factory reasoning overrides
([providers PR #78](https://github.com/railgrid/providers/pull/78)).
Do not apply this policy while an older Factory still requires Edges.

The opt-in `TestLiveReasoningEffortSessionMetadata` test takes a credential-file
path from `RAILGRID_CODEX_LIVE_AUTH_FILE`, uses a temporary Codex home, and checks
persisted turn metadata for a new and resumed session without logging transcripts.

## Observe, cancel, and resume

`Start` durably persists an accepted receipt before returning. Follow the
receipt with `Inspect` and replayable server-sent events. Events have ordered
cursors; a cursor gap or `cursor_expired` response requires inspecting the
receipt before continuing. Progress is an observation, not proof of completion.

`Inspect` also reports a bounded `cleanup` journal observation for terminal
attempts: pending, running, done, failed, retained, or delegated. A retained
warm environment includes its expiry when known. This field is omitted by
older runners; consumers must treat an omitted or unavailable observation as
unknown rather than infer cleanup from a terminal attempt phase. Hook output,
local paths, and raw cleanup errors are not part of the receipt.

For an active attempt, an explicit cancel request first returns
`cancelling`; it is complete only after the harness exits and the receipt or
event reports `cancelled`. That cancellation remains terminal across process
shutdown. A graceful shutdown drains active child processes and persists a
shutdown interruption as `needs_input`, retaining the recorded session and
worktree for same-session recovery. Adapter failures and approved output or
duration limits retain failure precedence when shutdown overlaps them.

Runners advertising `cancel-unseen-v1` also accept cancellation for an attempt
not present in their journal. They persist a terminal cancellation fence before
returning `cancelled`; the record has no accepted execution, worktree, or session.
A delayed start for that attempt ID is rejected, including after restart. The
cancel identity must match the task and epoch on replay; stale or foreign
identities remain errors. A persistence failure never acknowledges cancellation.
Operators may use the authenticated cancellation endpoint to retire a dispatched
request with an unknown outcome. Coordinators must validate the returned identity
and persist the terminal receipt before releasing their own reservations.

Interactive approval, authentication, a missing Codex session, or another
operator decision moves an attempt to `needs_input`. Resume requires the same
attempt epoch, the same session ID and task worktree, and an explicit
resolution. It cannot amend the approved input or instructions. A missing or
unrecoverable checkpoint is a blocker; the runner never silently starts a new
session as a substitute.

On each turn, including after a resume, the Codex adapter tells the model to
call `request_user_input` for questions that need a reply. It should ask when
the answer materially affects the work and cannot be inferred or looked up, or
when the user asks it to gather their input. If a reasonable, reversible
assumption resolves the ambiguity, the model should proceed.

A genuine harness `request-user-input` interaction may additionally populate
`receipt.clarification` with a bounded `{id,text}` value and emit a matching
`needs_input` event. The Codex adapter derives a stable ID from the session,
turn, and interaction item, preserves the bounded question and options, and
rejects secret, malformed, empty, or oversized input. Authentication, approval,
restart, and generic error blockers never acquire a clarification value.

Codex asynchronous questions are recognized from completed `agentMessage`
items carrying `delivery: "async"` and a structured `questions` array. These
use the same bounded, session-bound clarification flow as synchronous native
requests. Ordinary prose and incomplete item notifications do not authorize a
clarification; malformed structured questions remain operator-held.

`clarification-v1` is advertised in the capabilities response when this
support is available. A resume for such a receipt must include the same
`clarificationID`; the runner rejects a missing, stale, or foreign ID. The
resolution is explicit text passed to the existing session, while approved
input and instructions remain immutable. A resume may omit `approvedInput`; the
runner retains the original start request’s approval. If supplied, it must be
equivalent to the original or the resume is rejected as forbidden.
The durable operation record makes a
repeated identical resume return the newer receipt without launching another
turn, including when the first response was lost.

## Restart and recovery

The state journal, task worktree, and Codex home are same-machine state. On
startup the runner loads the journal and verifies its harness without a model
call. It does not automatically rerun an in-flight attempt. Attempts that were
active when the process stopped are reported as `needs_input` with a restart
reconciliation blocker. Inspect the receipt, verify that the enrolled source,
approved commit, worktree, and session still exist, then resume only when the
same session can be recovered. If that evidence is unavailable, leave the
attempt in `needs_input` with its blocker instead of claiming recovery.

When loading a v1 journal, the runner upgrades it to v2. The migration reopens
only the old shutdown receipt that was recorded as `cancelled` with the exact
legacy shutdown blocker, a valid session ID, and no `CancelPending`, cancel
operation, durable error, or limit-exceeded marker. It changes that receipt to
`needs_input` and records no execution; all other cancelled receipts remain
terminal. A v1 runner rejects the upgraded v2 journal, so do not downgrade the
binary over an upgraded state directory.

Do not copy the state directory to another machine or assume raw Codex session
files are portable. Cross-machine continuation, migration, scheduling, and
publication are outside this runner contract.

## Optional Git result export

The runner advertises `git-result-v1` in `verificationCapabilities`. A caller
must explicitly set `exportGitResult: true` in the approved Start request to
request the export; ordinary completed attempts produce no Git result
artifacts. The export is intended for a separate coordinator that owns
publication. The runner itself never pushes Git or creates a pull request.

Example request field:

```json
{
  "exportGitResult": true
}
```

After a successful harness completion, the runner snapshots tracked and
nonignored files from the task worktree using a temporary index. It preserves
the worktree's normal HEAD and index, and writes owner-only artifacts below the
runner state directory:

- `git-result.json` is a bounded `git-result/v1` document containing Task and
  Attempt identity, the approved `baseCommit`, result commit/tree identity,
  and `noChanges`.
- `git-result.bundle` is present only when the snapshot differs from the base.
  It contains one deterministic sanitized snapshot commit whose sole parent is
  the approved base commit, with fixed runner identity, timestamp, and commit
  message. The bundle advertises only the runner-result ref.

The generated names are reserved. A harness cannot submit an artifact under
either name when export is enabled. If export fails, the attempt is failed and
does not report completion with a partial result. If the snapshot tree equals
the approved base tree, `noChanges` is true and the result omits commit, tree,
bundle digest, and bundle artifact. Unstaged deletions and file/directory
transitions are included; symlink ancestors are rejected.

The exporter includes the final tracked and nonignored worktree contents. A
caller that uses this export should instruct the harness not to place private
planning documents, transcripts, credentials, or verification logs in that
tree, but the exporter is not a content secret scanner. Callers must treat the
worktree and resulting bundle as private and apply their own publication
policy.

## Limits and verification boundary

The default bounds are 256 cached events per attempt, 64 KiB per event
payload, 2 MiB per JSON request body, and 32 MiB per artifact. Configuration
can lower or raise these limits within the implementation's accepted values;
callers should use the advertised protocol response and error code as the
authority. The runner supports at most one harness turn per execution and one
simultaneous execution by default.

Protocol events are also retained in a private, append-only journal alongside
the attempt state. Reconnecting consumers replay from their last cursor even
after the memory cache rolls over or the runner restarts. Responses are split
at complete event boundaries around 8 MiB (a single larger event is sent alone),
so large histories reconnect before reaching the client’s 64 MiB stream limit.
Journals have the same
lifetime as attempt state. Journals have a 256 MiB byte cap, with an additional
1 MiB reserved for terminal/needs-input events; reaching the cap fails the
attempt explicitly. The separate configured harness output limit still applies.
Unowned journals are removed on acceptance rollback and startup recovery.
Active attempts reuse journal handles; pending journal writes are synced before
state commits their offsets. Sparse in-memory cursor indexes avoid repeatedly
scanning the full history and are rebuilt lazily after restart.

Journal storage across retained attempts is capped at 2 GiB, with a further
16 MiB reserved for terminal/needs-input events. Accounting includes retained
journals after restart. At capacity, additional progress fails explicitly;
cleanup does not delete replay history before Factory can consume it.
Replay scans run outside the runner state lock, using a committed byte/cursor
snapshot and a separately guarded sparse index. Missing or corrupt history
returns an unavailable error before streaming; mid-stream corruption is logged
with its attempt and last delivered cursor. Legacy unretained history still
returns cursor expiry.

Persistence still syncs dirty journals and then state under the shared runner
lock. Only journals changed since the previous sync incur a sync, but disk latency
can delay other requests on runners with many concurrent attempts. Replay/index
changes do not remove that synchronous durability cost.

Events already discarded by an older runner cannot be reconstructed; those
cursors still report unavailable history rather than silently losing output.

Independent focused Git-fetch and race invocation tests passed. The full runner
executor checks (runner tests, race, lint, vet, and build) also passed, along
with Linux and Darwin arm64/amd64 builds. A local artifact-consumer fixture
accepted the real runner artifacts. These checks establish protocol, process,
harness, Git-fetch, and local artifact contracts. They do not establish live
GitHub publication or provide live Mac stage6B proof. Live acceptance still
needs an actual enrolled host, approved local repository, start/observe path,
interruption, restart, and same-session resume evidence.

## Managed local installation and upgrades

`railgrid-runner --version` prints JSON build, protocol, and host metadata without
loading enrollment, credentials, or Codex. The running capabilities response
reports the executable's build version; enrollment cannot override it.

`make package-runner-linux` and `make package-runner-darwin` build plain
arm64/amd64 tar archives (`railgrid-runner-linux-<arch>.tar` and
`railgrid-runner-macos-<arch>.tar`) containing the binary, manager, and
`install.sh`, plus archive SHA-256 files. Verify the archive digest
from your trusted distribution before extracting and running `sh install.sh`.
This installs locally; it does not start the runner or enroll a worker.

The Python 3 helper `hack/runner-install/manage.py` installs a **raw binary**
from a trusted distribution with its separately verified SHA-256. It uses no
network, never changes runner configuration, and retains the previous binary.
Run it as your worker account, using the same install root for every command:

```sh
python3 manage.py install --binary ./railgrid-runner --sha256 EXPECTED_BINARY_SHA256
python3 manage.py run -- --config /absolute/path/runner.json \
  --codex-home /absolute/path/codex-home --version-pin YOUR_TESTED_CODEX_VERSION
```

Before upgrading, drain the Worker in its coordinating provider and wait until
its current attempt has stopped. Stop the runner process, install the new binary
with the same command, then launch with the same configuration and Codex home.
Managed runs hold the install lock for their lifetime. For the first transition
from a manually launched runner, stop that old process yourself. Keep the Edge
agent running. Do not run the disposable fixture setup script on an existing
worker: it writes fixture enrollment.

Confirm the running version, runner identity, readiness, exact harness version,
and required capabilities through the coordinating provider's published Edges
Service client before undraining. Installation success and `--version` are
local checks, not proof of live worker readiness. `status` inspects the selected
binary while the manager is stopped.

For a failed upgrade, keep the Worker drained, stop the runner, then:

```sh
python3 manage.py rollback
python3 manage.py run -- --config /absolute/path/runner.json \
  --codex-home /absolute/path/codex-home --version-pin YOUR_TESTED_CODEX_VERSION
```

Rollback switches only the executable. It does not roll back journals, harness
sessions, credentials, or configuration. Only roll back across versions whose
state formats were verified compatible; matching wire protocols alone does not
prove this. If the upgraded runner wrote an incompatible state format, keep it
stopped and recover from a tested backup instead. This helper does not install a
launchd service or automatically retry failed jobs.
