# `allmyram link-skill`

`allmyram link-skill` installs the `using-allmyram` skill for coding agents,
which the binary carries, into the owner's agent skill directories, and
reports what is there. The Mac app Hoard runs its bundled `allmyram` this
way for its "Install Agent Skill" button, and reads the JSON below to show
the state.

```
allmyram link-skill [--check] [--json]
```

| Flag | Meaning |
|---|---|
| `--check` | only report; change nothing, not even by making a directory |
| `--json` | print one JSON object, below, instead of plain lines |

| Exit | Meaning |
|---|---|
| 0 | installed, already installed, left a link alone, or checked |
| 1 | refused or failed at one target or more; with `--json` each target's `error` says why |
| 2 | usage error |

## Where it goes

| Target | When |
|---|---|
| `~/.claude/skills/using-allmyram` | `~/.claude` is a directory (Claude Code is set up) |
| `~/.agents/skills/using-allmyram` | `~/.agents` is a directory, or neither `~/.claude` nor `~/.agents` is |

The `skills` directory is made when missing. `~/.claude` is never made.

## What it writes

The files are written out, not linked: a release has no checkout for a link
to point to. They are built in a hidden directory beside the target and
renamed into place, so an agent never reads half a skill. Directories are
mode 0755 and files 0644.

Beside the skill's own files, the target gets `.allmyram-skill`, which
records what was written: a first line `allmyram link-skill VERSION`, then
one line for each file, its SHA-256 in hex, two spaces and its path, as
`sha256sum` prints.

## What it replaces

| What is at the target | `kind` | What `link-skill` does |
|---|---|---|
| nothing | `none` | writes the skill |
| a copy whose files match this binary's skill | `installed` | nothing |
| a copy another `allmyram` wrote, unchanged since: exactly the files its `.allmyram-skill` lists, with those SHA-256s | `outdated` | replaces it whole; files the new skill lacks are gone |
| a symlink, such as a developer's link to a checkout | `link` | nothing, and it is not an error |
| anything else: a file, a directory without `.allmyram-skill`, or a copy with a file changed, added or removed since it was written | `other` | nothing, and refuses with an `mv` command that moves it aside |

There is no flag to overwrite: move the target aside and run the command
again.

## JSON

One object on one line. Fields may be added; none will be renamed or change
meaning.

```json
{"skill":"using-allmyram","version":"v0.1.3",
 "targets":[{"path":"/Users/someone/.claude/skills/using-allmyram","kind":"installed","changed":true,"error":""},
            {"path":"/Users/someone/.agents/skills/using-allmyram","kind":"link","points_to":"/Users/someone/src/allmyram/skills/using-allmyram","changed":false,"error":""}]}
```

| Field | Meaning |
|---|---|
| `skill` | the skill's name, which is also its directory's |
| `version` | the version of the `allmyram` that carries it |
| `targets[].path` | where the skill goes |
| `targets[].kind` | what is there, after this run: `none`, `installed`, `outdated`, `link` or `other`, as in the table above |
| `targets[].points_to` | where a `link` points; left out otherwise |
| `targets[].changed` | `true` when this run wrote the skill there |
| `targets[].error` | why the command refused or failed there; empty otherwise |

Without `--json` the command prints one line for each target, and each
error on stderr.
