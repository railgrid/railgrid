# App Studio Templates & Component Contracts

Always call `apps__list_templates` first to inspect what templates exist in the workspace. When building an app, read the scaffold's root `AGENTS.md` and `package.json` with `apps__read_file`.

## Template selection matrix

| Template | Shape | Preview URL | Sandbox component(s) | Static assets path | Notes |
|---|---|---|---|---|---|
| `simple-webapp` | Single Vite SPA or single HTTP Node server on `$PORT` | Yes | `app` | `public/` (served at `/<file>`) | Best default for static sites, calculators, interactive SPAs, or single-process web apps |
| `application` | `web/` (Vite) + `api/` (Node HTTP/Express) + managed Postgres | Yes | `api`, `web` | `web/public/` | Same-origin `/api/*` proxies to `api`; injects `DATABASE_URL` in dev & prod |
| `addon`, `addon-database`, `addon-backend` | Go kcp API server + Vue console micro-frontend | Dev add-on | `addon` | `portal/` | **Only** when building a Railgrid add-on (`system:build-addon`); never for web apps |

## Non-negotiable layout & runtime rules

1. **Component directories**:
   - On `application`, previewed code lives under `web/` and `api/`. Files outside `web/` and `api/` will sync and commit, but are **never served** by the development sandbox.
   - On `simple-webapp`, previewed code lives in the root (`src/`, `index.html`, `public/`, or your server entrypoint configured in `package.json`).
2. **Dev sandbox toolchain is Node.js**:
   - Ensure `package.json` exists at the component root (`package.json` for `simple-webapp`; `web/package.json` and `api/package.json` for `application`) with both `dev` (used by sandbox) and `start` (used by production image builds) scripts.
   - Bind servers to `0.0.0.0` on `process.env.PORT` (`const port = Number(process.env.PORT || 8080)`).
   - Do **not** add a `Dockerfile` expecting it to change the development preview: dev sandboxes always run the template's Node toolchain, while a `Dockerfile` only affects production container builds.
3. **`simple-webapp` with a custom Node server**:
   - The starter `simple-webapp` `AGENTS.md` may describe a Vite-only app. If you replace Vite with a single Node HTTP/Express server serving both API routes and static UI on `0.0.0.0:$PORT`, keep `package.json` `dev` and `start` aligned and update `AGENTS.md` if needed so later turns understand the architecture.
4. **`application` PostgreSQL contract**:
   - Managed PostgreSQL is injected as `DATABASE_URL` in both development and production (`application` has no external `connections` input; do not provision another database).
   - Keep `GET /api/health` returning HTTP `200` (CI smoke tests probe it before building/promoting).
   - Retry initial DB connection **and run schema migrations (`CREATE TABLE IF NOT EXISTS ...`) inside that retry loop** with `sslmode=disable` — Postgres may still be warming up when `api` starts right after deploy/restart.
5. **Integrations & add-on actions**:
   - Never fabricate integration aliases, provider credentials, or backend URLs in browser code. Only call configured integration aliases explicitly listed in the project from server code.
