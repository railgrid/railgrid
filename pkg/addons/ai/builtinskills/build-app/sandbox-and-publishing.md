# Sandbox Sync, Verification, Checkpoints & Publishing

## 1. Syncing & inspecting the development sandbox

Workspace file writes (`apps__write_file`, `apps__edit_file`, `apps__delete_file`) update the project's durable working copy and trigger Railgrid's background reconciler:
- Call `apps__sync_development` after completing a coherent batch of edits so changes reach the running development container immediately.
- Call `apps__development_status` to check `developmentComponents`, sandbox running state, and the preview URL.
- Call `apps__development_logs` (passing `component`: `"app"` for `simple-webapp`, or `"api"` / `"web"` for `application`) whenever diagnosing build/startup errors or verifying server readiness.
- Call `apps__restart_development` if you modified dependencies (`package.json`) or replaced a non-watch server (`node server.mjs` without `--watch` or Vite HMR).

### Common failure modes
- **`503: the add-on runs without a runtime cluster`** (or `502` wrapping `503`): The workspace's `infrastructure` provider has no runtime cluster attached (`kro` disabled). Stop calling `sync_development` / `development_logs` repeatedly; inform the user that the workspace edits are saved, while the live sandbox/preview requires an active runtime cluster.
- **A bare `HTTP 502` from every project tool**, `apps__list_templates` included: the server behind the projects API is not reachable. Try once more, then report it; creating the project again does not help. A workspace that still binds the retired `apps` add-on next to `agents` fails this way until an admin removes the old binding.
- **No `package.json` or wrong component path**: If `package.json` is missing at the component root, `simple-webapp` falls back to serving static files or fails sync (`502`). Verify files are in the component root (`/` or `web/` + `api/`).
- **Version conflict on edit**: Re-read the file with `apps__read_file` to get the fresh `version` token and retry the edit.
- **Private preview URL answers `302`**: Development previews are `private` or `restricted` by default so non-browser clients (curl) redirect to platform auth. Verify runtime behavior via `apps__development_status` and `apps__development_logs` rather than expecting unauthenticated `curl` on a private preview URL. For visual inspection or screenshots, the workspace browser tools (`web__browser_navigate` and `web__browser_take_screenshot`) authenticate automatically to private workspace previews. If your tool list has no `web__browser_*` tools, as over a workspace's MCP endpoint, ask the user to open the preview URL and say you have not seen the page yourself.

## 2. Repository commits & checkpoints

- Railgrid commits changed working-copy files to the project's repository automatically.
- Use `apps__list_checkpoints` (`project`) or `apps__get_project` to verify real committed SHAs and timestamps before citing any commit.
- File size limits: 256 KiB per workspace UTF-8 file; up to 500 files / 48 MiB total per commit/sync bundle.

## 3. Promoting to production

- Only promote when the user asks to publish/deploy or when the development build is verified.
- Check `apps__list_checkpoints` and `apps__get_project` first, then call `apps__promote_project` (optionally pinning `commitSHA`).
- On `application`, ensure `GET /api/health` returns `200` and both `web` and `api` `npm run build` / `npm start` scripts work cleanly in production mode.
