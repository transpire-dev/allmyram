# How to set up the laptop

Do this once, on the laptop you'll run jobs from. It takes a few minutes and
two Touch ID prompts. Afterwards you can [add runners](add-a-linux-runner.md)
and [run jobs](run-a-job.md).

## Before you start

- A Mac with Touch ID. Any ssh-agent can hold the owner key (see
  [Using another ssh-agent](#using-another-ssh-agent)), but these steps use
  [Secretive](https://github.com/maxgoedjen/secretive), which keeps the key
  in the Mac's Secure Enclave.
- Secretive installed and running.
- The `allmyram` binary on your `PATH`. [Install allmyram](#install-allmyram)
  says how; check with `command -v allmyram`.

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
Skip the rest of this section if you do. To install the binary alone, follow the steps below.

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

- With Go installed, `go install allmyram.org/cmd/allmyram@vX.Y.Z` builds
  it into `$(go env GOPATH)/bin`. That binary works as the laptop, but it
  lacks the Mac runner's VM payload, so it can't be a [Mac
  runner](add-a-mac-runner.md): a runner started from it fails with `this
  allmyram was built without the Mac runner's VM payload`.
- From a checkout, `just build-darwin` builds
  `dist/darwin-arm64/allmyram`. Copy it to `/usr/local/bin` as in step 3.
  Its version names the commit unless the checkout is at a release tag.

## The keys, briefly

allmyram has no server to log in to. Your machines trust each other through
keys that all lead back to one key you hold:

- The **owner key** is the root of trust. It lives in Secretive and never
  leaves the Secure Enclave. Each time it signs something, Touch ID asks
  you.
- The **client key** is this laptop's own key. `init` makes it and has the
  owner key approve it.
- The **day key** lets the laptop work all day on one Touch ID prompt. Once
  a day the owner key certifies a fresh day key for 24 hours, and the day
  key signs everything routine after that: the laptop's client certificate
  and the runners' host certificates.
- A **host certificate** is what a runner shows the laptop to prove it
  joined your hoard. You get one for each runner when you add it.
- An **invite** is a one-time secret that lets a runner join. You make one
  each time you [add a runner](add-a-linux-runner.md).

If someone copies the laptop's files, they can reach your runners until the
day key runs out, at most 24 hours. A new day key needs your finger on the
Touch ID sensor.

## Steps

1. In Secretive, create a new key for allmyram, and choose the "current
   biometry" unlock mode. In that mode only your enrolled fingerprints
   unlock the key; your login password does not. See [Choosing the unlock
   mode](#choosing-the-unlock-mode) for the trade-off.

2. On the laptop, list the keys Secretive offers:

    ```sh
    SECRETIVE=~/Library/Containers/com.maxgoedjen.Secretive.SecretAgent/Data/socket.ssh
    SSH_AUTH_SOCK="$SECRETIVE" ssh-add -l
    ```

    Each line shows one key: its size, its fingerprint (`SHA256:...`), its
    comment and its type. Copy the fingerprint of the key you just made.
    Listing keys doesn't ask for Touch ID.

    The `SECRETIVE=` line is for zsh and bash, the macOS defaults. In fish,
    use `set SECRETIVE ~/Library/Containers/com.maxgoedjen.Secretive.SecretAgent/Data/socket.ssh`.

3. Run `init` with Secretive's socket and that fingerprint:

    ```sh
    allmyram init --agent-socket "$SECRETIVE" --owner-key SHA256:...
    ```

    Touch ID asks twice: once to approve the client key, once for the first
    day key. Then `init` prints the two fingerprints:

    ```
    owner key:  SHA256:...
    client key: SHA256:...
    ```

    `init` keeps everything in `~/.config/allmyram`, which only you can
    read, and saves the socket in `client.json`, so later commands don't
    need `--agent-socket`.

4. Check the result:

    ```sh
    allmyram info
    ```

    It never asks for Touch ID. On a new laptop it shows something like:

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

## If `init` fails

When a check or a Touch ID prompt fails, `init` has written none of the
owner, client or day key files, so you can fix the problem and run it
again.

- **`the ssh-agent at ... has no key SHA256:...`** The fingerprint isn't
  one of the keys at that socket. The message lists the keys it does offer.
  Check that you copied the whole fingerprint and passed `--agent-socket`.
  Without `--agent-socket`, `init` asks the agent in `$SSH_AUTH_SOCK`,
  which is usually the system's agent, not Secretive's.
- **`the ssh-agent at ... holds no keys`** Secretive has no key yet, or the
  socket is another agent's.
- **`no ssh-agent for the owner key`** Pass `--agent-socket`.
- **`reach the ssh-agent: dial unix ...`** Secretive isn't running, or the
  socket path is wrong.
- **`the ssh-agent would not sign`** The Touch ID prompt was cancelled or
  timed out. Run `init` again.
- **`owner key type ... is not supported`** The owner key must be
  `ecdsa-sha2-nistp256` or `ssh-ed25519`. `ssh-add -l` shows the type at
  the end of each line, as `(ECDSA)` or `(ED25519)`.
- **`... owner.pub exists: this laptop already has an owner`** The laptop
  is already set up; `allmyram info` shows with which key. To replace the
  owner key, see [The owner key is
  lost](look-after-keys-and-machines.md#the-owner-key-is-lost).
- **`... has mode 0755; it holds the laptop's keys, so it must be 0700`**
  Run the `chmod 700` it names, then `init` again.

## Day to day

The day key renews itself. A command you run at a terminal renews it once
it has under 8 hours left, with one Touch ID prompt. A command with no
terminal, such as one an agent runs, waits until the day key has expired,
then prompts. If you're about to leave agents running overnight, renew it
first, so it lasts the night:

```sh
allmyram renew-day-key
```

It prints the new day key's end. [Certificates and
clocks](../reference/cli.md#certificates-and-clocks) has the rules.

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
it aside to a path nothing uses yet; run that if you want this version, then `allmyram link-skill`
again. If you linked the skill from a checkout of this repository, the link
is left alone too. [`allmyram link-skill`](../reference/link-skill.md) has
the details.

## Upgrade the laptop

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

## Choosing the unlock mode

Secretive offers two unlock modes that ask for you on every use:

- **Current biometry** (recommended). Only the fingerprints enrolled now
  unlock the key, so someone who knows your password still can't make a
  day key. If you add or remove a fingerprint in System Settings, the key
  stops working for good, and you [set up a new owner
  key](look-after-keys-and-machines.md#the-owner-key-is-lost) and rejoin
  each runner. A Mac with its lid closed and no Touch ID keyboard can't
  make a day key either.
- **Presence required.** Touch ID or your login password unlocks the key.
  It survives fingerprint changes, but anyone who has the laptop and knows
  your password can use the owner key too.

## Using another ssh-agent

allmyram uses the owner key only through an ssh-agent, so any agent works
if it holds an `ecdsa-sha2-nistp256` or `ssh-ed25519` key. Pass the agent's
socket with `--agent-socket`, or leave it out to use `$SSH_AUTH_SOCK`
whenever a command runs. Pick an agent that asks you before every
signature: the 24-hour limit on a copied laptop holds only if a new day key
needs you.
