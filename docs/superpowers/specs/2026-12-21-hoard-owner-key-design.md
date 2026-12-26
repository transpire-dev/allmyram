---
search:
  exclude: true
---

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
  copy.
- The daily renewal can be answered with the lid closed, and never needs
  the laptop's own sensor.
- Find out how annoying a prompt is. A build-time option decides whether
  the key asks before each signature; it is on for now (Gavin,
  2026-12-21).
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
- A prompt on some signatures and not others. The enclave asks for every
  signature a key makes or for none, and a dialog Hoard draws itself can
  be skipped by any process that loads the key's handle. Two owner keys
  would do it and would change what every runner trusts.
- Linux or Intel laptops.

## Anti-goals

- A renewal that needs a finger on the laptop.
- A default setup path that needs a tool allmyram doesn't ship.
- An owner key in a file that any process can copy.

## What the owner sees

**A new laptop.** They install Hoard and open it. With no `client.json`,
the Hoard window shows a setup screen in place of the runs:

```
        Set up this laptop

  Hoard keeps allmyram's owner key in this Mac's Secure
  Enclave. The key never leaves this Mac. macOS asks for
  your password, Touch ID or Apple Watch each time it signs.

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

**Every day after.** With the prompt on, macOS's dialog about once a day,
saying what is being signed. A command at a terminal renews once the day
key has under 8 hours left, so the gap can be as short as 16 hours; a
command without a terminal renews only after expiry.

```
  Hoard is trying to renew allmyram's day key,
  good until 14:02 tomorrow.

  [ Use Password… ]            [ Cancel ]
