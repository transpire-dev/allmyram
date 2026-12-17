# `allmyram link-cli`

`allmyram link-cli` makes `~/.local/bin/allmyram` a link to the binary that
runs it, and reports what is there. The Mac app Hoard runs its bundled
`allmyram` this way to offer "install the command line tool", and reads the
JSON below to show the state.

```
allmyram link-cli [--dir DIR] [--check] [--replace] [--json]
```

| Flag | Meaning |
|---|---|
| `--dir DIR` | the directory for the link; `~/.local/bin` by default |
| `--check` | only report; change nothing, not even by making the directory |
| `--replace` | replace a regular file that is where the link goes. Without it a regular file is left alone and the command refuses; a link to anything else is replaced either way. A regular file that is the running binary itself is never replaced |
| `--json` | print one JSON object, below, instead of plain lines |

| Exit | Meaning |
|---|---|
| 0 | linked, already linked or installed here, or checked |
| 1 | refused or failed; with `--json` the object's `error` says why |
| 2 | usage error |

The link is written under a temporary name and renamed into place, so a
reader never finds it missing. The command refuses to link a binary inside
an app that macOS is running from a temporary copy (the path has
`/AppTranslocation/`, which happens when Hoard is opened from Downloads): the
link would break on the next launch. Move Hoard to Applications first.

When the binary that runs is the regular file at the link's path itself, the
command changes nothing, even with `--replace`, and reports it as installed
here. It never makes a link that points to itself.

Whether the directory is on the PATH comes from the owner's login shell,
run as `$SHELL -l -c env` (`/bin/zsh` when `SHELL` is unset) with a 5 second
limit, reading only the `PATH=` line of its output, so a greeting the shell
prints does not matter. When the shell fails or is too slow, `on_path` is
left out and `path_unknown_reason` says why; that is not an error. Each
`allmyram` asked for its `version`, the installed one and the shadowing
ones, also has 5 seconds, and one that does not answer has version
`unknown`.

When the command makes the directory, it asks the login shell for its PATH
again afterwards, since a shell's profile often adds `~/.local/bin` only
when it exists. Each shadowing `allmyram` is still asked its version only
once.

## JSON

One object on one line. Fields may be added; none will be renamed or change
meaning.

```json
{"path":"/Users/someone/.local/bin/allmyram","self":"/Applications/Hoard.app/Contents/Helpers/allmyram",
 "self_version":"v0.1.3",
 "installed":{"kind":"link","points_to":"/Applications/Hoard.app/Contents/Helpers/allmyram","version":"v0.1.3"},
 "links_here":true,"on_path":true,"path_unknown_reason":"",
 "shadowed_by":[{"path":"/usr/local/bin/allmyram","version":"v0.1.2"}],
 "changed":false,"error":""}
```

| Field | Meaning |
|---|---|
| `path` | where the link goes: `allmyram` in the directory |
| `self` | the running binary, symlinks resolved |
| `self_version` | its version |
| `installed.kind` | what is at `path`: `none`, `link`, `broken` (a link to something gone) or `file` (a regular file) |
| `installed.points_to` | where a `link` or `broken` link points; left out otherwise |
| `installed.version` | the version the command at `path` reports, or `unknown`; left out for `none` and `broken` |
| `links_here` | `true` when `path` is a link that reaches `self`, or is `self` itself |
| `on_path` | whether the login shell's PATH has the directory; left out when unknown |
| `path_unknown_reason` | why `on_path` is left out; empty otherwise |
| `shadowed_by` | other `allmyram` commands in PATH entries before the directory, each with `path` and `version`; `[]` when none, and always `[]` when the PATH is unknown or lacks the directory |
| `changed` | `true` when this run made or replaced the link |
| `error` | why the command refused or failed; empty otherwise. The other fields still describe the state |

Without `--json` the command prints one plain line for each fact above.
