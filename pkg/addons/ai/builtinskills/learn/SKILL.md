---
name: learn
description: Reflect on the current conversation to capture corrections, conventions, or working procedures as a memory note, agent prompt update, or reusable workspace Skill. Use when the user invokes /learn or asks to remember a workflow for future sessions.
tags: [planning, writing]
---

Use this guide when the user invokes `/learn` or asks to capture lessons, corrections, or working procedures from the current conversation for future sessions.

## 1. Reflect on the session

- Review the recent conversation for:
  - Explicit user corrections or preferences
  - Failed attempts and the pitfall that caused them
  - The final working workflow, commands, or checklist
- If the user passed specific focus text after `/learn`, prioritize that topic.
- If the conversation contains no clear reusable lesson yet, say so briefly and ask what they want to capture.

## 2. Choose the right persistence tier

Route each takeaway to the narrowest Railgrid mechanism that fits:

1. **Memory note (`memory_save`)**: a small user or workspace fact, naming convention, or preference that is not a multi-step procedure.
2. **Agent prompt update (`self_prompt_update`)**: an always-on behavioral constraint specific to *this* agent. Use `self_prompt_update` only when that tool is available; otherwise suggest the wording for the user to add in the agent's Config tab.
3. **Workspace `Skill` (`ai__create_skill` / `ai__update_skill`)**: a reusable multi-step procedure, checklist, or runbook that any agent or user in the workspace can load on demand.
   - Always call `skills_search` first to see whether an existing `workspace:*` skill already covers the topic and should be updated instead of duplicated. (Platform `system:*` and add-on `addon:*` skills are read-only.)

## 3. Validate and propose before writing

- If proposing a workspace `Skill`, follow Railgrid `SKILL.md` standards:
  - Lowercase kebab-case `name` (no colons/slashes)
  - Single-line `description` explaining *what* it does and *when* to use it
  - Valid `tags` from the recommended vocabulary (`writing`, `design`, `ui`, `slides`, `documents`, `sheets`, `data`, `code`, `apps`, `addons`, `auth`, `planning`)
  - Never emit authority-bearing frontmatter (`context`, `agent`, `model`)
  - Keep `SKILL.md` concise and put bulky details or templates in `resources`
- Call `ai__validate_skill` on any drafted skill (including merged content if updating an existing workspace skill) and fix all errors before presenting the proposal.
- Present a concise markdown proposal in chat:
  - **Target tier** (`Memory`, `Agent prompt`, or `Workspace skill`) and target name/ID
  - **Rationale** (why this tier and what lesson from the session it captures)
  - **Draft content** (or concise diff summary for updates)
- Confirm before writing:
  - When `ask_user` is available, confirm with structured options—for example `(Recommended) Create workspace skill "<name>"`, `Save as memory note instead`, `Edit draft first`, and `Cancel`.
  - Otherwise (for example on harness runtimes without `ask_user`), ask directly in chat and wait for confirmation.
- Never call `memory_save`, `self_prompt_update`, `ai__create_skill`, or `ai__update_skill` before the user confirms.

## 4. Apply and report

- Execute the confirmed write tool (`ai__create_skill`, `ai__update_skill` using partial `upsertResources`/`removeResources` when updating, `memory_save`, or `self_prompt_update`).
- Summarize what was saved, its ID or location, and how to use or manage it going forward.
