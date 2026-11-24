# Joining the hoard by invite

Kata issue 86ta. Brainstormed with Gavin on 2026-11-23.

## Why

Installing smaug by hand took about eight steps across two machines: CA init
and client keygen and signing on the laptop; a first `install.sh` run that
prints the host key; copying the host key to the laptop, signing it, and
copying the certificate and `ca.pub` back; getting the client's node key
(`allmyram client-key`) onto the runner's `--allowed`; a second
`install.sh` run; and reading the runner's tailcat address out of a
root-only file into `client.json`. On top of that, host certificates expire
after 30 days and client certificates after 24 hours, and both are renewed
by hand. Gavin: "we're going to need a better bootstrapping process", and
"the current key exchange is not much fun".

The goal is one command on each side, a fingerprint compared on both
screens, and an approval, with security kept as it is today or better.

## Goals

- A new runner joins with `allmyram invite` on the laptop, one install
  command with `--join <invite>` on the runner, and the owner's approval
  after comparing a short fingerprint on both screens (Gavin: "have me
  manually allow it after presenting it and doing fingerprinting live").
- Nothing is copied by hand except the invite. No host keys, certificates,
  CA keys or node keys cross between machines through a person, and no one
  reads a secret file: the runner's address reaches `client.json` inside the
  join session, and the laptop's tailnet IP (today's `--tailnet-peer`)
  reaches the runner the same way.
- The CA key can live in the Secure Enclave behind Touch ID.
- **At most one Touch ID prompt a day in the background**, however many
  runners there are (Gavin: "ONCE a day", "not once a day per computer").
  A join uses the day key, so it prompts only if the day's prompt has not
  been given yet. Pin and revoke are signed by the owner key itself and
  always prompt, as actions the owner starts. Early day-key renewals happen
  only at a terminal, while the owner is there.
- **A stolen laptop loses access on its own within a day**, without the
  owner noticing or doing anything, because renewing its access needs
  Touch ID (Gavin: "having to do touch ID at least once a day on the laptop
  is 100% fine").
- **Host certificates expire** ("on principle", Gavin) and renew themselves
  without adding prompts. A runner left unused until its certificate
  expires is recovered with one command, `allmyram renew <runner>`.
- The owner can remove a runner and revoke a client key. A revocation takes
  effect on each runner as soon as that runner has it; the laptop keeps
  delivering it until every runner does.
- The join protocol is independent of the CLI, so a UI (the tracker UI, a
  native app) can drive the same steps later (Gavin).
- Every member joins the same way. The spec says of the hoard "none is
  special", and Gavin noted the single client "shouldn't be quite as special
  as it is". The CA is the one special thing: it is the owner's root key.
  The machine it happens to live on is not special.

## Non-goals

- A second client machine. The only client is the laptop that holds the CA;
  the tracker UI is assumed to run on that same laptop. An iOS app is a
  possibility "a ways off". Renewal for a client away from the CA is out of
  scope; nothing here may make it harder (see "Left open").
- Moving the CA off the laptop.
- Changing the transport, the job protocol, or the egress self-check.
  `--registries` stays an install flag; `--tailnet-peer` stays as an
  override.
- Making certificate lifetimes configurable. They are constants for now.

## Anti-goals

- **Weakening security.** In particular, no join that rests only on the
  owner comparing a fingerprint. LAN discovery with fingerprint-only
  approval (Bluetooth style) was rejected: "C is a hard no".
- A runner's long-lived tailcat address appearing on any screen or in any
  file a person has to read.
- Dropping SSH certificates in favour of tailcat keys alone (see
  Approaches).
- Touch ID prompts that scale with the number of runners.
- Depending on an agent feature nobody has verified (such as one Touch ID
  covering several signatures).

## Constraints

- Transport is tailcat v0.7.0. `Server.AllowedClients` empty means "everyone"
  (`transport.Listen` refuses an empty list for that reason).
  `Server.AddAllowedClient` adds a key at runtime; there is no way to remove
  one without restarting the server.
- A tailcat address is a bearer secret shared by every client of a runner.
  It can be revoked only by giving the runner a new key, which changes the
  address for everyone.
- The runner's SSH server (`internal/sshsrv`) and the client
  (`internal/client`) both check certificates with `ssh.CertChecker`.
- On Linux, `/etc/allmyram` is root-owned and not writable by
  `allmyram-runner`; the runner's writable state is under
  `/var/lib/allmyram/runner/state`. `install.sh` is the only step that runs as
  root. The macOS runner's `allmyram install` (on the plan-2 branch, not yet
  on main) has the same flags. *My call:* this work builds `allmyram join`
  as a command any installer can call, and wires it into `install.sh`. The
  macOS installer gains `--join` in whichever branch merges second.
