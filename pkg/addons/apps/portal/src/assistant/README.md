# The assistant workbench

App Studio's conversation pane (v1's thread rail, transcript and composer
dock), on the shared engine's session journal.

## Contract with the project shell

```vue
<AssistantWorkbench
  :project="projectName"
  :ctx="railgridContext"
  :initial-message="prompt"
  :readiness="projectReadiness(projectObject)"
  :project-model="projectObject.status.model"
  @initial-message="() => …"
  @not-ready="message => …"
  @open-settings="() => …"
  @file-changed="paths => …"
  @open-file="path => …"
  @open-preview="() => …"
/>
```

| Prop | |
|------|--|
| `project` | the Project's name |
| `ctx` | the add-on context the console hands the element (`AddonContext`); the workbench needs `cluster`, `fetch` and `user` |
| `initialMessage` | optional: held in the (disabled) composer and sent once, as the first turn of a new thread, when the threads and the model are known and the Project is Ready (v1 sent the request a project was created from so); a send refused as not ready puts it back on hold (at most three times); without a model it is left in the composer |
| `readiness` | optional: the Project's readiness (`../projectReadiness.ts`). While it is not ready the composer and the model picker are disabled, with its line (and a link to the ai add-on's models page or to Project Settings when a person must fix something); a draft is kept. Omitted, the project is taken as ready |
| `projectModel` | optional: the Model the controller assigned the project (`status.model`): what a thread with no model of its own runs on, marked as the default in the model picker; the Studio's default stands in without it |

The workbench fills its parent (`h-full`, flex column); give it a bounded
height.

| Event | When | What the shell does |
|-------|------|---------------------|
| `file-changed` (`paths: string[]`) | a settled file tool call in a live turn changed the working copy (its action-feed `mutation.changed`) | refresh the file tree / open editor tabs for those paths |
| `open-file` (`path: string`) | the person pressed **Open** on an edit row's diff | open the file in the code panel |
| `open-preview` | the person pressed **Open preview** on a preview-check row | show the development preview |
| `initial-message` | the workbench is done with `initialMessage` (sent it, or left it in the composer) | drop it, so it is not sent again |
| `not-ready` (`message: string`) | a turn was answered 409 "not ready": the message waits in the composer | show `message` as the readiness line and follow the Project again until it is Ready |
| `open-settings` | the person asked to change the project's model | open Project Settings |

All are optional: nothing in the workbench waits on them.

## Data flow

- `client.ts`: the calls. `sessions`, `create-session` and `edit-session`
  (model) on `projects/{name}`; everything else on the v1-named aliases on
  `sessions/{name}`. `items`/`events` are read there because only they carry
  the action feed's payloads (`action`, `toolCall.mutation`,
  `toolCall.previewInspection`, `capture`).
- `follow.ts`: follows `events?afterSequence=` through the host fetch and
  reconnects from the last applied sequence.
- `reducer.ts`: a pure fold of the journal (and `x.apps.plan`) into the view
  model; `reducer.test.ts` covers it.
- `actionFeed.ts`, `execDisclosure.ts`, `plan.ts`: v1's parsers for the
  server-owned payloads. An approval's row is the feed's too, as the request
  stands; the reducer draws none of its own.
- `attachments.ts`: the composer's files go up through App Studio's
  `attachments` verb as project drafts (AgentKit's composer does attach,
  paste, drop and removal); a message carries them by id, a sent one shows
  them from the receipts, and drafts no message took come back to an empty
  composer. `CaptureThumbnail.vue` shows a preview row's screenshot from the
  same verb, through the loader the workbench provides.
- The skill picker lists the project's catalog (the `skills` verb): a turn
  takes qualified ids.
