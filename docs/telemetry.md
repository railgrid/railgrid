---
layout: default
title: Telemetry
description: "Anonymous console usage and instance reporting, on by default: what is sent, what never is, and how to turn it off"
---

# Telemetry

A released Railgrid hub reports two things to Railgrid, anonymously, unless
you turn it off:

- **Console usage**: which pages of the console are opened, which marked
  controls are clicked, and server-confirmed lifecycle outcomes. It shows
  where people go and where they stop.
- **An instance report**: once a day, that this installation exists, which
  version it runs, and roughly how big it is. It is how Railgrid knows how
  many self-hosted hubs there are and which versions are still in use.

Both go to `https://telemetry.railgrid.ai`, a self-hosted
[Umami](https://umami.is) (open source) run by Railgrid. Neither carries a
hostname, a user, an organization, a workspace or a resource name, and no
browser address is sent. [What is never sent](#what-is-never-sent) is the full
list; [the instance report](#the-instance-report) shows the whole payload.

Only a tagged release (`v1.2.3`, `v1.2.3-rc.1`) reports to Railgrid. A hub
built from a checkout, run locally or started by a test suite has no built-in
destination and sends nothing.

## Turning it off

In your `Platform` resource:

```yaml
spec:
  hub:
    telemetry:
      enabled: false
```

or `--telemetry=false` on the `railgrid-hub` binary. A hub started this way:

- does not register the `/services/telemetry` virtual workspace
  (`POST /services/telemetry/events` and `POST /services/telemetry/public` are
  not served),
- omits `"telemetry": true` from `/config.json`, which is the portal's only
  signal, so the portal records nothing, stores nothing and sends nothing,
- sends no instance report and makes no outbound telemetry call at all.

To keep console usage and turn off only the instance report:

```yaml
spec:
  hub:
    telemetry:
      instanceReport: false
```

or `--telemetry-instance-report=false`.

A hub whose network cannot reach `telemetry.railgrid.ai` needs no setting:
delivery is best effort, nothing is retried or queued without bound, and a
request is never slowed by it.

To check what a running hub does, inspect `/config.json` on the console host
(`"telemetry": true` means the console relay is active) and check the hub's
startup logs (`Console telemetry enabled` / `Anonymous instance report enabled`).

## Sending console usage to your own backend

To see how your own users use the console, point the hub at an Umami instance
you run. Create a website in it and configure both its URL and website ID:

```yaml
spec:
  hub:
    telemetry:
      url: https://telemetry.example.com
      websiteID: 6ac408ea-8b0d-4a6e-b7f1-5d369db5bb19
```

or `--telemetry-url` and `--telemetry-website-id` on the binary. Both are
required together; the hub and CRD validation refuse one without the other.

Console events then go **only** to your backend and none go to Railgrid. The
instance report is separate and still goes to Railgrid on tagged releases until
you turn it off as above. This works on any build, including development builds.

The portal picks a change up on its next load via `/config.json`. No rebuild is
needed.

Your own backend gets more than Railgrid's does, because it is yours: the
hub's external hostname, the browser's IP address (see
[The browser address](#the-browser-address)), the origin a user arrived from,
and the names of custom add-ons you installed. Set
`spec.hub.trustedProxyCIDRs` (`--trusted-proxy-cidrs`) if the hub sits behind a
reverse proxy. Without it the hub sees every browser as the proxy's address.

## The instance report

One event a day, the first one five to ten minutes after the hub starts, sent
by the elected leader replica:

| Field | Example | Notes |
| ----- | ------- | ----- |
| Instance ID | `3f1c9a52-7d0e-4b6a-9c11-0e5d2a7b8f34` | one-way hash of the `root:railgrid:system:controllers` Workspace UID |
| `version` | `v0.4.6` | the hub's release |
| `kcp` | `embedded` \| `external` | |
| `auth` | `oidc` \| `static` \| `oidc+static` | which sign-in is configured, not its issuer |
| `organizations` | `6-20` | a size class, never the exact count; personal organizations excluded |
| `users` | `101-500` | a size class, never the exact count |
| `addons` | `agents,data-warehouse,edges` | core add-ons configured, **only** those Railgrid publishes |
| `other_addons` | `1` | a size class of how many other core add-ons are configured; their names are not sent |

The size classes are `0`, `1`, `2-5`, `6-20`, `21-100`, `101-500` and `500+`.

## How events travel (v2 architecture)

In v2 the console (`spec.externalURL`) and kcp's API (`spec.apiURL`) are on
separate origins:

- The console reads `/config.json` from its own origin to learn `telemetry: true`.
- The portal posts batched neutral events to `apiURL`:
  - `POST /services/telemetry/public` (anonymous, rate-limited per IP; accepts
    only `login` and `auth-callback` page views and `sign_in` clicks with
    `method: oidc | token`).
  - `POST /services/telemetry/events` (authenticated via kcp `TokenReview`).
- kcp forwards `/services/telemetry` to the hub as part of `hubPathPrefixes`
  (`--unauthenticated-paths`).
- The hub's `telemetry.WithRequest` middleware attaches the caller's IP and
  User-Agent to the request context so virtual workspace handlers can record
  authoritative outcomes via `telemetry.Recorder`:
  - `user_signed_up` (`method: oidc | token`, `source: organic | invited`) —
    recorded in `authentication` only when a brand-new `User` object is created
    or a pending invited `User` is adopted on first OIDC sign-in.
  - `organization_created` — recorded in `tenancy` after creation settles.
  - `workspace_created` — recorded in `tenancy` after creation settles.
  - `member_invited` (`scope: org | workspace`) — recorded in `tenancy` when a
    new invite membership is created.
  - `addon_bound` (`addon: <core-name> | org-addon`) — recorded in `extensions`
    after binding succeeds.

## What is never sent

Neither destination ever receives:

- A user's email, name, ID, or bearer token.
- An organization or workspace name or ID (route patterns keep `:orgID` and
  `:workspaceID` as placeholders).
- Query strings, fragments, form inputs, prompts, or error messages.
- The path inside an add-on's page (`/:subPath` is dropped).
- The name of an organization's own add-on (`addon-*` is reported as
  `org-addon`).

When reporting to Railgrid's built-in destination, the hub additionally strips:

- The browser's IP address (replaced with a hash of `instanceID + userAgent`).
- The external referrer origin.
- Any add-on name outside Railgrid's published list (replaced with `other`).

The hub enforces this contract server-side: invalid types, malformed names,
query strings in routes, and oversized properties are discarded before delivery.

### The browser address

This applies only when sending console usage to **your own** backend; the hub
never forwards a browser address to Railgrid.

The hub passes the browser's IP address and User-Agent to Umami, which hashes
them with a rotating salt into an anonymous session ID and does not store the
address. When your marketing site reports to the **same website ID**, a visitor's
marketing session and console session join into one session without passing an
identifier between them.

## Adding events

### In the portal

Mark a control with `data-track`:

```html
<button data-track="bind_addon" data-track-placement="catalog">Enable</button>
```

- Event names are `lower_snake_case`, start with a letter, at most 64 characters.
- `data-track-*` labels are short fixed strings. Never bind tenant data (names,
  emails, user input) into a `data-track-*` attribute.

For non-click outcomes or flow steps, call `trackEvent(name, props)` from
`@/telemetry/track`.

### In an add-on UI

Clicks inside a core add-on element (`<railgrid-addon-*>`) are captured by the
same document listener. For outcomes, call the optional `track` callback on
`railgridContext`:

```ts
ctx.track?.('table_imported', { source: 'catalog' })
```

The host labels every core add-on event with `addon: <name>` (bundles cannot
spoof it). Organization add-ons (`addon-*`) are tenant-authored code: the host
drops all clicks inside their elements and provides a no-op `track` function.

Core agent chat surfaces emit `chat_message_sent` (`surface: chat | overlay |
embedded`) once a turn request is accepted by the server. It is count-only and
never carries prompt text, agent names, attachments, or skills.

### Core product events

All events below are count-only and carry only fixed enum labels (never prompts,
resource names, error messages, URLs, or tenant identifiers). Add-on events
automatically include `addon: <core-name>` added by the host.

- **Console & platform:** `sign_in` (`method`), `onboarding_started` /
  `onboarding_completed` / `onboarding_failed` (`start`), `onboarding_reset`,
  `create_organization`, `organization_create_failed` (`reason`), `bind_addon`
  (`placement`), `mcp_config_copied` (`client`), `mcp_token_created`.
- **`agents`:** `agent_template_select`, `agent_created` / `agent_create_failed`
  (`runtime`, `source`, `reason`), `chat_message_sent` / `chat_send_failed`
  (`surface`, `reason`), `run_finished` (`status`, `surface`),
  `approval_resolved` (`decision`, `surface`), `automation_created` (`kind`),
  `channel_connected` (`channel`).
- **`agents` (Projects UI):** `project_created` (`kind`, `source`),
  `project_published` / `project_publish_failed` (`target`, `reason`),
  `project_shared` (`visibility`).
- **`ai`:** `model_provider_created` / `model_provider_failed`
  (`provider_type`, `reason`), `model_created` (`provider_type`),
  `tool_connection_created` / `tool_connection_failed` (`kind`, `auth`,
  `reason`), `skill_created` (`source`).
- **`edges`:** `edge_wizard_started`, `edge_created` (`kind`),
  `edge_command_copied` (`kind`), `edge_connected` (`kind`),
  `edge_harness_enabled` (`harness`).
- **`code`:** `code_connection_created` / `code_connection_failed`
  (`provider`, `auth`, `reason`), `repository_created` /
  `repository_create_failed` (`mode`, `reason`).
- **`infrastructure`:** `infra_template_selected`, `infra_instance_created`,
  `infra_instance_create_failed` (`reason`).

## Changing the backend

The portal and add-ons speak only the neutral event shape above. The only file
that knows about Umami is `pkg/hub/telemetry/umami.go`, behind the `Sink`
interface. The built-in destination and anonymization rules live in
`pkg/hub/telemetry/builtin.go`; the daily report lives in
`pkg/hub/telemetry/instance.go`.
