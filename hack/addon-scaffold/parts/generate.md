## Generate

- **On a workstation or in CI** (the files may be written): `make generate`.
- **In a project sandbox** (`apps__exec_development`): commands there must never
  write project files. The sandbox's files are the project's working copy;
  a command that writes or deletes one makes the sandbox refuse every further
  command. So never run `make generate`, `go mod tidy`, `gofmt -w` or any
  other writing command there. Instead:
  1. `apps__exec_development` with `argv: ["make", "generated"]`. It writes nothing and prints each
     generated file that must change as `=== FILE <path>` followed by its
     whole content, `=== DELETE <path>` for one that must go, and `=== END`.
  2. Write each `=== FILE` with the file tools, content exactly as printed,
     byte for byte (create the file, or replace it whole); delete each
     `=== DELETE`. Do not rewrap, reformat or shorten anything.
  3. Run `make generated` again: it must print only `=== END`. If it prints
     a file again, your copy differs: write it again.
  The first run installs `controller-gen` into `bin/` (not source) and can
  take a few minutes; pass `timeoutSeconds` up to 600.
- Dependencies: never `go mod tidy` in the sandbox. `go mod tidy -diff`
  prints the change to `go.mod`/`go.sum` without writing it; apply it with
  the file tools.
- Formatting: `gofmt -l .` lists badly formatted files; fix them by hand.
- The pages: `make portal` and `make portal-test` may run in the sandbox.
  They write only `portal/node_modules` and `portal/dist/main.js`, which are
  build output, never synced: never create, write or delete anything under
  `portal/dist` or `portal/node_modules` with the file tools.