```

Touch ID and Apple Watch answer it too. An approval and a revocation name
the client key; a sink record says whether it changes the sink or stops
the runners reporting to one. A certificate is a day key's renewal only
when a runner would take it for one (a user certificate whose only
principal is `allmyram-day-key`, whatever its key ID); any other is
described as a certificate that is not allmyram's day key, with its key
ID and principals (each quoted, the first three, then a count), tamed
and cut short. A request Hoard
doesn't recognize is described as one. With the prompt off, nothing:
renewals happen silently.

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

**Making the key again.** Make a New Owner Key… is in the Owner Key
section whatever state the key is in (Gavin, 2026-12-21), since a working
key has to be replaced to change whether it prompts. Next to it Settings
says whether a key in Hoard prompts and whether a new one would; for a key
in another agent it says only where the key is. The
steps are the same as for a lost key: the runners and sinks to be dropped,
a confirmation, the new key, `init --new-owner`, then how to rejoin each.
With the prompt on, the new key asks twice during this, as `init` does.
If `init` fails, the sheet offers Try Again and Cancel. Cancel is offered
only while `owner.pub` still names the old key; once `init` has written
the new one, the way out is Try Again.

Hoard has one owner key. A second client config (`--config`) set up from
the same Hoard key stops being able to renew when the key is replaced,
and needs `init --new-owner` too.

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

Decided with Gavin: the key lives in the Secure Enclave; Hoard makes it and
is the ssh-agent for it; the CLI doesn't make keys; the agent is for this
key only; whether the key prompts is a build-time option, on for now, and
the prompt must not need Touch ID. The rest below is Bot's call.

### The key

- A P-256 signing key made with CryptoKit's
  `SecureEnclave.P256.Signing.PrivateKey`. To allmyram it is an
  `ecdsa-sha2-nistp256` key, the type Secretive's keys already are.
- **The prompt option.** One build-time setting in the Swift build, on for
  now. On: the key is made with an access control that requires user
  presence, which macOS satisfies with Touch ID, an Apple Watch or the
  login password, so the enclave itself refuses to sign until the owner
  answers. Off: no user-presence requirement, and the key signs silently.
  Either way the key is usable only while the Mac is unlocked
  (`kSecAttrAccessibleWhenUnlockedThisDeviceOnly`); the option decides only
  whether the owner must answer. See "If the prompt goes" for what that
  means for a locked Mac.
- The option is read when a key is made, and a key keeps its policy for
  life. Turning the option off or on later changes nothing for a laptop
  already set up: its owner must make a new owner key and rejoin every
  runner and the sink. Settings shows which kind the key is.
- The dialog's message is Hoard's, set on the authentication context
  (`LAContext.localizedReason`) for each signature. Hoard words it from
  what it is asked to sign: a day-key certificate with its validity
  dates, an approval or a revocation with the client key's fingerprint, a
  sink record with the sink, told apart by the domain tags in
  `internal/trust/signed.go` and the certificate's own fields. Anything
  else is described as a request Hoard doesn't recognize. The header
  documents the property; how macOS words the dialog around it hasn't
  been seen yet.
- CryptoKit returns a handle (`dataRepresentation`, a few hundred bytes)
  that reloads the key on this Mac only. Hoard saves it as
  `~/Library/Application Support/Hoard/owner-key`, mode 0600. No keychain
  item, so no entitlement. Checked on 2026-12-21: an unsigned Swift script
  made a key, reloaded it from the handle and signed.
- One owner key, and for the length of a replacement a second, the
  candidate. Set Up reuses a handle that still loads. Move to Hoard… and
  Make a New Owner Key… make a candidate, saved beside the owner key as
  `owner-key.new`; the agent offers both keys while Hoard runs
  `init --new-owner` with the candidate's fingerprint. When `init`
  succeeds the candidate's file replaces `owner-key`. On Cancel it is
  deleted. At launch, the Hoard that takes the agent's lock, and only
  that one, settles a leftover candidate: one that `owner.pub` names is
  promoted, and any other is deleted. A replacement that a crash cut short
  can leave the laptop half set up; Make a New Owner Key… is the way back.
- Set Up reuses any key that loads, whatever its policy: another client
  config may already trust it. The build's policy applies only to keys
  Hoard makes, and the setup screen describes the key it will use. A
  matching leftover candidate whose promotion fails is kept, so the key
  the laptop trusts is never deleted.

### The agent

- Hoard listens on `~/Library/Application Support/Hoard/agent.sock`, in a
  directory of mode 0700, from launch to quit, with or without a key.
- It answers two ssh-agent requests: list identities (the owner key, a
  candidate during a replacement, or none when Hoard has no key that
  loads) and sign with one of them. Every other request gets the protocol's failure reply:
  no adding, removing or locking keys.
- It signs whatever data it is asked to. It reads the data only to word
  the prompt.
- The Hoard that listens holds a lock file beside the socket for as long
  as it listens, as the tunnel holder does. A second Hoard that can't take
  the lock leaves the socket alone; one that takes it removes a leftover
  socket and binds a new one.

### The CLI

- The socket's path is a constant the Go code knows (darwin only).
- `init` with neither `--owner-key` nor `--agent-socket`: ask Hoard's
  socket for its keys. Exactly one: use it, and save the socket as
  `owner_agent_socket`. None or two, or no Hoard: the message above. With
  `--agent-socket` alone, `init` asks for `--owner-key` as it does today.
- `init --new-owner` with no `--owner-key` refuses, before changing any
  file, when the key Hoard offers is already this laptop's owner key: it
  would drop every runner and gain nothing. With `--owner-key` given it
  goes ahead as it does today, so a replacement that stopped part-way can
  be finished by running it again; Hoard always names the key.
- `init` without `--new-owner` goes ahead when `owner.pub` names the key it
  was given and there is no `client.json`: that is a first setup that
  stopped part-way, and Try Again has to be able to finish it.
- A request to list Hoard's keys carries a deadline of a few seconds. A
  request to sign waits as it does for any agent, since the owner may be
  answering a prompt.
- Renewal keeps today's rules, which were written for an agent that
  prompts: a command at a terminal renews early (`EarlyRenewal`), and
  `RefreshClientCert`, behind `serve`'s reads, never asks the owner key
  for anything. See "If the prompt goes" for what changes otherwise.
- Hoard runs `init` itself with `--owner-key` and `--agent-socket` given,
  using the `allmyram` it already runs `serve` with.
- When a command needs the owner key, `owner_agent_socket` is Hoard's, and
  nobody answers: start Hoard, wait a few seconds for the socket, try once
  more, then fail with the "isn't running" message, or, when the launch
  worked and the agent never answered, with one that says Hoard was opened
  and its agent did not answer. The Hoard started is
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
- A replacement end to end with software keys: the agent offers both, the
  candidate is promoted on success, the old key survives a failed `init`
  and a Cancel, and a leftover candidate is settled at launch.
- The wording of each kind of prompt, from the data to be signed, without
  the enclave. The dialog itself is checked by hand on the acceptance
  page, with the lid closed and an external keyboard.

### If the prompt goes

Not built now. If the trial ends with the option off, two things follow,
because a silent key never waits for a person: requests to sign get the
short deadline too, and `RefreshClientCert` renews an expired day key when
`owner_agent_socket` is Hoard's, so Hoard's own reads stop failing at
expiry. The Go code would need to know the key is silent; how is for then.

A third thing came out of the build. The key is made usable only while the
Mac is unlocked (`kSecAttrAccessibleWhenUnlockedThisDeviceOnly`). A test
that makes an enclave key failed with `errSecInteractionNotAllowed` while
the screen was locked and passed a minute after it was unlocked. Using an
existing key while locked has not been tried; expect the same refusal. With
the prompt on this changes nothing, since a renewal needs the owner there.
A silent key meant to renew overnight on a locked Mac would have to be made
with a looser rule (after first unlock), which means a new key and
rejoining every runner and sink.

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

- **What a rogue process can do with the prompt off.** Any process
  running as the owner can load the key's handle, or ask the agent, and
  get signatures while it runs on this Mac. It can't take the key with
  it. What it can get signed:
    - day-key certificates. Each spans at most 24 hours and 10 minutes
      (`maxDaySpan` in `internal/trust/verify.go`), but nothing stops it
      asking for many, dated into the future, so they can outlast its
      access until the client key is revoked;
    - a revocation of a client key, which runners keep for good and which
      deletes that key's retained run artifacts on them;
      `rotate-client-key` restores access and can't bring those back;
    - an approval of a client key of its own, ended by revoking it once
      found;
    - a sink record, which runners keep. One that clears the sink
      deletes buffered telemetry; one that names a node of its own sends
      that node the runners' telemetry, job output included.

  With the prompt on, the enclave refuses each of these until the owner
  answers. The dialog's words are trustworthy only for requests that come
  through Hoard's agent: a process that loads the handle itself still has
  to get the owner's answer, but it writes its own message, and macOS
  shows the dialog as that process's. An unexpected prompt, or one that
  doesn't name Hoard, is one to cancel. This list is what turning the
  option off gives up.
- With the prompt on, a signature requested while nobody is at the Mac
  waits, and other allmyram commands wait behind the day key lock or fail
  with `ErrDayKeyBusy`, as they do behind Touch ID today.
- A dev build and the installed Hoard share the key file and socket path.
  Whichever starts first serves the key, which is harmless.
