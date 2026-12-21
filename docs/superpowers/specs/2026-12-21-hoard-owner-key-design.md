# The owner key in Hoard

Status: design, 2026-12-21. Not built. Changes how the laptop is set up, as
[How to set up the laptop](../../how-to/set-up-the-laptop.md) describes it
today.

## Why

The owner key is the root of trust: it certifies a day key every 24 hours,
approves client keys and signs revocations. Today the setup guide has you
install Secretive, make a key in its "current biometry" mode, and pass its
fingerprint and socket to `allmyram init`. Two things about that are
annoying in daily use (Gavin, 2026-12-21):

- **It needs a finger on the laptop's own sensor.** Working at a desk with
  the laptop closed, there is no sensor to touch, so the daily renewal
  can't be answered.
- **It assumes a third-party tool.** A new user must find, install and
  configure Secretive before allmyram does anything.

The touch buys little. The day key is a plain file, good for 24 hours, so a
rogue process on the laptop can already act as the laptop while it is
there. What matters more is that the owner key can't be copied off the
machine, and the Secure Enclave gives that without a touch.

## Goals

- A new laptop is set up from Hoard alone: no other tool, no fingerprint to
  copy, no prompt.
- The daily renewal never asks for anything, lid open or closed, at a
  terminal or not.
- The owner key can't be copied off the Mac.
- Laptops set up with another ssh-agent (Secretive, a YubiKey) keep
  working, unchanged.

## Non-goals

- Making the key from the CLI. A laptop without Hoard keeps bringing its
  own ssh-agent. The release tarball and its Linux build don't change.
- A general ssh-agent. Hoard's agent holds one key, allmyram's owner key,
  and is never meant to be `SSH_AUTH_SOCK`.
- Moving an existing owner key into Hoard while keeping the runners. A
  Secure Enclave key is made in the enclave; changing owner keys means
  rejoining every runner and the sink, as `init --new-owner` does today.
- Proving the owner is present (Touch ID, a password, a watch).
- Linux or Intel laptops.

## Anti-goals

- Any prompt at the daily renewal.
- A default setup path that needs a tool allmyram doesn't ship.
- An owner key in a file that any process can copy.

## What the owner sees

**A new laptop.** They install Hoard and open it. With no `client.json`,
the Hoard window shows a setup screen in place of the runs:

```
        Set up this laptop

  Hoard makes an owner key in this Mac's Secure Enclave.
  The key never leaves this Mac, and nothing asks you to
  approve its use.

                 [ Set Up ]

  Already keep an owner key in an ssh-agent?
  Run `allmyram init --owner-key …` in a terminal instead.
```

Set Up makes the key, runs `allmyram init`, and shows the owner key's and
client key's fingerprints, then what to do next (add a runner). If `init`
fails, the screen shows its error text and a Try Again button; the key made
is kept and reused.

**The terminal, on a laptop with Hoard.** `allmyram init` with no
`--owner-key` uses Hoard's key when Hoard has one. When Hoard has none it
says to open Hoard and choose Set Up, or to pass `--owner-key` for a key in
another agent. `--owner-key` and `--agent-socket` work as they do today.

**A laptop already set up with another agent** (Gavin's). Hoard's Settings
gets an Owner Key section that says where the key is: in Hoard, or in
another ssh-agent at a named socket. For the second it offers Move to
Hoard…, which names the runners and sinks that will be dropped, asks for
confirmation, then makes a key and runs `allmyram init --new-owner`. The
owner rejoins each runner afterwards, as after any `--new-owner`.

**Every day after.** Nothing. Renewals happen silently whenever a command
needs one.

**Hoard not running.** A command that needs the owner key starts Hoard and
tries again. If Hoard can't be started (an ssh session with nobody logged
in at the screen), the command fails and says Hoard holds the owner key and
isn't running.

