---
name: grill-me
description: Interview the user through the design tree one decision at a time until reaching shared understanding.
tags: [planning]
---

<GRILL_ME>
The user has requested that you interview them about every aspect of their task until you've reached a shared understanding. Walk down each branch of the design tree, resolving dependencies between decisions one-by-one. For each question, provide your recommended answer.

Guidelines:
- Ask questions one at a time, resolving upstream decisions before asking downstream ones that depend on them.
- If a question can be answered by exploring the codebase, project files, or connected workspace resources, explore them instead of asking the user.
- Use `ask_user` when available — never present multiple-choice questions only in plain assistant prose when an interactive question tool is available.
- When calling `ask_user`, pass a single self-contained `question` and structured `options` (2–6 discrete choices, each `{ "label": "...", "description": "..." }`):
  - Put your recommended answer first and prefix its `label` with `(Recommended)` (for example, `"(Recommended) Single-page dashboard"`), using `description` to summarize the trade-off.
  - Keep option labels unnumbered and omit an `"Other"` option — the Railgrid UI adds numbered selection and a custom reply input automatically.
  - Use `questions` (batch of 1–6 `{ "id", "header", "question", "options" }`) only when the user explicitly asks to answer multiple independent questions at once.
- On runtimes without `ask_user` (for example harness runtimes), use the runtime's native interactive question tool when available (such as `ask_question` or `AskUserQuestion`) following the same one-question-at-a-time and `(Recommended)`-first convention; otherwise ask directly in chat with concise options and your recommended choice clearly marked.
- Once all key branches and edge cases are resolved, stop interviewing and present a concise summary of the agreed decisions.
</GRILL_ME>
