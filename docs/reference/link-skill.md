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
| 1 | refused or failed at one target or more; with `--json` each target's `error` says why. Also when the command cannot start, as when it finds no home directory, or cannot write its JSON: then only stderr says why, and there may be no complete JSON |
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
| a copy `link-skill` wrote, holding exactly the files its `.allmyram-skill` lists, unchanged, which are this binary's skill | `installed` | nothing |
| a copy another `allmyram` wrote, unchanged since: exactly the files its `.allmyram-skill` lists, with those SHA-256s | `outdated` | replaces it whole; files the new skill lacks are gone |
| a symlink, such as a developer's link to a checkout | `link` | nothing, and it is not an error |
| anything else: a file, a directory without `.allmyram-skill` (even one holding the same files), or a copy with a file changed, added or removed, or a directory added, since it was written | `other` | nothing, and refuses with an `mv` command that moves it aside to `move_to` |

There is no flag to overwrite: move the target aside and run the command
again. `move_to` is the target's path with `.old` added, or `.old-2`,
`.old-3` and so on when that is taken, so the `mv` neither replaces nor
moves into an earlier one. It is free when the command looks; with none
free among the first thousand (`.old` to `.old-1000`), `move_to` is left out and the error
suggests no command. An outdated copy that changed while the command ran
is reported as it now is, usually `other`.

An outdated copy is moved aside before the new one goes in, checked again
there, and put back untouched if it changed since the command looked at it.
If the new copy is in place but the old one cannot be removed, the target
is `installed` and its `error` names the hidden directory left beside it.

When `~/.claude` or `~/.agents` exists but cannot be looked at, for
instance a link into a directory the owner cannot read or a link to
something gone, its target is reported with `kind` `other` and the error, and nothing is written there.
`~/.agents` is not used in its place.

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
| `targets[].move_to` | a free path to move an `other` target to before running the command again; left out otherwise |
| `targets[].changed` | `true` when this run wrote the skill there |
| `targets[].error` | why the command refused or failed there; empty otherwise |

Without `--json` the command prints one line for each target, and each
error on stderr.