**The key is lost.** The key works only on the Mac that made it. A restore
onto another Mac, Migration Assistant, or deleting Hoard's key file loses
it. `allmyram info` says so, and so does Hoard: the Owner Key section in
Settings shows the key as lost and offers Make a New Owner Key…, which
names the runners and sinks that will be dropped, asks for confirmation,
makes a key, runs `allmyram init --new-owner`, and says how to rejoin each
runner and the sink.

A Hoard key that still works is never replaced from Hoard. Someone who
wants to retire one sets the laptop up with a key in another agent
(`init --new-owner --owner-key … --agent-socket …`).

## Approaches

1. **A Swift signing helper beside the CLI**, in Hoard.app and in the
   tarball. Works with or without the app, running or not. Costs a second
   way to sign in the Go code and moves the tarball's Mac half to the Mac
   build job.
2. **Hoard as the ssh-agent for its own key** (chosen). The Go code already
   signs through an ssh-agent, so its signing path doesn't change; `init`
   and the messages do. Renewals need Hoard running, which the CLI handles
   by starting it.
3. **A key file on disk.** Least code. Any process running as the owner can
   copy it, and recovering from that means a new owner key and rejoining
   every runner.

Calling Apple's C API from Go without cgo was dropped: it keeps one binary
but depends on an undocumented way to reload the key.

Gavin chose 2, with the key made only in the app and the agent serving only
this key.

## Design

Decided with Gavin: the key lives in the Secure Enclave and signs without a
prompt; Hoard makes it and is the ssh-agent for it; the CLI doesn't make
keys; the agent is for this key only. The rest below is Bot's call.

### The key

- A P-256 signing key made with CryptoKit's
  `SecureEnclave.P256.Signing.PrivateKey()`, with no access control, so it
  signs with no prompt. To allmyram it is an `ecdsa-sha2-nistp256` key,
  the type Secretive's keys already are.
- CryptoKit returns a handle (`dataRepresentation`, a few hundred bytes)
  that reloads the key on this Mac only. Hoard saves it as
  `~/Library/Application Support/Hoard/owner-key`, mode 0600. No keychain
  item, so no entitlement. Checked on 2026-12-21: an unsigned Swift script
  made a key, reloaded it from the handle and signed.
- One key. Hoard makes a key only when it has none that loads: Set Up and
  Move to Hoard… reuse a handle that still loads, and replace a file that
  no longer does. A working enclave key is never rotated, since it can't
  have been copied, so the agent never serves two keys.

### The agent

- Hoard listens on `~/Library/Application Support/Hoard/agent.sock`, in a
  directory of mode 0700, from launch to quit, with or without a key.
- It answers two ssh-agent requests: list identities (the one key, or none
  when Hoard has no key that loads) and sign with that key. Every other request gets the protocol's failure reply:
  no adding, removing or locking keys.
- It signs whatever data it is asked to, without checking what the data
  is. **Open, for Gavin:** see "What a rogue process can do" under Risks.
- The Hoard that listens holds a lock file beside the socket for as long
  as it listens, as the tunnel holder does. A second Hoard that can't take
  the lock leaves the socket alone; one that takes it removes a leftover
  socket and binds a new one.

### The CLI

- The socket's path is a constant the Go code knows (darwin only).
- `init` with neither `--owner-key` nor `--agent-socket`: ask Hoard's
  socket for its keys. Exactly one: use it, and save the socket as
  `owner_agent_socket`. None, or no Hoard: the message above. With
  `--agent-socket` alone, `init` asks for `--owner-key` as it does today.
- `init --new-owner` refuses, before changing any file, a key that is
  already this laptop's owner key: it would drop every runner and gain
  nothing.
- `init` without `--new-owner` goes ahead when `owner.pub` names the key it
  was given and there is no `client.json`: that is a first setup that
  stopped part-way, and Try Again has to be able to finish it.
- Requests to Hoard's agent carry a deadline of a few seconds, since it
  never waits for a person. Other agents keep waiting as long as they do
  today.
