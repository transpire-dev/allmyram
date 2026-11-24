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
screens, and an approval, with security kept as it is today.

## Goals

- A new runner joins with `allmyram invite` on the laptop, one install
  command with `--join <invite>` on the runner, and the owner's approval
  after comparing a short fingerprint on both screens (Gavin: "have me
  manually allow it after presenting it and doing fingerprinting live").
- Nothing is copied by hand except the invite. No host keys, certificates,
  `ca.pub` or node keys cross between machines through a person, and no one
  reads a secret file: the runner's address reaches `client.json` inside the
  join session, and the laptop's tailnet IP (today's `--tailnet-peer`)
  reaches the runner the same way.
- Host certificates renew themselves while the runner is in use (Gavin chose
  automatic). A runner left unused until its certificate expires is
  recovered with one command, `allmyram renew <runner>`.
- The laptop's own client certificate renews itself.
- The owner can remove a runner and revoke a client certificate. A
  revocation takes effect on each runner as soon as that runner has it; the
  laptop keeps delivering it until every runner does.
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

## Anti-goals

- **Weakening security.** In particular, no join that rests only on the
  owner comparing a fingerprint. LAN discovery with fingerprint-only
  approval (Bluetooth style) was rejected: "C is a hard no".
- A runner's long-lived tailcat address appearing on any screen or in any
  file a person has to read.
- Dropping SSH certificates in favour of tailcat keys alone (see
  Approaches).

## Constraints

- Transport is tailcat v0.7.0. `Server.AllowedClients` empty means "everyone"
  (`transport.Listen` refuses an empty list for that reason).
  `Server.AddAllowedClient` adds a key at runtime; there is no way to remove
  one without restarting the server.
- A tailcat address is a bearer secret shared by every client of a runner.
  It can be revoked only by giving the runner a new key, which changes the
  address for everyone.
- The runner's SSH server (`internal/sshsrv`) uses `ssh.CertChecker`, which
  has an `IsRevoked` hook that is unused today.
- On Linux, `/etc/allmyram` is root-owned and not writable by
  `allmyram-runner`; the runner's writable state is under
  `/var/lib/allmyram/runner/state`. `install.sh` is the only step that runs as
  root. The macOS runner's `allmyram install` (on the plan-2 branch, not yet
  on main) has the same flags. *My call:* this work builds `allmyram join`
  as a command any installer can call, and wires it into `install.sh`. The
  macOS installer gains `--join` in whichever branch merges second.
- The CA directory must stay 0700 and the CA key 0600. Today `prepareCADir`
  checks the directory only when the CA is created, and `loadCA` checks only
  the key file. Every new path that reads the CA (`init`, `invite`, renewal,
  `revoke`) checks both.

## Approaches

Two decisions shaped the design.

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

## Design

### Members and roles

Every machine in the hoard is a member with a key pair and a certificate
from the CA. A runner's certificate is a host certificate whose principal is
its name; a client's is a user certificate with principal `client`, as
today. The CA directory is separate from any member's files, as it is
today (`~/.config/allmyram-ca` and `~/.config/allmyram`).

### Setting up the laptop: `allmyram init`

One command that does what `ca init`, `keygen` and `ca sign-client` do today:
creates the CA directory, creates the laptop's client key and tailcat key,
and signs the client certificate. The laptop's client identity goes through
the same code that approves any other member; since it runs on the CA's own
machine there is no network step and no fingerprint. `ca init`, `keygen` and
`sign-*` remain for manual use.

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
   and its tailcat address. The laptop sends the CA public key, its own
   client node key, and its tailnet IP for the egress self-check (what
   `--tailnet-peer` gives today). *My call:* `invite` finds that IP on its
   own (the laptop's address in Tailscale's 100.64.0.0/10 range) and takes
   `--tailnet-peer` to override it; a `--tailnet-peer` given to the installer
   still wins on the runner.
4. Both sides print the same fingerprint: a hash of the invite's server key,
   the node key the runner dialed with, and every message exchanged in
   step 3 (so it covers the runner's name, host key and address, the CA
   public key and the laptop's client node key: everything either side will
   trust afterwards). Any difference changes it. The laptop shows the
   runner's name and asks the owner to approve. *My call:* hash the whole
   transcript rather than a fixed list of keys, so a later message added to
   the protocol is covered without anyone remembering to add it.
