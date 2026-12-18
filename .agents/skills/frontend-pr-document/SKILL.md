---
name: frontend-pr-document
description: >-
  Creates a Railgrid Worksuite document with uploaded before and after
  screenshots in the Railgrid-dev workspace and links it in the pull request
  body whenever a change has frontend or visible UI impacts. Use this skill
  early when starting frontend work (to capture before screenshots against the
  base state) and always before opening or updating a PR with UI changes in the
  railgrid repository.
---

# Frontend PR Document

Whenever creating or updating a pull request in `railgrid` that has frontend or visible UI impacts, you **must** create a new Railgrid Worksuite document containing uploaded **before** and **after** screenshots and link that document in the PR body.

## When to Apply

- **Required** for any PR with visible frontend/UI impact, including changes under `portal/**`, `pkg/addons/*/portal/**`, stylesheets, layouts, components, routes, micro-frontends, or backend changes that visibly alter rendered UI state.
- **Skip** for purely backend, CLI, CI, test, or documentation changes with no visible UI impact.
- Activate **before** editing UI code so **before** screenshots can be captured cleanly against the base state (`main` or the pre-change commit).

## Target Workspace

Always create the document in the Railgrid-dev workspace:

- **Documents URL**: `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/addons/worksuite/documents`
- **MCP Access page** (for minting a Workspace Token): `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/mcp-access`
- **Organization ID**: `151b156d-fb38-4f3e-a335-6865dd3f56e0`
- **Workspace ID**: `a1201795-bbf2-4fcb-98ef-b9f637ff96b0`
- **Canonical document URL** (from Worksuite's `documents/documents/{name}` route):
  `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/addons/worksuite/documents/documents/<docName>`

## Procedure

### 1. Capture Before and After Screenshots

1. **Before**: Capture screenshots of every affected view and interactive state in the pre-change state (`main` or the base commit, using a separate worktree or prior to making UI edits).
2. **After**: Capture screenshots of the exact same views and states after applying the change, running against the real portal/backend.
3. Match viewport dimensions, routes, theme, and relevant data across each before/after pair so differences are immediately obvious.
4. Use **PNG**, **JPEG**, **GIF**, or **WebP** format and keep each image under **8 MiB** (Worksuite's upload limit).
5. Keep temporary screenshot files out of git commits unless explicitly requested. Never capture auth tokens, secrets, or sensitive credentials in screenshots.

> **Browser subagent tip**: If a sandboxed browser subagent rejects `take_screenshot` file paths outside the workspace roots, capture screenshots inline and copy the offloaded PNG from `.system_generated/steps/<n>/media_0.png` to a temporary directory before uploading.

### 2. Create the Railgrid Document and Upload Screenshots

Create a new document in the Railgrid-dev workspace titled clearly for the PR (for example, `PR: <short PR title>`, optionally updated to `PR #<number>: <short PR title>` once opened).

> **Attachment rule**: Always upload screenshots directly to the Worksuite document so they are stored as `worksuite-image://<imageID>` attachments. Never embed external `http(s)://` image URLs (blocked by Portal CSP `img-src 'self' data: blob:`) or inline raw `data:image/...` URIs.

Use the first available option below:

#### Option A: Headless ServiceAccount Workspace Token + Helper Script (Primary)

Uses [scripts/create_pr_doc.py](./scripts/create_pr_doc.py) (zero external dependencies, Python 3 stdlib only) to call the Worksuite HTTP verb API directly with a ServiceAccount-backed Workspace Token (`tenants.railgrid.ai/v1alpha1`).

**One-time setup:**
1. Open the Railgrid-dev **MCP Access** page:
   `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/mcp-access`
2. Mint a Workspace Token (for example, `frontend-pr-docs`).
3. Set these variables in your environment **or** in `~/.config/railgrid/frontend-pr-document.env` (`chmod 600`, or point `RAILGRID_DEV_ENV_FILE` to another path):
   - `RAILGRID_DEV_MCP_URL` — full MCP endpoint URL (`https://<api-host>/services/mcp/clusters/<cluster>/mcp`); `API URL` and `cluster` are derived automatically
   - `RAILGRID_DEV_TOKEN` — minted Workspace Token bearer (never print or commit)
   - *(Optional instead of `RAILGRID_DEV_MCP_URL`)*: `RAILGRID_DEV_API_URL` and `RAILGRID_DEV_CLUSTER`

**Verify credentials:**
```bash
.agents/skills/frontend-pr-document/scripts/create_pr_doc.py --check
```

**Create the document and upload before/after screenshots:**
```bash
.agents/skills/frontend-pr-document/scripts/create_pr_doc.py \
  --title "PR: <short PR title>" \
  --branch "<branch-name>" \
  --summary "<brief summary of the frontend change>" \
  --pair "<View or flow label>::/path/to/before.png::/path/to/after.png" \
  --notes "Viewport 1440x900; verified against live portal."
```
Repeat `--pair` for multiple views/flows, or use `--image "Heading::Caption::/path/to/file.png"` or `--markdown-file <path> --upload key=/path/to/file.png` (referencing `{{image:key}}`) for custom layouts. Pass `--json` for structured output including `url`, `name`, `uid`, `images`, and `prBodySnippet`.

#### Option B: Worksuite MCP Tools (when connected to the Railgrid-dev workspace MCP server)

1. Call `documents_create` with `title`, initial `markdown`, and a unique `requestID`. Record the returned `name` and `uid`.
2. For each screenshot, call `documents_upload_image` with `name`, `documentUID`, `dataBase64` or `dataURL` (up to 8 MiB decoded), `filename`, `mediaType`, `alt`, and a unique `requestID`. Record the returned `worksuite-image://<imageID>` URI / Markdown snippet.
3. Call `documents_edit` with `name`, `documentUID`, a unique `requestID`, and patches embedding all `![caption](worksuite-image://<imageID>)` snippets. Confirm `diagnostics[]` contains no errors.
4. Construct the document URL:
   `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/addons/worksuite/documents/documents/<name>`

#### Option C: Browser UI (fallback when interactive SSO session is available)

1. Navigate to `https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/addons/worksuite/documents`. If unauthenticated, pause and ask the user to sign in.
2. Create a new document and add the title, summary, and Before/After sections.
3. Upload/insert every **before** and **after** screenshot file directly into the document.
4. Verify each uploaded image renders cleanly inside the document.
5. Copy the final document URL from the browser address bar.

### 3. Link the Document in the PR Body (Mandatory)

When opening the PR (`gh pr create`) or updating an existing PR (`gh pr edit`), always include a clickable Markdown link to the created Railgrid document:

```markdown
## Visual Changes

Before and after screenshots are documented in Railgrid: [<PR title>](https://console-dev.railgrid.ai/151b156d-fb38-4f3e-a335-6865dd3f56e0/a1201795-bbf2-4fcb-98ef-b9f637ff96b0/addons/worksuite/documents/documents/<docName>)
```

Once the PR is opened, optionally update the document title/header with the PR number and GitHub PR URL for bidirectional traceability.

### 4. Handling Blockers

If credentials are missing, expired (`401`), lack permission (`403`), or `console-dev.railgrid.ai` is unreachable, stop and inform the user so they can populate or rotate `~/.config/railgrid/frontend-pr-document.env` (or resolve access). **Do not** silently open a frontend PR without the Railgrid document link.

## Verification Checklist

- [ ] Document created in the Railgrid-dev workspace (`151b156d-fb38-4f3e-a335-6865dd3f56e0` / `a1201795-bbf2-4fcb-98ef-b9f637ff96b0`).
- [ ] Both **before** and **after** screenshots uploaded as Worksuite attachments (`worksuite-image://...`) and visibly rendered.
- [ ] PR body includes the exact clickable link to the created Railgrid document.
- [ ] No temporary screenshot files or credentials accidentally staged or committed.
