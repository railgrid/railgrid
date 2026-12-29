# railgrid skill

Teaches Claude Code, Codex and other assistants that read `SKILL.md` files how
to **use** a railgrid platform from a laptop or CI. To work on railgrid itself,
start from the [repository README](../../README.md).

```bash
railgrid skills install                     # Claude Code and Codex, for this user
railgrid skills install --scope project     # into this directory only
```

A CLI released before the command existed answers `unknown command "skills"`:
update it, or use the plugin below. Run it again to update. From a checkout, before a change is merged:
`railgrid skills install --from ./skills`. As a Claude Code plugin instead:

```
/plugin marketplace add railgrid/railgrid
/plugin install railgrid@railgrid
```

| File | What |
|---|---|
| `SKILL.md` | orientation, rules and playbooks |
| `references/access.md` | addresses, tokens, organizations, add-ons, MCP |
| `references/addons.md` | each core add-on's kinds and tools |

`railgrid skills install` reads `main` by default, so a change here reaches
users once it is merged. Change the skill together with the CLI commands, tool
names or kinds it describes.
