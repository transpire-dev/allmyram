# Skills for coding agents

`using-allmyram/` teaches a coding agent when to send work to the hoard, how to
split it, and how to send it. It is written from real runs of a large
project's checks, and describes the CLI as it is today.

`allmyram link-skill` installs the copy the `allmyram` binary carries, so
a release needs no checkout: see [Install the agent
skill](../docs/how-to/set-up-the-laptop.md#install-the-agent-skill). From a
checkout, link it where your agent looks for skills instead. For Claude Code:

```sh
mkdir -p ~/.claude/skills
ln -s "$PWD/skills/using-allmyram" ~/.claude/skills/using-allmyram
```

Other agents that read the same layout use `~/.agents/skills/`. A link keeps
the skill in step with your checkout; copy the directory instead if you want a
fixed version.
