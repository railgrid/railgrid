# `@railgrid/auth-node`

`@railgrid/auth-node` is the organization-scoped server package. Pin it in the
server component's manifest so development and production install the same version:

```json
{
  "dependencies": {
    "@railgrid/auth-node": "0.1.1"
  }
}
```

Railgrid's app proxy handles browser login and logout. A login link points to
`/__railgrid/auth/login?returnTo=/`; logout is a same-origin `POST` to
`/__railgrid/auth/logout`. The proxy strips inbound identity headers and adds a
short-lived, hub-signed assertion as `X-Railgrid-App-Identity` on `/api/`
requests. The SDK verifies only that header with Ed25519 keys fetched from the
fixed URL `<RAILGRID_AUTH_ISSUER>/jwks`.

The trusted runtime supplies these values:

- `RAILGRID_AUTH_ISSUER`: canonical HTTPS issuer, such as
  `https://hub.example/services/authentication/apps/identity`.
- `RAILGRID_AUTH_AUDIENCE`: `<ProjectUID>/<environment>`, such as
  `01J.../production`.
- `RAILGRID_AUTH_ORIGIN`: the exact published HTTPS origin, such as
  `https://orders.example`.
- `RAILGRID_AUTH_INSTANCE_UID`: the platform-stamped UID for this app instance.
  The SDK requires an exact match with the signed `railgrid_instance_uid` claim.

The issuer, audience, and origin are read from environment variables only.
The SDK rejects insecure or non-canonical URLs, derives the JWKS URL itself,
does not follow redirects, and never reads a bearer token or identity from
application input. Its JWKS cache lasts at most five minutes; a `kid` miss
causes one bounded refresh attempt. During a JWKS outage, a previously cached
key remains usable only for the maximum assertion lifetime after cache expiry,
and each assertion's signature and expiration are still checked.

## Express integration

The package has no Express runtime dependency. Its middleware uses the standard
Express/Connect `(req, res, next)` shape:

```js
import express from 'express';
import { createRailgridAuth } from '@railgrid/auth-node';

const app = express();
const railgridAuth = createRailgridAuth();

app.use('/api', railgridAuth.middleware());

// This is the app's own route and response shape.
app.get('/api/me', async (req, res) => {
  const user = await railgridAuth.getUser(req);
  res.json(user); // { id, displayName? }
});
```

For a route that permits anonymous requests, use `getOptionalUser(req)` instead
of required middleware. It returns `null` only when the identity header is
absent; a supplied but invalid assertion still rejects with `401`.

Missing or invalid identity returns a structured `401`; a bad `Origin` on a
mutation returns `403`; and a JWKS outage without a usable cached key returns
`503`. Authenticated `POST`, `PUT`, `PATCH`, and `DELETE` requests must carry
the exact configured `Origin`. `GET`, `HEAD`, and `OPTIONS` do not use this
CSRF check. The user ID is the opaque `sub`; `displayName` comes from the
optional signed `name` claim. Email is deliberately omitted so apps do not
accidentally make it their account key.

Do not send the assertion to browser code, place it in local storage, or use
the browser's `Authorization` header as an alternate identity source. Browser
code calls the app's own `/api/*` routes. On a `401`, show a sign-in-expired
state with a link to `/__railgrid/auth/login?returnTo=/`. The assertion never
needs to reach React.

The first-party v1 flow covers existing Railgrid accounts. It does not add
organization membership or third-party identity providers. See the apps add-on's
built-in `railgrid-auth` skill for ownership and migration guidance.

## Local checks

```sh
npm test
npm run test:install
```

The install check packs the local artifact and imports it from a clean consumer
under its organization package name. It does not publish to a registry.

## Versions

`0.1.1` speaks the v2 hub's Railgrid Auth contract unchanged: the hub serves
the issuer at `<hub origin>/services/authentication/apps/identity` and its keys at
`<issuer>/jwks` (`pkg/virtual-workspaces/authentication/apps_identity.go`),
the access gate forwards `X-Railgrid-App-Identity`, and the claims, key IDs and
15 minute lifetime are as before. The package moved from v1's
`provider-sdk/auth-node` to `pkg/addons/apps/sdk/auth-node`, beside the apps
add-on that wires Railgrid Auth into generated apps and ships the
`railgrid-auth` skill that pins it. No release is needed for v2; apps pinned to
`0.1.1` keep working.

## Release

The organization-owned package is `@railgrid/auth-node`, with repository
`railgrid/railgrid`, workflow filename `auth-node-release.yaml`, as its npm
trusted publisher. See
[npm trusted publisher setup](https://docs.npmjs.com/trusted-publishers/).

The release workflow runs only for `auth-node/v<version>` tags matching
`package.json`. It tests the SDK, installs the packed artifact in a clean
consumer, publishes publicly with provenance using GitHub OIDC, then verifies
the registry install. It stores no npm publishing token. Bump the pin in
`pkg/addons/apps/builtinskills/railgrid-auth/` (SKILL.md and express.md) in
the same change as a new version.
