# Express integration

Install the exact server dependency in the app's server `package.json`:

```json
{
  "dependencies": {
    "@railgrid/auth-node": "0.1.1"
  }
}
```

For the `application` template, edit `api/package.json` and call
`apps__sync_development`. Once Railgrid syncs the change, the API component
installs dependencies and reloads the process automatically. A separate registry
lookup or install command is unnecessary. A separate `apps__restart_development`
is usually unnecessary for this manifest change. Run `apps__development_status`
and `apps__development_logs` (or `apps__restart_development` if needed) to check
sync and process health. If verification reports a blocker, use the API
component's install and startup logs to diagnose it. Report any registry or
install error and keep the pinned SDK. The production build uses the same
manifest.

```js
import express from 'express';
import { createRailgridAuth } from '@railgrid/auth-node';

const app = express();
const auth = createRailgridAuth();
app.use('/api', auth.middleware());

// The application owns this route and decides its public JSON shape.
app.get('/api/me', async (req, res) => {
  const user = await auth.getUser(req);
  res.json({ id: user.id, displayName: user.displayName });
});
```

The trusted runtime injects `RAILGRID_AUTH_ISSUER`,
`RAILGRID_AUTH_AUDIENCE`, `RAILGRID_AUTH_ORIGIN`, and
`RAILGRID_AUTH_INSTANCE_UID`. Do not set these from request parameters. The
audience is `<ProjectUID>/<environment>`; the instance UID must match the
signed `railgrid_instance_uid` claim exactly.

Only the signed `X-Railgrid-App-Identity` header is an identity source. The
access gate in front of the app strips inbound copies before adding its own
assertion, and only on requests under `/api`. The SDK checks the assertion
against the keys published at `${RAILGRID_AUTH_ISSUER}/jwks`, so the API
component must reach the platform's address. Missing or
invalid identity produces a structured `401`; a failed key lookup with no
usable cache produces `503`. Unsafe methods require the exact configured
`Origin` and receive `403` otherwise.

The user ID is the assertion's opaque `sub`. The optional signed `name` claim
becomes `displayName`. Do not return or persist the assertion, use email as a
key, or create a second auth cookie inside the app.

Inspect the project's `authentication` verb (`GET
/apis/apps.ai.railgrid.ai/v1alpha1/projects/<name>/authentication`) or
**Publishing / Authentication** settings to confirm `enabled` for the project
and `configured` and `runtimeReady` for development. Verify through the app's
preview URL so requests pass through the access gate. Check that `/api/me`
returns 401 without an app session, returns the user's ID after sign-in, and
returns 401 again after logout. Keep preview access requirements in place
during these checks. Signing in to the preview needs a workspace member's
account; someone the preview was shared with can open it but not sign in. If the browser needs the user to complete sign-in, report
which checks are pending.
