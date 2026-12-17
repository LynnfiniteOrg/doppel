# doppel for Claude Code

`doppel-check` runs the behavior check, reads the ranked `summary` and `coverage` output, approves
intended differences with `--expect` and hands off a Markdown report. For repositories without
`doppel.json`, start with `doppel init --dry-run --json` and `doppel init --json`.
[Agent workflow](../../docs/agents.md)

```sh
mkdir -p .claude/skills
cp -r /path/to/doppel/integrations/claude-code/skills/doppel-check .claude/skills/
```

Add to `CLAUDE.md` or `AGENTS.md`:

```md
Doppel's base app checkout is /path/to/base/app (the directory with doppel.json).
Use the doppel-check skill before you finish a change.
```

Put `doppel` on `PATH` and install the app's requirements on the agent's machine.
