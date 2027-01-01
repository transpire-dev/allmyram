# How to set up the laptop

Do this once, on the laptop you'll run jobs from. It takes a few minutes.
With [Hoard](install-hoard.md) it is one button. Afterwards you can [add
runners](add-a-linux-runner.md) and [run jobs](run-a-job.md).

## Before you start

- An Apple-silicon Mac. [Hoard](install-hoard.md) makes the owner key in the
  Mac's Secure Enclave, so nothing else needs installing. If you'd rather
  keep the owner key in another ssh-agent, such as Secretive or a YubiKey's,
  see [Using another ssh-agent](#using-another-ssh-agent). A Mac without
  Hoard, such as one set up from the release tarball alone, needs that too:
  the `allmyram` command doesn't make keys.
- Hoard installed, which brings the `allmyram` command with it ([Install
  Hoard](install-hoard.md)). Without Hoard, the `allmyram` binary on your
  `PATH`: [Install allmyram](#install-allmyram) says how; check with
  `command -v allmyram`.

You don't need a Tailscale account, and having one changes nothing: the
machines talk over tailcat, and allmyram's own keys say who may connect.

## Install allmyram

Install the newest `vX.Y.Z` release from the [releases
page](https://github.com/transpire-dev/allmyram/releases). The
`vmimage-...` releases there hold only the Mac VM image. In the commands
below, put the release's version in place of `vX.Y.Z`.

The easiest way on a Mac is the Hoard app: [install
Hoard](install-hoard.md), which needs nothing set up first, and its Settings
has an Install Command-Line Tool button that puts `allmyram` on your `PATH`.
Skip the rest of this section if you do. To install the binary alone,
follow the steps below.

1. Make a directory for the release and download the darwin/arm64 tarball
   and `SHA512SUMS` into it with `gh` or `curl`. The darwin binary is signed
   with Transpire LLC's Developer ID. `gh` and `curl` don't quarantine a
   file the way a browser does.

    ```sh
    mkdir allmyram-vX.Y.Z && cd allmyram-vX.Y.Z
    gh release download vX.Y.Z --repo transpire-dev/allmyram --pattern '*darwin-arm64*' --pattern SHA512SUMS
    ```

    Or download with `curl` in place of `gh release download`. The
    attestation check in the next step still needs `gh`.

    ```sh
    curl -fL -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/allmyram-vX.Y.Z-darwin-arm64.tar.gz \
      -O https://github.com/transpire-dev/allmyram/releases/download/vX.Y.Z/SHA512SUMS
    ```

2. Check the download:

    ```sh
    shasum -a 512 -c SHA512SUMS --ignore-missing \
      && gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram
    ```

    `shasum` prints `allmyram-vX.Y.Z-darwin-arm64.tar.gz: OK`, which shows
    the files arrived intact; `--ignore-missing` skips the Linux tarball you
    didn't download. `SHA512SUMS` comes from the same release, so it can't
    show who built them. `gh attestation verify` checks that the
    repository's release workflow built the tarball; it needs `gh`, signed
    in with `gh auth login`. Without `gh`, the checksum is your only check.
    If the checksum fails, the files are damaged or incomplete: `cd ..`,
    delete the `allmyram-vX.Y.Z` directory, and download again. If `gh
    attestation verify` can't run, because `gh` isn't signed in or can't
    reach GitHub, fix that and run the check again. Install nothing until it
    passes. If it runs and says the attestation doesn't verify on a download
    whose checksum passed, stop. The release itself is suspect, and
    downloading again won't fix it. Don't install it; [report it](https://github.com/transpire-dev/allmyram/security/advisories/new),
    as [SECURITY.md](https://github.com/transpire-dev/allmyram/blob/main/SECURITY.md) describes.

3. Unpack it and copy the binary onto your `PATH`:

    ```sh
    tar -xzf allmyram-vX.Y.Z-darwin-arm64.tar.gz
    sudo mkdir -p /usr/local/bin
    sudo cp allmyram-vX.Y.Z-darwin-arm64/allmyram /usr/local/bin/
    ```

4. Check the version:

    ```sh
    allmyram --version
    ```

    The first line is `allmyram vX.Y.Z`, followed by the commit it was
    built from and the Go version.

There are two other ways to get the binary:

- From a checkout with Go installed, run `go install ./cmd/allmyram`.
  Use the checkout because the hybrid SSH dependency uses a temporary
  `replace` directive that prevents installation with `@version`.
  The binary in `$(go env GOPATH)/bin` works as the laptop, but it
  lacks the Mac runner's VM payload, so it can't be a [Mac
  runner](add-a-mac-runner.md): a runner started from it fails with `this
  allmyram was built without the Mac runner's VM payload`.
- From a checkout, `just build-darwin` builds
  `dist/darwin-arm64/allmyram`. Copy it to `/usr/local/bin` as in step 3.
  Its version names the commit unless the checkout is at a release tag.

## Check existing client and host keys

For a first installation, continue to [the keys](#the-keys-briefly).
Before upgrading an existing hoard, open the client configuration you
use (normally `~/.config/allmyram/client.json`). Check the first word of
each runner and sink's `host_key` entry and of the certificate named by
`client_cert`. If that setting is empty or absent, check `client-cert.pub`
beside the configuration file.
Keep `client.json` private because it contains secret addresses.

The client certificate must start with `ssh-mldsa87-p384-cert` and each
host key with `ssh-mldsa87-p384`. This applies to every owner key type.
If you see Ed25519 client or host keys, fetch any artifacts you need
and [save the run history and logs](collect-telemetry-with-a-sink.md#query-an-archive-offline)
before replacing the setup. Start with a fresh laptop configuration
using the [setup steps](#steps), then install and join each member
afresh with its own invite. Old job artifacts cannot be fetched with
the new setup.
On a machine already hosting a sink,
[set aside its old identity](#replace-a-sink-identity) before installing.

On a fresh install the runner generates its host key automatically.
On Linux and macOS, the installer reuses a stored hybrid key and
refuses an Ed25519 key before replacing the runner binary. To replace
the key, back up the existing identity for rollback and pass
`--host-key FILE --join` with a fresh invite. Use an unencrypted
`ssh-mldsa87-p384` private key with its matching public key in `FILE.pub`.

Keep the laptop configuration directory outside project trees. Snapshots
omit that directory and any custom SSH and tailcat private key paths.
Git also sends the snapshot's ancestors. The client refuses a snapshot
that contains an exact copy of either configured private key anywhere in
the history it sends. If you committed a key, replace it and clean up
the repository history before submitting another run.
If the configuration directory holds the project root, the run stops
before sending the snapshot.

### Replace a sink identity

Save the telemetry archive first. Keep the old binaries and laptop
configuration for rollback. On Linux, let any jobs on the same machine
finish too. The runner and sink share a binary.

Stop the sink and move its entire `state` directory into a new private
directory. Leave `data` in place. On Linux run:

```sh
sudo systemctl stop allmyram-sink &&
backup=$(sudo mktemp -d /var/lib/allmyram-sink/previous.XXXXXXXX) &&
sudo mv /var/lib/allmyram-sink/state "$backup/state" &&
printf 'Saved sink state in %s\n' "$backup"
```

On a Mac, run as the user who installed the sink:

```sh
base="$HOME/Library/Application Support/allmyram-sink"
launchctl bootout gui/$(id -u)/name.allmyram.sink &&
backup=$(mktemp -d "$base/previous.XXXXXXXX") &&
mv "$base/state" "$backup/state" &&
printf 'Saved sink state in %s\n' "$backup"
```

Continue only after the move succeeds. Keep the printed path private.
Use a fresh `allmyram invite --sink` from the new laptop setup and
follow the [Linux](collect-telemetry-with-a-sink.md#add-the-sink-on-linux)
or [Mac](collect-telemetry-with-a-sink.md#add-the-sink-on-a-mac)
installation steps with `--join`. The installer creates a new identity.
For rollback, stop the sink, set aside the new state separately and
restore the saved `state` directory with the old binaries and laptop
configuration.

## The keys, briefly

allmyram has no server to log in to. Your machines trust each other through
keys that all lead back to one key you hold:

- The **owner key** is the root of trust. Hoard makes it in the Mac's
  Secure Enclave, where it stays: it can't be copied off the Mac. macOS asks
  for your password, Touch ID or Apple Watch each time it signs something,
  so you see each use. A key in another ssh-agent has that agent's rules.
- The **client key** identifies this laptop to runners and sinks. `init`
  generates an `ssh-mldsa87-p384` key and asks the owner to approve it.
- The laptop automatically creates and rotates a separate **artifact key**
  to decrypt [files from your runs](../reference/cli.md#allmyram-artifacts).
  This takes no approval.
- The **day key** lets the laptop work all day on one approval. Once
  a day the owner key certifies a fresh day key for 24 hours, and the day
  key signs everything routine after that: the laptop's client certificate
  and the runners' host certificates.
- A **host certificate** is what a runner shows the laptop to prove it
  joined your hoard. You get one for each runner when you add it.
- An **invite** is a one-time secret that lets a runner join. You make one
  each time you [add a runner](add-a-linux-runner.md).

If someone copies the laptop's files, they can reach your runners until the
day key runs out, at most 24 hours. A new day key needs the owner key, which
can't be copied. [What the prompt protects](#what-the-prompt-protects) says
what the approval is worth.

## Steps

With Hoard:

1. Open Hoard, which is a menu-bar app: its menu-bar item has Open hoard…
   and Settings…. On a laptop with no `client.json`, its window shows a setup
   screen, "Set up this laptop", in place of the runs. It says that Hoard
   keeps allmyram's owner key in this Mac's Secure Enclave, that the key
   never leaves this Mac, and that macOS asks for your password, Touch ID
   or Apple Watch each time it signs.

    Under the Set Up button the screen says "Already keep an owner key in an
    ssh-agent?" and tells you to run `allmyram init --owner-key …` in a
    terminal instead.

    ![Hoard's setup screen: the title Set up this laptop, a paragraph about the owner key in the Secure Enclave, and a Set Up button](../images/hoard/setup-light.png#only-light){ width="1024" height="678" }
    ![Hoard's setup screen: the title Set up this laptop, a paragraph about the owner key in the Secure Enclave, and a Set Up button](../images/hoard/setup-dark.png#only-dark){ width="1024" height="678" }

2. Choose **Set Up**. Hoard makes the owner key, or reuses one it already
   made, and runs `allmyram init` with it, showing `Setting this laptop up
   with the owner key…`. macOS asks you to approve twice: once to approve
   the client key, once for the first day key. The screen then says `This
   laptop is set up`, with the fingerprints of the owner key and the client
   key, and `Next, add a runner`, which tells you to run `allmyram invite`
   in a terminal and paste the invite into `sudo allmyram-warden install
   --name NAME --join` on the runner (`allmyram install --name NAME --join`
   on a Mac). Choose **Done**; the window then shows the runs.

    ![Hoard's setup screen after Set Up: This laptop is set up, the owner key's and client key's fingerprints, what to do next, and a Done button](../images/hoard/setup-done-light.png#only-light){ width="1024" height="678" }
    ![Hoard's setup screen after Set Up: This laptop is set up, the owner key's and client key's fingerprints, what to do next, and a Done button](../images/hoard/setup-done-dark.png#only-dark){ width="1024" height="678" }

    If `init` fails, the screen says `Setup did not finish` with `init`'s
    error text, and the button reads **Try Again**. The key Hoard made is
    kept and reused.

3. Check the result in a terminal, if you've installed the command-line
   tool:

    ```sh
    allmyram info
    ```

    It never asks for approval. On a new laptop it shows something like:

    ```
    allmyram:     vX.Y.Z (commit 7e5ca91a5a39e97f1409664e4dc96ccd1c5cfe4d, go1.27.4)
    owner key:    SHA256:...
    agent:        offers the owner key
    client key:   SHA256:... (approval valid, not revoked)
    day key:      ends 2026-12-05 14:35 PST (23h59m left)
    client cert:  ends 2026-12-05 14:35 PST (23h59m left)
    revocations:  0
    laptop clock: not measured (no disagreement seen)
    ```

    The laptop is set up when `agent` says `offers the owner key` and the
    client key says `approval valid, not revoked`. Next, [add a Linux
    runner](add-a-linux-runner.md) or [a Mac runner](add-a-mac-runner.md).

`init` keeps everything in `~/.config/allmyram`, which only you can read.
It saves Hoard's agent socket in `client.json`, so later commands find the
owner key there.

### From a terminal

Set Up runs `allmyram init` for you, so the laptop is set up once it
finishes. `init` with no `--owner-key` uses the key Hoard holds, which
Hoard makes when you choose Set Up. That serves a second client config that
shares Hoard's key:

```sh
allmyram init --config PATH
```

`PATH` is a `client.json` in a directory of its own: the config's keys and
state live beside it, so two configs must not share a directory.

A Mac where Hoard has made no key gets an error that says to open Hoard and
choose Set Up, or to pass `--owner-key` for a key in another agent. Hoard
starts if it isn't running. `--json` prints the result as one JSON object.
[`allmyram init`](../reference/cli.md#allmyram-init) has the flags.

## Hoard and the owner key

Hoard keeps the owner key's handle in `~/Library/Application Support/Hoard/`,
a directory only you can read:

| File | Holds |
|---|---|
| `owner-key` | the owner key's handle |
| `owner-key.new` | a new key, while Hoard replaces the owner key |
| `agent.sock` | the socket of Hoard's ssh-agent, which serves the owner key to `allmyram` |
| `agent.lock` | held by the Hoard that listens on the socket |

The handle works only on this Mac's Secure Enclave. There is no backup to
restore: if `owner-key` is deleted, or restored onto another Mac, the key
is lost, and [the recovery](look-after-keys-and-machines.md#the-owner-key-is-lost)
is a new owner key and rejoining every runner and the sink.

Hoard's ssh-agent serves this one key, to `allmyram`, and answers nothing
else: it can't add, remove or lock keys, and it isn't meant to be your
`SSH_AUTH_SOCK`. It runs while Hoard does.

A command that needs the owner key, or that asks the agent for it, such as
`info`, starts Hoard if Hoard holds the key and isn't running. That
includes commands run from scripts or over ssh whose day key has expired,
such as `cancel`, `status` and `attach`, so such a command can open the
Hoard app on the Mac. `runs`, `hoard`, `watch` and `serve` never ask for the
owner key and never start Hoard; a query to the sink with an expired day key
says to run `allmyram renew-day-key`, and Hoard says the day key has ended
and offers Renew Day Key. If Hoard can't be started, for
instance in an ssh session with nobody logged in at the screen, the command
fails with `Hoard holds the owner key and isn't running; open Hoard and try
again`. If Hoard opened but its agent did not answer within 10 seconds, it
fails with `Hoard was opened, but its ssh-agent did not answer`; Hoard's
Settings says why when its agent could not start. Hoard is not a login item: after a reboot, the first command that
needs the owner key starts it.

### What the prompt protects

Each signature of the owner key waits for your password, Touch ID or Apple
Watch. macOS accepts the account password alone for this prompt, so a
closed lid with an external keyboard needs no fingerprint. The key is made
this way by a build-time setting of Hoard that is on in this build. A key
keeps the policy it was made with for life: a later build with the setting
off changes nothing for a laptop already set up. Settings (from the
menu-bar item; the window scrolls, so scroll to the Owner Key section) says
whether the key in Hoard asks and whether a new one would.

The key can't be copied off the Mac whether or not it asks. Any process
running as you can ask the key for a signature, or load its handle and ask
the Secure Enclave itself; the prompt means you see and answer each request.
The dialog reads, for a day key, "Hoard is trying to renew allmyram's day
key, good from 2026-12-21 14:00 until 2026-12-22 14:05." (times in your
local time, spanning 24 hours and a few minutes). For other requests it
names the client key being approved or revoked, or says whether a sink
record changes the sink or stops the runners reporting to one; one Hoard
doesn't recognize says so. The words in the dialog can be
trusted only when the request came through Hoard's agent, which is what the
dialog names: a process that loads the handle itself still needs your
answer, but it writes its own message, and macOS shows the dialog as that
process's. An unexpected prompt, or one that doesn't name Hoard, is one to
cancel.

## If `init` fails

When a check or an approval fails, `init` has written none of the owner,
client or day key files, so you can fix the problem and run it again. In
Hoard, Try Again does that.

- **`Hoard holds the owner key and isn't running; open Hoard and try again;
  open Hoard and choose Set Up, or pass --owner-key`** Hoard couldn't be
  started: there is no Hoard on this Mac, or nobody is logged in at the
  screen. A launch that failed adds its error after the first part. On a
  first setup the last part reads `open Hoard and choose Set Up, or pass
  --owner-key`: open Hoard and choose Set Up, which finishes the setup. (The
  last part follows the config given to `init`, so a second config, with
  the default one already set up, gets this advice too, though Hoard shows
  no Set Up button then; open Hoard so that it is running and repeat
  `init --config PATH`, and check with `allmyram info --config PATH`. That
  works only once Hoard holds a key: when the default config's owner key
  is in another agent and Hoard has never made one, the retry says `Hoard
  has none`; name that key instead, with `init --config PATH --owner-key
  SHA256:... --agent-socket SOCKET`.)
  Check it with `allmyram info`; run `init` again only for a second config
  (`init --config PATH`) that is not set up yet. On a laptop that is
  already set up, the last part reads `open Hoard and make a new owner key
  in its Settings, or pass --owner-key`: that replaces the owner key and
  drops the runners, so choose it only to replace the key; otherwise open
  Hoard and repeat your command. Without Hoard, pass `--owner-key` and
  `--agent-socket` for a key in another agent.
- **`Hoard was opened, but its ssh-agent did not answer; ...`** Hoard
  started, or was already running, and its agent did not answer within 10
  seconds. Open Hoard's Settings: the Owner Key section says why when its
  agent could not start. Quit Hoard, open it again and run `init` again.
- **`Hoard could not use the owner key just now; the Mac may be locked:
  unlock it and try again`** Hoard has the key but macOS would not let it
  use it. Unlock the Mac and run `init` again.
- **`no single owner key from Hoard: Hoard has none; ...`** Hoard hasn't
  made a key. Open Hoard and choose Set Up, or pass `--owner-key` for a key
  in another agent.
- **`... Hoard is replacing its owner key; finish that in Hoard's Settings
  first`** A replacement in Hoard's Settings is part-way. Finish it, or
  Cancel it, there.
- **`the ssh-agent would not sign`** You cancelled the macOS prompt. Run
  `init` again, or choose Try Again.
- **`--agent-socket needs --owner-key to say which key in that agent is the
  owner key`** An agent named with `--agent-socket` always needs the key
  named too, however many keys it holds; add `--owner-key SHA256:...`.
- **`... owner.pub exists: this laptop already has an owner`** The laptop
  is already set up; `allmyram info` shows with which key. To replace the
  owner key, see [The owner key is
  lost](look-after-keys-and-machines.md#the-owner-key-is-lost).
- **`... owner.pub is from a first setup that did not finish, with another
  owner key; ... run ...`** An earlier `init` with another key stopped
  before writing `client.json`. No runner has joined, so nothing is
  dropped: run the `init --new-owner` command the message gives, in a
  terminal (Hoard's Set Up can't), to set the laptop up with this key.
- **`... has mode 0755; it holds the laptop's keys, so it must be 0700`**
  Run the `chmod 700` it names, then `init` again.

With another agent, these also apply:

- **`the ssh-agent at ... has no key SHA256:...`** The fingerprint isn't
  one of the keys at that socket. The message lists the keys it does offer,
  after `It offers`.
  Check that you copied the whole fingerprint and passed `--agent-socket`.
  Without `--agent-socket`, `init` asks the agent in `$SSH_AUTH_SOCK`,
  which is usually the system's agent.
- **`the ssh-agent at ... holds no keys`** The agent has no key yet, or the
  socket is another agent's.
- **`no ssh-agent for the owner key`** Pass `--agent-socket`.
- **`reach the ssh-agent: dial unix ...`** The agent isn't running, or the
  socket path is wrong.
- **`owner key type ... is not supported`** The owner key must be
  `ssh-mldsa87-p384`, `ecdsa-sha2-nistp384`, `ecdsa-sha2-nistp256` or
  `ssh-ed25519`.
  Run `ssh-add -L` to see the exact algorithm at the start of each line.

## Day to day

The day key renews itself. A command you run at a terminal renews it once
it has under 8 hours left, so the gap between renewals can be as short as 16
hours. With Hoard's key macOS shows its dialog, about once a day: "Hoard is
trying to renew allmyram's day key, good from 2026-12-21 14:00 until
2026-12-22 14:05." Your password, Touch ID or Apple Watch answers it; the
password alone is enough, so it works with the lid closed and an external
keyboard. A command with no terminal, such as one an agent runs, waits until
the day key has expired, then asks (and starts Hoard if it isn't running,
as [above](#hoard-and-the-owner-key) says). If you're about to leave agents
running overnight, renew it first, so it lasts the night: press **Renew Day
Key** on the day key's row of Hoard's Hoard tab, or run

```sh
allmyram renew-day-key
```

which prints the new day key's end. Either way the owner key may ask you to
approve, wherever it is: Hoard's key shows the dialog above, and a key in
another ssh-agent asks as that agent does. Hoard's menu offers Renew Day Key
too once the day key has under 8 hours left or has ended, and once it has
ended Hoard says so above the runs, with the same button. Hoard renews
nothing by itself. [Certificates and
clocks](../reference/cli.md#certificates-and-clocks) has the rules.

Hoard's owner key can be used only while the Mac is unlocked: it is made with
the access rule "when unlocked, this device only". Making a key while the
Mac was locked was refused in a test. Using an existing key while the
screen is locked has not been tried, and is expected to be refused too,
whatever the prompt setting, so a renewal from an ssh session or a script
is expected to fail until someone unlocks the Mac. When Hoard can't load
the key, the command says `Hoard could not use the owner key just now; the
Mac may be locked: unlock it and try again`, and Hoard keeps the key: it is
not lost. Unlock the Mac and run the command again. A key in another
ssh-agent follows that agent's rules.

## Install the agent skill

If a coding agent works in your checkouts, install the `using-allmyram`
skill. It tells the agent what work to send to your runners, how to split
it, and what an exit status of `allmyram run` means. The `allmyram` binary
carries it, so there is nothing more to download. Releases after v0.1.4
have the command; with an older one, link the skill from a checkout as
[`skills/README.md`](https://github.com/transpire-dev/allmyram/blob/main/skills/README.md)
shows.

```sh
allmyram link-skill
```

It writes the skill to `~/.claude/skills/using-allmyram` for Claude Code
and to `~/.agents/skills/using-allmyram` for agents that read that
directory, each when `~/.claude` or `~/.agents` exists, and to
`~/.agents/skills` alone when neither does. It prints one line for each.
In Hoard, choose Install Agent Skill in Settings instead.

If it says something else is there, that is a skill it did not write, or a
copy you changed. It leaves it alone and prints an `mv` command that moves
it aside to a path nothing uses yet; run that if you want this version, then
`allmyram link-skill` again. If you linked the skill from a checkout of this repository, the link
is left alone too. [`allmyram link-skill`](../reference/link-skill.md) has
the details.

## Upgrade the laptop

[Check existing client and host keys](#check-existing-client-and-host-keys) first.

Upgrade your runners first: a runner refuses request fields it doesn't
know, so a newer laptop's runs fail against an older runner.

If you installed the command from Hoard, replace Hoard in Applications with
the new release's, as in [Install Hoard](install-hoard.md#upgrade).
Otherwise download, check and unpack the new release as in [Install
allmyram](#install-allmyram), with its version in place of `vX.Y.Z`, so it
gets a directory of its own, and
copy its `allmyram` over the one in `/usr/local/bin`. Then check that the
first line is the new version:

```sh
allmyram --version
```

If you installed the [agent skill](#install-the-agent-skill), run
`allmyram link-skill` again, or choose Install Agent Skill in Hoard's
Settings when it offers it: the skill is a copy, so when the new release's
skill differs, the old one stays until you do.

## Using another ssh-agent

Pass `--owner-key` to select a key from your ssh-agent instead of Hoard's
key. The agent must be able to sign with `ssh-mldsa87-p384`,
`ecdsa-sha2-nistp384`, `ecdsa-sha2-nistp256` or `ssh-ed25519`.

For a hybrid owner key in Pocket Signer, select the fingerprint of the
`ssh-mldsa87-p384` key. Make sure your runners and sinks also support
hybrid owners before you join them.

With a hybrid owner, allmyram generates an `ssh-mldsa87-p384` day key
at setup and on each renewal. An existing Ed25519 day key stays valid
until it expires. Run `allmyram renew-day-key` to switch sooner.
Other owner types continue to use Ed25519 day keys.

1. Make a key in the agent, one that asks you before every signature: the
   24-hour limit on a copied laptop holds only if a new day key needs you.
   In Secretive, for example, choose the "current biometry" unlock mode
   (only your enrolled fingerprints unlock the key, so if you add or remove
   one in System Settings the key stops working for good; the owner key is
   then [lost](look-after-keys-and-machines.md#the-owner-key-is-lost)) or
   "presence required" (Touch ID or your login password unlocks it).

2. List the agent's keys and copy your key's fingerprint. For Pocket
   Signer, use an `ssh-add` that understands `ssh-mldsa87-p384`.

    ```sh
    OWNER_SOCKET=~/.config/pocket-signer/agent.sock
    SSH_AUTH_SOCK="$OWNER_SOCKET" ssh-add -l
    ```

    For Secretive, use its socket instead.

    ```sh
    OWNER_SOCKET=~/Library/Containers/com.maxgoedjen.Secretive.SecretAgent/Data/socket.ssh
    SSH_AUTH_SOCK="$OWNER_SOCKET" ssh-add -l
    ```

    Each line shows one key: its size, its fingerprint (`SHA256:...`), its
    comment and its type. Listing keys doesn't ask for approval. The
    `OWNER_SOCKET=` lines work in zsh and bash. In fish, use
    `set OWNER_SOCKET` followed by the socket path.

    If `ssh-add` omits the hybrid key, run the next command with the
    literal placeholder `SHA256:...`. When no fingerprint matches,
    `init` lists the agent's fingerprints and key types after `It offers`.
    Check the fingerprint against Pocket Signer before using it.

3. Run `init` with the agent's socket and that fingerprint. Leave out
   `--agent-socket` to use `$SSH_AUTH_SOCK`, read each time a command runs.

    ```sh
    allmyram init --agent-socket "$OWNER_SOCKET" --owner-key SHA256:...
    ```

    The agent asks you to approve twice: once for the client key, once for
    the first day key. `init` prints the two fingerprints:

    ```
    owner key:  SHA256:...
    client key: SHA256:...
    ```

    It saves the socket in `client.json`, so later commands don't need
    `--agent-socket`. Check the result with `allmyram info`, as above.

    Pass `--agent-socket` for Hoard's sake too: Hoard's Renew Day Key runs
    with the `SSH_AUTH_SOCK` macOS gives Hoard, which is not your shell's,
    so without a saved socket it may ask an agent that lacks the key. Hoard
    then says the setup names no agent, and you renew with `allmyram
    renew-day-key` in a terminal whose `SSH_AUTH_SOCK` is that agent. No
    command saves the socket on a laptop already set up, short of `init
    --new-owner`; set `owner_agent_socket` in `client.json` instead, as
    [Look after keys and
    machines](look-after-keys-and-machines.md#the-owner-key-is-lost) says.

### A laptop already set up with another agent

It keeps working untouched. Hoard's Settings has an Owner Key section that
says where the key is: in another ssh-agent, at its socket. To move to
Hoard's key, choose **Move to Hoard…**. A dialog names the key it replaces,
and each runner and sink that will be dropped, and asks you to confirm with
**Move to Hoard**; Hoard then makes a key and runs `allmyram init
--new-owner`. Every runner and the sink must rejoin afterwards,
as after any `--new-owner`: Hoard lists the steps. A Secure Enclave key is
made in the enclave, so the old key can't be moved in and the runners can't
be kept.

A second client config (`--config`) that shares Hoard's key is not updated
when Hoard replaces the key, and can no longer renew: it needs its own
`allmyram init --config PATH --new-owner`.