- The day key's private half is a file on the laptop, kept 0600 in a 0700
  directory. Today `prepareCADir` checks the directory only when the CA is
  created, and `loadCA` checks only the key file; the day key's loader
  checks both.
- OpenSSH certificates cannot chain: there is no intermediate CA. Any
  chaining is allmyram's own check, done in allmyram's client and runner.
- The Secure Enclave holds only P-256 keys, so a CA key kept there is
  `ecdsa-sha2-nistp256`, which `x/crypto/ssh` and OpenSSH both support.
  Signing through an ssh-agent (`x/crypto/ssh/agent`) works for any key type
  the agent holds.
- Secretive appears to ask for Touch ID on every use of a key; no setting
  that keeps a key unlocked for a while could be found.

## Approaches

Four decisions shaped the design.

**Whether SSH certificates stay.**

1. *Keep them; fold the node key into joining (chosen).* Approval signs the
   machine's certificate and puts its node key on the runner's allowed list.
2. *Drop them.* Tailcat keys become the identity and runners sync an
   approved-members list. Less machinery, no expiry, and revoking means
   removing a key everywhere.

Gavin picked 1: it gives authentication at the SSH layer as well as the
network layer, and certificates can be revoked one by one, while "it's
unclear how we'd revoke addresses easily".

**How the two machines find each other.**

- *A. The laptop listens, the runner dials (chosen).* `allmyram invite` opens
  a temporary tailcat listener and prints its address as the invite. The
  runner dials it. The runner's real address never reaches a screen. A
  future UI can keep a listener open and show joins as pending.
- *B. The runner listens, the laptop dials.* The same protocol reversed; just
  as secure, and nicer when sitting at the new machine, but the approving
  side has to initiate, which suits a UI that waits for pending joins less
  well.
- *C. LAN discovery (mDNS) and fingerprint only.* No paste at all, but LAN
  only, and the fingerprint becomes the only authentication. Rejected.

**Where the CA key lives.** Gavin asked to keep it in the macOS keychain.

- *A generic-password keychain item holding the key file.* Encrypted at
  rest, but allmyram still loads the whole private key to sign. Small gain.
- *A Secure Enclave key, used directly.* Never leaves the hardware, Touch ID
  per signature, but needs cgo and (probably) a signed binary with keychain
  entitlements.
- *Sign through an ssh-agent (chosen).* The agent decides where the key
  lives: Secretive (Secure Enclave, Touch ID), 1Password, a YubiKey. No cgo
  or entitlements in allmyram.

**How a stolen laptop is cut off, and how Touch ID prompts stay at one a
day.** Gavin asked how to stop a stolen laptop's access easily. The options
were a lockdown command run as root on each runner, a signed stop notice
that runners poll for, Touch ID on every connection, and access that lapses
on its own unless Touch ID renews it. Gavin chose the last, with one prompt
a day in total and host certificates that still expire. Ways considered to
fit host renewals into one prompt:

- *A day key (chosen).* The daily Touch ID certifies a fresh key for 24
  hours; that key signs everything else that day. One prompt whatever the
  agent does. Costs a small chaining check of allmyram's own.
- *One Touch ID covering several signatures.* No custom chaining, but no
  agent was found that does it.
