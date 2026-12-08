# `@railgrid/actions-node`

This server-only SDK calls an App Studio project's approved integration
actions through the apps add-on's `integration-actions` verb, a kcp custom
subresource on the Project. Pin it in the server component's `package.json`:

```json
{
  "dependencies": {
    "@railgrid/actions-node": "0.3.0"
  }
}
```

```js
import { createActionsClient } from '@railgrid/actions-node';

// Reads RAILGRID_ACTIONS_BASE_URL and RAILGRID_ACTIONS_TOKEN_FILE.
const railgrid = createActionsClient();

const rows = await railgrid.integration('sales').invoke('query_table/v1', {
  columns: ['order_id', 'total'],
  limit: 25,
});
```

## What the platform provides

While the project has an approved action in force, the development sandbox's
API container gets:

- `RAILGRID_ACTIONS_BASE_URL`: the project's verb,
  `https://<kcp>/clusters/<cluster>/apis/apps.ai.railgrid.ai/v1alpha1/projects/<project>/integration-actions`
  (kcp's external address may carry a path prefix). The SDK appends only the
  integration alias; it accepts no other address.
- `RAILGRID_ACTIONS_TOKEN_FILE`: `/var/run/secrets/railgrid/actions/token`, a
  short-lived token of the Project's ServiceAccount. The apps add-on hands a
  new one to infrastructure's `actions-credential` verb before half of it is
  spent and the file is replaced in place; the SDK reads it on every request.
  Until an action is approved, and after the last is revoked, the file is
  absent and a call fails with `credential_file_unavailable`.
- `NODE_EXTRA_CA_CERTS`, when kcp's certificate needs a CA beyond the system
  roots (the dev loop's self-signed one).

Production workloads get no token today: the SDK works in the development
sandbox only.

## The wire

```
POST <RAILGRID_ACTIONS_BASE_URL>/<alias>
Authorization: Bearer <token>
{"input": {"action": "<name>", "actionVersion": "<version>", "input": {...}}}
```

With `{ sendAs: 'body' }` the payload goes as `body` instead of `input`, for
add-ons whose verbs take their request whole. The apps add-on checks that the
action is approved, not revoked and that its contract is unchanged since it was
reviewed, then calls the target add-on's verb as the project. It answers with
its verb envelope:

```json
{"requestID": "...", "addon": "apps", "verb": "integration-actions",
 "resourceRef": {"apiVersion": "apps.ai.railgrid.ai/v1alpha1", "kind": "Project", "resource": "projects", "name": "<project>"},
 "result": ...}
```

or `"error": {"code", "message", "retryable"}` in place of `result`.

`invoke` returns `result`. `invokeEnvelope` returns the validated envelope.
Aliases, action names and versions follow the add-on's identifier rule
(`[A-Za-z_][A-Za-z0-9_-]{0,62}`), and actions are written `name/version`.

## Errors

An enveloped failure throws `ActionError` with the add-on's `code` (for the
gate itself Kubernetes-style reasons such as `Forbidden`, `Conflict`,
`BadRequest`, `NotFound`, `CatalogUnavailable`, `UpstreamUnavailable`; for the
action's own failure the serving add-on's code), its HTTP `status`,
`retryable` and `requestID`. Anything else, such as kcp refusing the bearer
with a Kubernetes `Status`, throws `ActionsClientError`. Both carry
`failureKind`: `authentication` (401), `authorization` (403), `route` (404),
`contract` (409), `upstream` (5xx), `request` (other statuses), or
`credentials`, `network` and `configuration` for local failures.

A 401 without the add-on's envelope means kcp refused the token: the SDK reads
the token file (or calls `getToken({ forceRefresh: true })`) once more and
retries once. An enveloped 401 is returned without a retry. A static `token`
is never retried.

## Options

`baseURL`, `token` (a static bearer string), `tokenFile`,
`getToken({ forceRefresh, signal })`, `fetch`, `allowInsecureLoopback` (HTTP to
loopback, for tests), and per request `signal`, `timeoutMs`, `requestID` (sent
as `X-Request-ID`, echoed in the envelope) and `sendAs`.

Never import the module into browser code, expose its token through
client-side configuration, or pass add-on URLs, credentials, resource
references or other topology in action input; the apps add-on refuses input
keys that name them. The SDK throws when `window` or `document` is present.

## Versions

`0.3.0` is a breaking release for the v2 platform; `0.2.x` speaks v1 App Studio
only.

- The verb is the apps add-on's, group `apps.ai.railgrid.ai` (v1:
  `ai.railgrid.ai`), and the base URL may sit under a path prefix.
- The request is wrapped as `{"input": {action, actionVersion, input}}` (v1:
  unwrapped), and `sendAs: 'body'` is new.
- The answer is the add-on's verb envelope (`addon`, `verb`, the Project as
  `resourceRef`); v1's `provider`, `action`, `actionVersion` and target
  `resourceRef` are gone. `ProviderActionError` is now `ActionError`, and
  errors no longer carry `provider` or `resourceRef`.
- Removed because v2 does not read them: `idempotencyKey`, `actionDeadlineMs`
  / `deadlineMs` (`Idempotency-Key`, `X-Railgrid-Action-Deadline-Ms`) and
  custom `headers`. Removed aliases: `baseUrl`, `requestId`, `correlationID`,
  `correlationId`, `credentialProvider`, and `token` as a function (use
  `getToken`).

## Local checks

```sh
npm test
npm run test:install
```

## Release

The package lives in `pkg/addons/apps/sdk/actions-node`, beside the apps
add-on whose verb it calls. Releases run from `actions-node/v<version>` tags
matching `package.json` through `.github/workflows/actions-node-release.yaml`,
which must be configured as the package's npm trusted publisher for
`railgrid/railgrid`. It tests the SDK and the packed artifact in a clean
consumer, publishes with provenance using GitHub OIDC, and verifies a registry
install. Publish before shipping skills or scaffolds that pin the new version.
