---
name: build-skill
description: Design, validate, create, or improve a reusable workspace Skill (SKILL.md and supporting files) using ai__* tools. Use when the user asks to build, author, edit, or customize a skill.
tags: [planning, writing]
---

Use this guide whenever creating, improving, or customizing a reusable Railgrid workspace `Skill` (`ai.railgrid.ai/v1alpha1`) via the `ai__*` MCP tools.

## 1. Check the catalog first

- Call `skills_search` before authoring anything to see whether a platform (`system:*`), add-on (`addon:*`), or workspace (`workspace:*`) skill already covers the workflow.
- If the user wants to improve an existing workspace skill, read it first with `skills_read` (and any supporting files you need to inspect).
- Platform (`system:*`) and add-on (`addon:*`) skills are **read-only**. To customize one, read it and create a new workspace skill with `ai__create_skill` (keeping any `license` / `metadata` credit if it derives from third-party work).

## 2. Clarify only what is missing

- If the goal, trigger condition, or key steps are ambiguous, ask 1–3 focused questions before drafting.
- Use `ask_user` when available; otherwise ask directly in chat (for example on harness runtimes without `ask_user`).
- Skip questions you can answer by inspecting the conversation, workspace skills, or bound add-ons.

## 3. Authoring standards for Railgrid `SKILL.md`

- **Object name (`name`)**: lowercase kebab-case DNS subdomain (no colons, slashes, or uppercase), matching the frontmatter `name` unless there is a good reason to differ.
- **Trigger `description`**: required **single line** explaining both *what* the skill does and *when* agents should activate it. `skills_search` matches against this line, so be specific.
- **`tags`**: choose up to 16 tags from the recommended vocabulary (`writing`, `design`, `ui`, `slides`, `documents`, `sheets`, `data`, `code`, `apps`, `addons`, `auth`, `planning`). Lowercase letters, digits, and hyphens only.
- **No authority-bearing frontmatter**: never emit `context`, `agent`, or `model` in YAML frontmatter—Railgrid refuses them because skills are guidance, never authority.
- **Progressive disclosure**: keep `SKILL.md` focused and concise (under ~8 KiB). Put bulky checklists, templates, schemas, or reference docs in `resources` (for example `references/<topic>.md` or `examples/<name>.md`) and reference them by relative path from `SKILL.md`.
- **Concrete verification**: end procedural skills with clear verification / done criteria. Do not restate generic advice an LLM already follows.

Example frontmatter:

```yaml
---
name: release-check
description: Verify canary health and rollback criteria before promoting a release. Use when reviewing or promoting production rollouts.
tags: [code, planning]
---
```

## 4. Validate and confirm before saving

1. Call `ai__validate_skill` with the drafted `name`, `document`, and `resources` (if any). Fix every reported error and review any warnings (dropped tags, name mismatch, oversized body).
2. Present a concise markdown proposal in chat containing:
   - Action (`Create` or `Update`) and target ID (`workspace:<name>`)
   - Trigger `description` and `tags`
   - Supporting files (paths added, updated, or removed)
   - Key instructions / steps (or a concise summary of changes when updating)
3. Confirm before writing:
   - If `ask_user` is available, ask with discrete options such as `(Recommended) Create workspace skill "<name>"` (or `Update workspace skill "<name>"`), `Adjust draft first`, and `Cancel`.
   - Otherwise, ask the user directly in chat and wait for their confirmation before calling `ai__create_skill` or `ai__update_skill`.

## 5. Persist and hand back

- For a new skill, call `ai__create_skill`.
- For an existing workspace skill, call `ai__update_skill`. It performs safe partial updates:
  - Omit `document` to keep the existing `SKILL.md`.
  - Pass `upsertResources` to add or replace only the named files (untouched supporting files stay intact).
  - Pass `removeResources` to delete named paths.
- After saving, report the skill ID (`workspace:<name>`) and remind the user they can invoke it in chat with `/<name>`, find it via `skills_search`, or pin it in an Agent's **Skills** tab.
