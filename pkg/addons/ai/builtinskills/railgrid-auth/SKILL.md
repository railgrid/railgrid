---
name: railgrid-auth
description: Add sign-in, show my orders, and protect personal data with Railgrid Auth.
tags: [auth, apps, code]
---

Use Railgrid Auth for first-party sign-in to this Railgrid project. It gives
the app a stable, opaque user ID and an optional display name. It does not add
organization membership or third-party identity providers.

Before changing platform auth, inspect the project's authentication setting in
the console (**Publishing / Authentication** settings, or `GET
/apis/apps.ai.railgrid.ai/v1alpha1/projects/<name>/authentication`). Discussion,
code examples, and loading this skill are read-only. Enable Railgrid Auth
(`POST /apis/apps.ai.railgrid.ai/v1alpha1/projects/<name>/authentication` with
`{"enabled":true}` or via project settings) only after the project owner
explicitly asks to enable or set up Railgrid Auth. Do not change the setting
because the user only asked how auth works or asked for an implementation
discussion.

Use `supported`, `supportReason`, and `supportMessage` from that inspection
before enabling. If `supportReason` is `pending`, explain that the Template
status is still being checked and retry only after it becomes Ready. If it is
`template_not_selected`, choose an auth-supporting Template for this Project
through the existing selection flow. If an existing Template reports
`not_declared`, `invalid_contract`, or `unknown_version`, do not switch or
update that Project's Template to enable auth; explain the reported reason and
recommend a new Project from a Template that explicitly supports Railgrid
Auth. If `template_missing` is reported, explain that the selected Template is
unavailable and keep the existing setting unchanged. An already-enabled
setting stays enabled when its support status cannot be verified; disabling
remains available.

Railgrid's app-auth gate owns login, logout, the browser session cookie, and
the signed app identity header. The generated app owns its `/api/me` route and
all user-owned records. Add the pinned server dependency
`"@railgrid/auth-node": "0.1.1"`, then use the
SDK's Express/Connect middleware to verify `X-Railgrid-App-Identity`. Use the
opaque `user.id` as the database key. `displayName` is optional and is only for
presentation. Do not use email as the key, persist the assertion, put it in a
browser bundle, or trust a user ID supplied by the browser. The trusted runtime
also injects issuer, audience, origin, and platform-stamped instance UID
configuration; do not replace those values with request data.

Use the API component's normal dependency reload after updating the manifest.
Follow the preview checks in `express.md` before reporting that sign-in works.

Link sign-in to `/__railgrid/auth/login?returnTo=/`. Send logout as a same-origin
`POST` to `/__railgrid/auth/logout`. A `401` from an app API means the browser
session expired; show a sign-in-again link instead of reading, storing, or
refreshing a token in React.

Load the relevant supporting resource before changing code or data ownership:

- `express.md` for backend middleware and an app-owned `/api/me` endpoint.
- `react.md` for login, logout, and expired-session UI without browser tokens.
- `ownership.md` for SQL ownership keyed by the Railgrid user ID.
- `migration.md` before linking existing app accounts.

Who can sign in is who can open the app. The development preview signs in
the workspace's members only. Production signs in the workspace's members and
the people production is shared with (Share, or approving them under Railgrid
Auth in the project settings); making production public lets anyone open it but
does not let anyone sign in. A person who is refused sees why on the platform's
sign-in page; the app sees no request for them.

This v1 supports existing Railgrid accounts only. If existing app records have
another owner key, stop before assigning them to the first Railgrid user. Ask
the project owner which users own those records and what linking policy to
apply, then migrate only from an approved mapping. Do not add organization
membership or a third-party identity provider under this skill.
