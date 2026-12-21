# `allmyram setup-state`

`allmyram setup-state` prints, as one JSON object, whether this laptop is
set up and what it trusts. The Mac app Hoard runs its bundled `allmyram`
this way to decide between its setup screen and its runs, and to fill the
Owner Key section of its Settings.

```
allmyram setup-state [--config PATH]
```

| Flag | Meaning |
|---|---|
| `--config PATH` | the client config file; `~/.config/allmyram/client.json` by default |

| Exit | Meaning |
|---|---|
| 0 | the object is on stdout, for a laptop that is set up or is not |
| 1 | the laptop's files could not be read; `allmyram setup-state:` and the reason are on stderr |
| 2 | usage error |

The command reads the laptop's files and nothing else. It never contacts an
ssh-agent, never starts Hoard and never asks the owner key for anything, so
it is safe to run at any time. A laptop with no `client.json` is not set up,
which is not an error. A `client.json` whose owner public key, `owner.pub`
beside it by default, can't be read is, and exits 1.

## JSON

One object on one line. Fields may be added; none will be renamed or change
meaning.

```json
{"set_up":true,"owner_fingerprint":"SHA256:...",
 "owner_agent_socket":"/Users/someone/Library/Application Support/Hoard/agent.sock",
 "runners":["alpha","bravo"],"sinks":["collector"]}
```

| Field | Meaning |
|---|---|
| `set_up` | `true` when `client.json` exists |
| `owner_fingerprint` | the fingerprint of the owner public key, `owner.pub` by default, that this laptop trusts; empty when not set up |
| `owner_agent_socket` | `owner_agent_socket` in `client.json`, as written: the socket of the ssh-agent that holds the owner key. Empty when it is unset, in which case commands use `$SSH_AUTH_SOCK`, and when the laptop is not set up |
| `runners` | the names of the runners in `client.json`, sorted; `[]` when none |
| `sinks` | the names of the sinks in `client.json`, sorted; `[]` when none |

On a laptop that is not set up, `set_up` is `false`, both strings are empty
and both arrays are `[]`.

Hoard compares `owner_agent_socket` with its own agent's socket
(`~/Library/Application Support/Hoard/agent.sock`) to tell a key in Hoard
from a key in another ssh-agent, and `owner_fingerprint` with the keys it
holds to tell a key in Hoard from a lost one. The runners and sinks are what
a replacement of the owner key would drop, which Hoard names before it asks
you to confirm.