- *Rejected along the way:* a permanent quiet "renewal key" for client
  certificates (a stolen laptop could then renew itself forever); host
  certificates that never expire (Gavin: they "should still expire, on
  principle").

## Design

### Operations are a library; the CLI is one front end

Every operation this design names as a command (`init`, `invite` and
approving a join, `join`, making and renewing a day key, `pin`, `revoke`,
`remove`, `renew`) is a function in a Go package, with the CLI as a thin
layer that parses flags, prints, and asks for confirmation (Gavin: "most
of the things we're saying are cli commands should really be library
commands that happen to have cli interfaces"). The library takes its
interactions as parameters rather than reading a terminal: approving a
join is a callback that receives the pending join (name, fingerprint) and
returns approve or refuse; progress and "these runners were not reached"
come back as values, not printed text. The tracker UI or a native app then
calls the same functions. Whether the caller is at a terminal (for early
day-key renewal) is an input to the library, decided by the front end.

*My call, left to the builder to refine:* one package for the owner's side
(laptop: day key, invite, pin, revoke, renew) and one for the runner's side
of the join, beside the existing `internal/client` and `internal/runner`.

### Members, roles and the owner key

Every machine in the hoard is a member with a key pair and a certificate.
A runner's certificate is a host certificate whose principal is its name; a
client's is a user certificate with principal `client`, as today.

There is one CA key, **the owner key**. It is reached through an ssh-agent
(`SSH_AUTH_SOCK`, or a socket named in the config), so it can live in the
Secure Enclave behind Touch ID. There is no key-file fallback (see below).
The owner key signs only two things: **day-key certificates** (below) and
**pin changes**.

### The day key

Once a day, the laptop makes a fresh key pair, the **day key**, and asks the
owner key to certify it for 24 hours. That is the day's one Touch ID
prompt. The day key's private half stays on the laptop (0600, beside the
client key) and is discarded when it expires.

The day key signs:

- the laptop's client certificate (valid until the day key expires);
- host certificates (30 days), at join and at renewal.

Every certificate the day key signs carries the day key's own certificate
in an extension, so it can be checked on its own. The checks, done in
allmyram's client and runner around `CertChecker`:

- **A day-key certificate** is valid if the owner key signed it, it carries
  the day-key principal and nothing else, and it is a user certificate.
  Neither a client certificate nor a host certificate can pass as one.
- **A client certificate** (checked by runners) is valid if it is valid
  now, its day key's certificate is valid **now**, and the key it certifies
  is pinned on that runner. So a client certificate dies with its day key:
  at most 24 hours. **The limit also holds for connections already open.**
  An SSH connection authenticates once and can then open new sessions, so
  the runner closes each authenticated connection when the earlier of the
  client certificate's and its day key's expiry arrives, and when the
  certified key is unpinned. A legitimate client renews and reconnects.
  Running jobs are not affected (they belong to the runner, not the
  connection); an attach or a service lease held on that connection drops
  and must be re-established, which the client does after renewing.
- **A host certificate** (checked by the client) is valid if it is valid
  now, names the runner, certifies the host key pinned in `client.json`,
  and it ends no later than 30 days after its day key does
  (`ValidBefore` of the host certificate ≤ the day key's `ValidBefore` + 30
  days). So a host certificate keeps up to 30 days after the day key that
  signed it has expired. A certificate's `ValidAfter` is chosen by the
  signer and proves nothing about when it was signed, so the bound is on
  the end date, which an expired day key cannot push forward: anyone holding
  an old day key can mint host certificates only until 30 days after it
  expired, and they must also hold that runner's host private key, since the
  pinned host key still has to match.

What a stolen laptop yields:

| State when stolen | Today (CA file on the laptop) | This design |
|---|---|---|
| Off or locked, FileVault on | Nothing | Nothing |
| Unlocked, or password known | Every runner, for good: the thief can sign anything | Every runner until the current day key expires, at most 24 hours, unless the owner revokes first. A new day key needs the owner key, which cannot leave the Secure Enclave and needs Touch ID |

**The owner key's unlock mode sets the guarantee.** Secretive's
`SecureEnclaveStore.swift` creates an authenticated key with one of two
flag sets: "presence required" is `[.userPresence, .privateKeyUsage]` and
"current biometry" is `[.biometryCurrentSet, .privateKeyUsage]`. Per Apple's
documentation as remembered (not yet re-read; check before building),
`.userPresence` accepts the login password when Touch ID is unavailable and
`.biometryCurrentSet` does not.

- *Presence required:* a thief who knows the password can make new day
  keys, so the guarantee weakens to "until revoked".
- *Current biometry:* the table above holds. But changing the enrolled
  fingerprints invalidates the key, which means a new CA and rejoining
  every runner, and with no Touch ID sensor at hand (a closed laptop on an
  external keyboard without one) no day key can be made.

**Current biometry is the recommended mode** (Gavin chose it). Losing the
key costs only a fresh `allmyram init` and a rejoin of each runner
(`invite` on the laptop, `install.sh --join` as root on the runner), which
this design makes a few minutes' work: "Oh no, I have to spend a few minutes
reconnecting the computers". allmyram still works with a presence-required
key, and the docs say plainly what it gives.

*My call:* **no key-file fallback for the owner key.** A key file is
readable by anyone using the laptop, so it would make day keys forever and
void the 24-hour cutoff; offering it is a guardrail to get wrong. The owner
key is always reached through an agent. Tests use an in-process agent
(`x/crypto/ssh/agent`'s keyring).

Recovering from a lost owner key, in order: create a new current-biometry
key in Secretive, run `allmyram init` naming it, then rejoin each runner.
`init` and every command that needs the owner key report clearly when the
configured agent key is missing or no longer usable, and say these steps.

When the client needs a signature and the day key has expired, it makes a
new one, prompting for Touch ID. New day keys may also be issued early
(Gavin), so unattended work does not stall at an awkward hour:

- A command run from a terminal (stdin is a TTY), meaning the owner is
  there to touch the sensor, renews the day key when it has fewer than 8
  hours left.
- `allmyram renew-day-key` renews it on demand, for instance before leaving
  agents running overnight.
- Commands without a terminal (agents, scripts) never renew early; they
  prompt only once the day key has expired.

So a prompt the owner did not expect comes at most once a day; an early
renewal is one they were present for. *My call:* 8 hours, a constant like
the other lifetimes. A renewed client certificate is used for new
connections; open ones keep running until the old certificate's expiry
closes them. If the prompt
is refused or the agent is unreachable, the command fails with a message
saying so rather than waiting. Making a day key holds a lock file beside it;
a process that waited on the lock rereads the day key and uses it if
another process just made one, so concurrent commands never prompt twice.

Consequence, accepted: a long stretch of unattended agent work that crosses
the day key's expiry stops at the first command after it, until the owner
is back to touch the sensor.

### Setting up the laptop: `allmyram init`

One command that does what `ca init`, `keygen` and `ca sign-client` do today:
uses the owner key from the agent (named by its fingerprint),
creates the laptop's client key and tailcat key, makes the first day key,
and signs the first client certificate. *My call:* `ca init`, `keygen`,
`ca sign-client` and `ca sign-host` are removed: their certificates carry no
day key, so runners on the new scheme would reject them, and keeping a
second way to mint certificates is a guardrail to get wrong.

### Joining a runner

1. On the laptop, `allmyram invite` starts a tailcat server on a fresh,
   throwaway key with no allowed-client list (the invite's pre-shared key is
   what gates it) and prints its address: that is the invite. It waits for
   one connection, for at most 15 minutes, then closes the listener whether
   or not anyone joined. It never accepts a second connection.
2. On the runner, `install.sh --name smaug --join <invite> …` installs as
   today and then runs `allmyram join` as root. `join` makes the runner's
   host key and its tailcat key (choosing the DERP region now rather than at
   first start, so it knows its address) if they do not exist, and dials the
   invite.
3. Inside the session, the runner sends its name, its SSH host public key,
   and its tailcat address. The laptop sends the owner public key, its own
   SSH client public key (to pin) and tailcat node key, and its tailnet IP
   for the egress self-check (what `--tailnet-peer` gives today). *My
   call:* `invite` finds that IP on its own (the laptop's address in
   Tailscale's 100.64.0.0/10 range) and takes `--tailnet-peer` to override
   it; a `--tailnet-peer` given to the installer still wins on the runner.
4. Both sides print the same fingerprint: a hash of the invite's server key,
   the node key the runner dialed with, and every message exchanged in
   step 3 (so it covers the runner's name, host key and address, the owner
   public key and the laptop's client keys: everything either side will
   trust afterwards). Any difference changes it. The laptop shows the
   runner's name and asks the owner to approve. *My call:* hash the whole
   transcript rather than a fixed list of keys, so a later message added to
   the protocol is covered without anyone remembering to add it.
5. On approval, the laptop signs the host certificate with the day key
   (making one first, with Touch ID, if none is valid) and sends it. The
   runner's side writes `owner.pub`, the pinned client key, the host
   certificate, the allowed list and the tailnet peer, then tells the
   laptop it is done. Only then does the laptop write the runner's name,
   address and SSH host public key into `client.json`. `install.sh` carries
   on to start the runner.
6. Before approval, the only things written are the runner's own host and
   tailcat keys from step 2, which a retry reuses. On refusal or timeout,
   nothing else is written on either side, and both say so. If the session
   drops after approval, the runner may be configured while the laptop has
   no entry for it. The laptop then says the join did not finish, and the fix
   is to run `invite` and `--join` again: a join replaces whatever an
   earlier join wrote, so repeating one is always safe.

The invite pins the laptop's key, so the runner can only be talking to the
laptop that printed it. The fingerprint protects against an invite that
leaked: whoever uses it first is the one the laptop sees, and the real
runner's screen would then show an error or a different code.

The protocol messages are defined in a package of their own (say
`internal/join`), with the CLI and the future UI as two drivers. "Wait for a
join, show it as pending, approve or refuse it" is the interface a UI needs.

*My call:* the invite listener is a second entry point in
`internal/transport` (one connection, throwaway key, no allowed list, a
deadline), so it shares the existing log redaction. "Not changing the
transport" means not replacing tailcat; adding to the package is fine.
tailcat v0.7.0 documents an empty `AllowedClients` as allowing every
client, leaving the address's pre-shared key as the gate, which is what the
invite needs.

The invite may also be shown as a QR code, for a joining device with a
camera such as a future iOS client. The QR code is exactly as secret as the
text. Not built until such a device exists.

### Host certificate renewal

- **Automatic.** Whenever the laptop's client connects to a runner and sees
  fewer than 10 days left on its host certificate, it signs a new 30-day one
  with the day key and sends it over the same SSH session (a new SSH exec
  command). No extra prompt: the day key is already unlocked for the day's
  client certificate. The runner checks the certificate chains to
  `owner.pub` and certifies its own key and name, saves it, and uses it for
  new connections without restarting.
- **After expiry.** `allmyram renew <runner>` connects trusting the host
  key pinned in `client.json` at join (the certificate's key must match it)
  instead of the expired certificate, then pushes a new certificate. Only
  `renew` accepts an expired host certificate; every other command keeps
  refusing one.
- *My call:* the host certificate has one home, the runner's state
  directory, for joins and renewals alike, because `/etc/allmyram` is not
  writable by the runner. One location means no rule is needed for which of
  two copies wins.

### Removing and revoking

- `allmyram remove <runner>` drops the runner from `client.json`: the
  laptop stops trusting and using it, at once. It changes nothing on the
  runner, which keeps trusting the laptop's key until that key is revoked
  or the runner is uninstalled, and it gets no later pin changes. That
  costs nothing while the laptop is the only client: what the runner trusts
  is the laptop's own key. To retire a machine, uninstall allmyram on it as
  well.
- Revoking a client means unpinning its key. Runners admit a client only
  if its certificate's key is pinned, so `sshsrv` refuses an unpinned key
  on its next connection and closes any connection it already has.
- **The pinned set is signed whole, with a version.** The owner key signs
  the complete list of pinned client keys plus a version number that only
  goes up (kept on the laptop). A runner stores the latest set it accepted
  and accepts a new one only if its version is higher; the same version
  with the same content is acknowledged again, so retries are safe, and an
  older signed set can never be replayed to bring a revoked key back. The
  set is checked against `owner.pub` and signed by the owner key itself,
  not the day key, so neither a stolen client key nor a stolen day key can
  change it. Each change is a Touch ID prompt the owner started. A join
  reads the current signed set under the same lock as pin changes and
  sends it. On a rejoin under the **same** owner key, the runner keeps
  whichever set has the higher version, its own or the join's, so a rejoin
  can never undo a revocation the runner already has. Only a rejoin under a
  **new** owner key replaces the set outright and starts the version afresh,
  since the root who ran it vouches for the new `owner.pub`.
- Changing the pinned set is one exclusive step on the laptop: take a lock
  file, reread the stored set and version, apply the change, sign, save,
  release. So two changes made at once (a `pin` racing a `revoke`) each
  build on the other's result, and a later version can never quietly
  restore a key an earlier one removed.
- `allmyram revoke <key>` and `allmyram pin <key>` sign a new set and push
  it to every runner in `client.json` over SSH, reporting which ones they
  could not reach. After that, every connection the laptop makes to a
  runner first sends the latest set if that runner has an older one, so a
  runner that was offline gets it the next time the laptop reaches it.
  Until then that runner still admits the old key, and `revoke` says so by
  name.
- With one client, the case this serves is a client key copied away: make a
  new client key, pin it, then revoke the old one. The laptop keeps the old
  key and can still renew its certificate until every runner has
  acknowledged the set that pins the new key; only then is the old key
  revoked and deleted, so an offline runner never ends up trusting a key
  the laptop no longer has. If the old key is gone first, that runner is
  rejoined. A stolen laptop needs no
  action, since its access lapses with its day key; revoking from another
  machine would need the owner key, which is on the laptop. A lost owner
  key (including one invalidated by a fingerprint change) means a new
  `allmyram init` and rejoining every runner; a join replaces `owner.pub`,
  so nothing else is needed.
  A runner cannot remove an old node key from tailcat without restarting;
  the SSH layer refusing is what makes revocation take effect.

### Existing runners

*My call:* no mixed old-and-new state. There are only two runners (smaug,
and the macOS runner once it merges), so the cutover is: run `allmyram
init`, then rejoin each runner with `--join`. A runner not yet rejoined
simply stops working with the new client until it is. Rejoining replaces
`ca.pub` with `owner.pub` and replaces the host certificate and allowed
list. The manual flags (`--ca-pub`, `--host-cert`, `--allowed`) are
removed in favour of `--join`. This keeps one set of checks in the code
instead of two, and means `renew` only ever deals with joined runners,
which all have a pinned host key.

## Left open

- **Renewal for a client away from the CA** (another machine, an iOS app).
  Such a client cannot reach the owner key on the laptop for its own day
  key. Decide when there is a second client.
- **Adding a second client's node key to existing runners.** The same
  owner-signed push as pinning would do it, with `AddAllowedClient`. Not
  needed while the laptop is the only client.
- **Making lifetimes configurable**, if one prompt a day turns out to feel
  wrong (Gavin: "we can configure if that ends up feeling wrong").

## Left to the builder

- The wire format of the join messages.
- The fingerprint's exact form (length, digits or words), as long as both
  screens show it whole and it is computed over everything step 4 of
  "Joining a runner" lists: the invite's server key, the runner's dialing
  key and the complete, ordered exchange.
- Names and flags of the new commands, beyond those used above.
- How `install.sh` and the macOS `allmyram install` hand the invite to
  `allmyram join` and pick up what it wrote.
- Where exactly the pinned keys and the host certificate live under the
  runner's state directory, and how the runner reloads them.
- The format of an owner-signed pin change, the day-key principal, and the
  extension name that carries a day key's certificate.
