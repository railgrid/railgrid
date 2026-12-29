---
name: build-app
description: Create, build, edit, sync, verify, and publish web apps in Railgrid using apps__* tools. Load this skill before calling apps__create_project or modifying a project.
tags: [apps, code, ui]
---

Use this guide whenever building, modifying, debugging, or publishing a web application in Railgrid (`apps__*` MCP tools). Note: if the user explicitly asks to build a Railgrid **add-on** (custom KRM kinds, reconcilers, and console pages in Go + Vue), load `system:build-addon` instead.

> **Tool names.** This guide writes project tools as `apps__*`, the name hosted Railgrid agents see. Through a workspace's own MCP endpoint (Claude Code, Codex, Cursor) the same tools are `agents__*`, for example `agents__create_project`. Use whichever prefix your tool list shows.

## 1. Clarify only when the request has no goal

- Never ask the user for a workspace ID, cluster ID, database choice, networking layout, or infrastructure template name unless two fundamentally incompatible goals require their decision. Translate technical choices into product outcomes.
- If the user's request has no concrete app goal yet (for example, `"I want to build an app"`), ask 1–2 brief questions about what the app should do first before calling `apps__create_project`.
- Once you know what to build, proceed end-to-end: choose a clean kebab-case project slug (e.g., `todo-app`, `expense-hub`), human-readable `displayName`, and explicit `templateName`, create the project, implement the app inside the project's files, sync and inspect the development sandbox, and report verified facts.

## 2. Choose the right template explicitly

Always call `apps__list_templates` before `apps__create_project`, and always pass an explicit `templateName` (never leave `templateName` blank for a web app):

- **`simple-webapp`**: Default choice for landing pages, dashboards, client-side SPAs, browser tools, or single-container Node HTTP apps (`0.0.0.0:$PORT`, static assets in `public/`, single sandbox component `app`).
- **`application`**: Default choice for full-stack web apps needing persistence, shared state, or accounts: `web/` (Vite frontend) + `api/` (Node/Express server on `/api/*` with `/api/health`) + managed PostgreSQL (`DATABASE_URL`, same-origin `/api/*` proxied to `api`, static assets in `web/public/`). Do not provision a separate Postgres instance when `application` already supplies `DATABASE_URL`.
- **`addon` / `addon-database` / `addon-backend`**: **Only** for Railgrid platform add-ons. Never pick an `addon*` template for a general web app.

For an existing or imported project without a development template yet, inspect its files (`apps__list_files`, `apps__read_file`) and call `apps__select_project_template` to bind the matching template before syncing or starting its development sandbox.

Load supporting resource `templates.md` with `skills_read` (`path`; or `apps__read_guide` with `build-app/templates.md`) for directory layout, `AGENTS.md`, port/bind rules, and PostgreSQL retry-loop requirements.

## 3. Create and implement inside project files

1. Call `apps__create_project` with `{ name, displayName, description, templateName, prompt }`.
2. Immediately call `apps__list_files` and read `AGENTS.md` and the root/component `package.json` (`apps__read_file`) to inspect the exact scaffold contract before editing.
3. Implement directly in the project's files using `apps__write_file`, `apps__edit_file`, and `apps__delete_file`. Never dump standalone HTML/code blocks in chat instead of modifying the project workspace.
4. Keep previewable source inside the template's declared component directories (`web/` and `api/` on `application`; repo root / `src/` / `public/` on `simple-webapp`). Keep `package.json` `dev` and `start` scripts working and listening on `0.0.0.0:$PORT`.
5. Wait for `apps__write_file` / `apps__edit_file` receipts (`version`) before replacing/updating the same path; if an edit fails due to a stale version, re-read the file and retry.
6. If the app needs first-party user sign-in or per-user data ownership, load `system:railgrid-auth` (or `apps__read_guide` `railgrid-auth/SKILL.md`) before writing auth code.
7. If the app or specific routes will be embedded inside Documents or Slides, load `system:railgrid-embed` (or `apps__read_guide` `railgrid-embed/SKILL.md`) to author `railgrid-embed.json` and wire `@railgrid/embed`.
8. Never invent commits: Railgrid's reconciler commits workspace edits to the project repository automatically. Check `apps__list_checkpoints` when inspecting history.

## 4. Sync, verify, and report evidence honestly

1. After editing files, call `apps__sync_development` to push edits into the running development sandbox, then inspect `apps__development_status` and `apps__development_logs`. If you run a plain Node server without `--watch`, call `apps__restart_development` after syncing source edits.
2. Keep workspace edits, sync status, runtime status, and actual app behavior as separate facts:
   - Never claim the live preview works unless `apps__development_status` / logs / preview checks confirm it is running and serving without error.
   - Follow repair-or-stop discipline: if `apps__sync_development` or `apps__development_logs` fails with an environment blocker (e.g., `503: the add-on runs without a runtime cluster`), do not loop on the same failing call — report the exact blocker clearly once.
3. Load `sandbox-and-publishing.md` with `skills_read` (`path`; or `apps__read_guide` `build-app/sandbox-and-publishing.md`) for verification, common failure modes, and promoting to production (`apps__promote_project`).