5. On approval, the laptop signs the host certificate (30 days, principal =
   the runner's name) and sends it. The runner's side writes `ca.pub`, the
   host certificate, the allowed list and the tailnet peer, then tells the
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

### Automatic renewal

- **Host certificates.** Whenever the laptop's client connects to a runner
  and sees fewer than 10 days left on its host certificate, it signs a new
  one and sends it over the same SSH session (a new SSH exec command). The
  runner checks it certifies its own key and name, saves it, and uses it
  for new connections without restarting. *My call:* the host certificate
  has one home, the runner's state directory, for joins, renewals and the
  manual `--host-cert` flag alike, because `/etc/allmyram` is not writable by
  the runner. One location means no rule is needed for which of two copies
  wins. On an existing runner, rerunning `install.sh` moves the certificate
  from `/etc/allmyram/runner-host-key-cert.pub` into the state directory and
  points `runner.json` at it.
- **An expired host certificate.** `allmyram renew <runner>` connects
  trusting the host key pinned in `client.json` at join (the certificate's
  key must match it) instead of the expired certificate, then pushes a new
  certificate. Only `renew` accepts an expired certificate; every other
  command keeps refusing one. *My call:* this beats making a rejoin the
  only way back for a runner that sat unused for a month.
- **The laptop's client certificate.** When the client finds its
  certificate expired or close to it and can read the CA directory, it signs
  a new one silently instead of failing with "ask the owner to renew it".
  *My call:* this keeps security the same. The 24-hour lifetime protects
  against a client key copied away without the CA directory, and a thief
  holding only the client key still cannot renew. Anyone who can read the CA
  directory could already sign certificates by hand today. `client.json`
  gains a `ca_dir` field (default `~/.config/allmyram-ca`).

### Removing and revoking

- `allmyram remove <runner>` drops the runner from `client.json`: the
  laptop stops trusting and using it. It changes nothing on the runner, which
  keeps trusting the laptop's key until that key is revoked or the runner is
  uninstalled, and it gets no later revocations. That costs nothing while
  the laptop is the only client: what the runner trusts is the laptop's own
  key. To retire a machine, uninstall allmyram on it as well.
- Runners keep a revoked list (certificate key fingerprints). `sshsrv` checks
  it through `CertChecker.IsRevoked`, so a revoked certificate is refused on
  its next connection to a runner that has the entry. `allmyram revoke
  <certificate or key>` adds the entry to a revoked list on the laptop and
  pushes it to every runner in `client.json` over SSH, reporting which ones
  it could not reach. After that, every connection the laptop makes to a
  runner first sends any entries that runner hasn't acknowledged, the same
  way renewal piggybacks on connections, so a runner that was offline gets
  them the next time the laptop reaches it. Until then that runner still
  accepts the revoked certificate, and `revoke` says so by name. With one client, the case this serves is a client key
  copied away without the CA directory: make a new client key, then revoke
  the old one. If the CA directory itself is lost, revocation cannot help;
  the hoard needs a new CA, which is out of scope here. A runner cannot
  remove the old node key from tailcat without restarting; the SSH layer
  refusing is what makes revocation take effect.

### Existing runners

Runners installed the old way keep working unchanged. Rejoining one with
`--join` replaces its `ca.pub`, host certificate and allowed list. The old
manual flags (`--ca-pub`, `--host-cert`, `--allowed`) stay for now.

## Left open

- **Renewal for a client away from the CA** (another machine, an iOS app).
  The expected shape is that such a client renews through the same channel
  it joined on, which needs the laptop to be reachable. Decide when there is
  a second client.
- **Adding a second client's node key to existing runners.** The same
  SSH push as revocation would do it, with `AddAllowedClient`. Not needed
  while the laptop is the only client.

## Left to the builder

- The wire format of the join messages.
- The fingerprint's exact form (length, digits or words), as long as both
  screens show it whole and it is computed over everything step 4 of
  "Joining a runner" lists: the invite's server key, the runner's dialing
  key and the complete, ordered exchange.
- Names and flags of the new commands, beyond those used above.
- How `install.sh` and the macOS `allmyram install` hand the invite to
  `allmyram join` and pick up what it wrote.
- Where exactly the revoked list and the renewed host certificate live
  under the runner's state directory, and how the runner reloads them.