- Hoard's own reads renew the day key. `RefreshClientCert`, behind
  `serve`'s sink queries, event stream and cancel, never asks the owner
  key for anything today, so that a background request can't raise a
  prompt. When `owner_agent_socket` is Hoard's there is no prompt to
  raise, so it renews an expired day key within its caller's deadline.
  With any other agent it behaves as it does today.
- Hoard runs `init` itself with `--owner-key` and `--agent-socket` given,
  using the `allmyram` it already runs `serve` with.
- When a command needs the owner key, `owner_agent_socket` is Hoard's, and
  nobody answers: start Hoard, wait a few seconds for the socket, try once
  more, then fail with the "isn't running" message. The Hoard started is
  the one the running `allmyram` sits inside
  (`Hoard.app/Contents/Helpers/allmyram`), else the one with bundle ID
  `org.allmyram.hoard`. A `just app` build has no CLI inside it and a
  different bundle ID, so nothing starts it: a developer opens it by hand.
- `info`'s `agent:` line keeps its two states and words them for Hoard:
  the socket can't be reached (Hoard isn't running), or it doesn't offer
  the owner key (Hoard's key is lost).
- Hoard is not made a login item. After a reboot the first command that
  needs the owner key starts it, which works for anyone logged in at the
  screen, lid closed or not.
- Help and error text stop assuming Secretive and Touch ID: `init`,
  `info`'s `agent:` line, `renew-day-key`, `revoke`, the lost-key hint in
  `internal/owner/laptop.go`, and `ErrDayKeyBusy`.

### Docs

- `set-up-the-laptop.md` leads with Hoard; Secretive moves under "Using
  another ssh-agent".
- `look-after-keys-and-machines.md`: the lost-key section covers both
  kinds of key.
- README's requirement becomes an Apple-silicon Mac, without "with Touch
  ID".
- CHANGELOG, the CLI reference, and an acceptance page beside the others
  in `docs/acceptance/`.

### Testing

- The agent's protocol is tested with a software P-256 key behind the same
  signing interface, so most tests never touch the enclave.
- Real OpenSSH against the agent: `ssh-add -l` lists the key and
  `ssh-keygen -Y sign` produces a signature that `ssh-keygen -Y verify`
  accepts.
- The enclave itself (make, save, reload, sign) is tested where
  `SecureEnclave.isAvailable`, and reported as skipped where it isn't.
- Go: `init` with no `--owner-key` against a test agent on a stand-in
  socket path; the start-Hoard-and-retry path with the launcher injected.
- The setup screen and the Settings section, in the app's existing UI
  tests.

## Left to the builder

- How Hoard learns the laptop isn't set up (serve's answers today, or a
  new one), and how it runs `init` and reads its result.
- Where the agent's code sits among the Swift targets.
- The wording of the screens and messages, in the style of the existing
  ones.
- How long the CLI waits for Hoard to start.

## Risks

- The enclave check was run from an unsigned script. Hoard's release build
  is signed with the hardened runtime and is not sandboxed
  (`ENABLE_APP_SANDBOX: NO`); that the enclave key needs no entitlement
  there is expected but unchecked. Check it first, with a signed build.

- **What a rogue process can do.** Any process running as the owner can
  ask the agent for a signature while Hoard runs. It can't take the key
  with it. Day-key certificates it gets signed end within 24 hours
  (`maxDaySpan` in `internal/trust/verify.go`). Two things it can get
  signed don't end: a revocation of a client key, which runners keep for
  good, and an approval of a client key of its own. A revoked laptop key
  is replaced with `rotate-client-key`; an approved rogue key is useless
  without a fresh day-key certificate each day, and is ended by revoking
  it once found. Under Secretive each of these needed a touch.
  **Open, for Gavin:** accept this, or have the agent sign day-key
  certificates silently and ask for a click in Hoard before signing an
  approval or a revocation. The second costs the agent code that
  recognizes what it is asked to sign.
- A dev build and the installed Hoard share the key file and socket path.
  Whichever starts first serves the key, which is harmless.
