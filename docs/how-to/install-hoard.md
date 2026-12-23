# How to install Hoard

allmyram runs development jobs on your spare machines, the runners; together
they are your hoard ([How allmyram runs](../explanation/how-allmyram-runs.md)
says more). Hoard is the Mac app for watching your hoard: a menu bar item and a window
with the runs, their output and the runners. It comes in each release as a
signed, notarized zip. It also carries its own copy of `allmyram`, so it
runs with nothing else installed, and it can put that copy on your `PATH`
for Terminal.

![Hoard's window on the Runs tab: eight runs, with a failed go test selected and its details and output beside the list](../images/hoard/runs-light.png#only-light){ width="1024" height="678" }
![Hoard's window on the Runs tab: eight runs, with a failed go test selected and its details and output beside the list](../images/hoard/runs-dark.png#only-dark){ width="1024" height="678" }

You need an Apple-silicon Mac with macOS 15 or later.

Hoard shows runs and runners, and can cancel a run. It also sets the laptop
up: it makes allmyram's owner key in the Mac's Secure Enclave and serves it
to the `allmyram` command, so the laptop needs no other tool. Until the
laptop is [set up](set-up-the-laptop.md), Hoard's window shows a setup screen
with a Set Up button in place of the runs. Adding runners is done with the
`allmyram` command, which Hoard can install for Terminal.

## Install

1. Go to the newest `vX.Y.Z` release on the
   [releases page](https://github.com/transpire-dev/allmyram/releases), and
   under Assets download `Hoard-vX.Y.Z.zip`. The `.tar.gz` files there are
   the command alone, and the `vmimage-...` releases hold only the Mac VM
   image. Hoard is in v0.1.4 and later.

    A browser is fine: the app is signed and notarized, so the first time you
    open it macOS only asks you once to confirm opening an app downloaded
    from the Internet, and gives no other warning.

    To check the download first, use the `SHA512SUMS` file from the release
    with `shasum -a 512 -c SHA512SUMS --ignore-missing`, and
    `gh attestation verify Hoard-vX.Y.Z.zip --repo transpire-dev/allmyram`.

2. Open the zip, which unpacks `Hoard.app`, and move it to your
   Applications folder. **Do this before you open it.** If you open it from
   Downloads, macOS runs it from a temporary location that it takes away
   later, so Hoard does not start its `allmyram serve` from there and says
   to move it. Quit Hoard, move it to Applications and open it from there.

3. Open Hoard. A menu bar item appears, and the window opens. The menu shows
   the runners and what is running now:

    ![Hoard's menu: all well, three runners, and three runs under way](../images/hoard/menu-light.png#only-light){ width="441" height="351" }
    ![Hoard's menu: all well, three runners, and three runs under way](../images/hoard/menu-dark.png#only-dark){ width="441" height="351" }

    The window's Runs tab lists the runs newest first. The first pop-up
    above the list, **Last 24 hours** at first, chooses how far back it
    looks: the last 24 hours, 7 days or 30 days, or **All** the runs this
    laptop's ledger holds. Hoard remembers the choice. The others choose
    which repo, runner and state to show. A run this laptop sends while
    Hoard watches appears whatever the range; a run sent from elsewhere
    shows only while it runs, unless an `allmyram attach` on this laptop
    saw it end.

    The list shows this laptop's own record of its runs at once; the
    sink's figures, such as how each run ended, what runs now and runs
    from elsewhere, follow when it answers. Until then the count says so,
    as in **8 runs so far**, and a list with no runs at all says it is
    this laptop's ledger that has none. If they take more than a
    moment, the end of the filter bar shows a spinner and **Waiting for
    the sink…**, counting the seconds once one has passed; in a narrow
    window it shows the spinner and the seconds alone. Once the figures
    come, a wait of a second or more is said beside the count, as in
    **84 runs · sink took 2.1s**, or in the count's tooltip where there
    is no room. If the sink does not answer, a warning under the filters
    says **Without the sink's figures** and why; if `allmyram serve`
    itself fails to give the list with them, it says **The sink's figures
    could not be read** and why. Either way the runs on show stay.

    A run that has run well past the time the same command usually takes
    on its runner says both, as `allmyram runs` does: its duration, in
    the list and under **Running now** in the menu, reads **36m (usually
    2m)**, and its details end **it usually takes 2m**. While the list is
    not live, a run is judged by when it was last heard from. Hoard also
    sends one notification for such a run, with no sound, such as **r-…
    on bravo has run 36m; it usually takes 2m**, whether or not its window
    is open. It sends none for a run already past its usual time when
    Hoard first showed it, and none until its runner's heartbeat in the
    last minute has listed it, so a run that ended while the laptop slept
    or Hoard was not following the hoard gets none. This is for
    information: the run goes on. [Usual
    time](../reference/hoard-json.md#usual-time) says how the usual time
    is worked out.

    The window's Hoard tab says more about each runner, the sink and the
    laptop's keys, with **Renew Day Key** on the day key's row for when you
    want a fresh day key now, as before leaving agents running overnight:

    ![Hoard's window on the Hoard tab: runners, sink, and this laptop's day key and certificate](../images/hoard/hoard-light.png#only-light){ width="1024" height="678" }
    ![Hoard's window on the Hoard tab: runners, sink, and this laptop's day key and certificate](../images/hoard/hoard-dark.png#only-dark){ width="1024" height="678" }

    The menu offers Renew Day Key too once the day key has under 8 hours
    left or has ended. When it has ended, Hoard can't ask the laptop's sink
    anything: when that stops Hoard asking or following the laptop's sink,
    the Runs tab says the day key has ended, with the same button, and what
    it shows is not live. The owner
    key may ask you to approve the new day key; see [Set up the
    laptop](set-up-the-laptop.md#day-to-day).

## Install the command-line tool

Hoard runs its bundled `allmyram` unless you set a path to another one in
Settings. To use `allmyram` in Terminal as well:

1. Open Settings, and find the Command-Line Tool section. It says what is
   at `~/.local/bin/allmyram` now, for instance that the command is not
   installed.

    ![Hoard's Settings: the path to allmyram, the Owner Key section saying the key is in Hoard with a Make a New Owner Key button, and the Install Command-Line Tool button](../images/hoard/settings-light.png#only-light){ width="540" height="670" }
    ![Hoard's Settings: the path to allmyram, the Owner Key section saying the key is in Hoard with a Make a New Owner Key button, and the Install Command-Line Tool button](../images/hoard/settings-dark.png#only-dark){ width="540" height="670" }

2. Choose Install Command-Line Tool. Hoard makes `~/.local/bin/allmyram` a
   link to the copy inside Hoard, creating the directory if needed. When a
   regular file is already there, Hoard says what it is and offers Replace.

3. Open a new Terminal window, because a running shell doesn't see the
   change, and check:

    ```sh
    allmyram --version
    ```

    The first line is `allmyram vX.Y.Z`, the version of the Hoard you
    installed. If the shell says `command not found`, `~/.local/bin` is not
    on your PATH: see below.

The link points into the app, so when you replace Hoard with a newer one in
Applications, the command is upgraded too. If you move the app, Settings says
the link points to an app that has moved; choose Install Command-Line Tool
again.

If Settings says `~/.local/bin` is not on your PATH, add it where your login
shell reads it, since Hoard asks a login shell for the PATH:

- zsh, the macOS default: add `export PATH="$HOME/.local/bin:$PATH"` to
  `~/.zprofile`.
- bash: add the same line to `~/.bash_profile`, or to `~/.bash_login` or
  `~/.profile` if you have one of those and no `~/.bash_profile`, since bash
  reads only the first of them it finds.
- fish: run `fish_add_path ~/.local/bin` once.

Then close Settings and open it again to see the change.
[`allmyram link-cli`](../reference/link-cli.md) is the command
behind the button, if you prefer a terminal.

## If Hoard says another allmyram comes first

Settings reports an older `allmyram` earlier on your PATH, because it would
run instead of the one Hoard installed. The usual one is
`/usr/local/bin/allmyram`, put there by the steps in [Set up the
laptop](set-up-the-laptop.md#install-allmyram) before Hoard existed. Settings
shows the command to remove it, for instance:

```sh
sudo rm /usr/local/bin/allmyram
```

Run what Settings shows, then open a new Terminal window. Make sure that
copy is only yours to remove. A Mac runner keeps its own copy under
`~/Library/Application Support/allmyram/bin`, and a Mac sink under
`~/Library/Application Support/allmyram-sink/bin`; neither is affected.

## The owner key

Settings' Owner Key section (the window scrolls, so scroll to it) says where
the laptop's owner key is. [Set up the laptop](set-up-the-laptop.md) covers
first setup and what the key's prompt protects. The section reads:

- `The owner key is in Hoard`, with the fingerprint and `in this Mac's
  Secure Enclave`; then `macOS asks you to approve each signature` or
  `Nothing asks you to approve its signatures`, and whether a new key would
  (`A new owner key would ask too`, `would not ask either`, or `would ask
  you to approve each signature`, `would not ask you to approve its
  signatures`).
- `The owner key is lost`, with `Hoard has no key for` the fingerprint, and
  the same line about a new key.
- `Hoard can't use the owner key just now`, with `Hoard has a key file for`
  the fingerprint, `but could not use it:` and macOS's reason. macOS
  refuses the Secure Enclave's keys while the Mac is locked. Hoard keeps
  the file and offers no new key; close Settings and open it again to look
  again. If it stays so with the Mac unlocked, see [The owner key is
  lost](look-after-keys-and-machines.md#the-owner-key-is-lost).
- `The owner key is in another ssh-agent`, with `Its socket is` the path, or
  `The agent at $SSH_AUTH_SOCK`.

Three more lines say why this copy of Hoard can't set up the laptop or
replace the key:

- `Another copy of Hoard was running Hoard's agent when this one opened`,
  with `Only that copy can set up this laptop or replace the owner key. If
  it has quit, open this one again.` Only one Hoard serves the key at a
  time; quit the other, or use it.
- `Hoard could not serve the owner key`, with the agent's reason and `Hoard
  can't set up this laptop or replace the key until it is opened again.`
  The agent couldn't start. One reason is `something other than a socket is
  at the agent's socket path:` followed by the path: Hoard leaves a file it
  didn't make alone, so move or delete that file (`agent.sock` in Hoard's
  directory), then quit and open Hoard again. Another is a socket path
  over macOS's limit of 103 bytes, which the reason also names.
- `This copy of Hoard can't hold the owner key`, with `Only Hoard.app keeps
  the owner key, so it can't set up this laptop or replace the key`, for a
  Hoard with no agent of its own. A copy run from macOS's temporary
  location (opened from Downloads) shows it: move Hoard to Applications
  and open it from there, as in [Install](#install).

It offers:

- **Make a New Owner Key…**, for a key in Hoard whether it works or is
  lost. A working key has to be replaced to change whether it asks. A dialog
  names the key it replaces and the runners and sinks that will be dropped,
  and asks you to confirm with **Make New Key** (**Finish Setup** when the
  laptop already names a new key an earlier attempt left); Hoard then makes
  a key, or uses that one,
  runs `allmyram init --new-owner` and lists how to rejoin each runner and
  the sink. [The owner key is
  lost](look-after-keys-and-machines.md#the-owner-key-is-lost) has the
  steps.
- **Move to Hoard…**, for a key in another ssh-agent such as Secretive's.
  It does the same, so each runner and the sink must rejoin.

Hoard's files are in `~/Library/Application Support/Hoard/`: `owner-key`,
the key's handle, which works only on this Mac, `owner-key.new`, `agent.sock`
and `agent.lock`. Deleting `owner-key` loses the key, and there is no backup
to restore.

A command that needs the owner key starts Hoard when Hoard holds the key and
isn't running, so an `allmyram` command in a script or over ssh can open the
app on the Mac.

## Install the agent skill

Hoard releases after v0.1.4 have this section; with an older one, link the
skill from a checkout as
[`skills/README.md`](https://github.com/transpire-dev/allmyram/blob/main/skills/README.md)
shows.

Settings' Agent Skill section says whether the `using-allmyram` skill for
coding agents is installed, in `~/.claude/skills` for Claude Code and
`~/.agents/skills` for agents that read that directory. Choose Install Agent
Skill to install it from the `allmyram` inside Hoard. Hoard replaces only a
copy it wrote itself and nobody changed; when something else is there,
Settings shows an `mv` command that moves it aside to a free path. [Install the agent
skill](set-up-the-laptop.md#install-the-agent-skill) says more, and
`allmyram link-skill` does the same in Terminal.

## Upgrade

Hoard does not update itself. Download the new release's zip, and replace
`Hoard.app` in Applications. Quit Hoard first. The `allmyram` command
follows, as above, and Settings are kept. The agent skill is a copy, so it
does not follow: when the new release's skill differs and you have not
changed your copy, Settings says it is from another allmyram, and Install
Agent Skill replaces it.

## Uninstall

1. If you installed the agent skill, first ask the `allmyram` inside Hoard
   which copies are unchanged, while it is still there:

    ```sh
    /Applications/Hoard.app/Contents/Helpers/allmyram link-skill --check
    ```

    Move each path it says is installed, or a copy from another allmyram,
    to the Trash. Leave a path it calls a link or something else: that is
    yours, or a copy you changed. If the command does not run, leave them
    all.

2. Quit Hoard, and move `Hoard.app` from Applications to the Trash.
3. If you installed the command-line tool, `ls -l ~/.local/bin/allmyram`
   shows where it points. If that is
   `Contents/Helpers/allmyram` inside the `Hoard.app` you just trashed, the
   link now points nowhere; remove it with `rm ~/.local/bin/allmyram`. If
   it shows a file, or a link into another copy of Hoard, leave it.
4. To forget Hoard's Settings as well: `defaults delete org.allmyram.hoard`.

This leaves the laptop's set-up in `~/.config/allmyram`, which belongs to
the `allmyram` command, not to Hoard: its config, day key and certificates.
Your runners are untouched too. It also leaves
`~/Library/Application Support/Hoard/`, which holds the owner key if Hoard
made it. Deleting that directory loses the key. A laptop whose owner key
is in Hoard cannot renew its day key once Hoard is gone; to keep using it
without Hoard, set it up again with an ssh-agent's key, which means
`allmyram init --new-owner` and rejoining every runner and the sink.

## Report a problem

[Open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose).
Issues are public, and Hoard's window shows the names of your machines, so
check a screenshot before you add it. The form asks for versions: the line
at the foot of the Hoard tab gives Hoard's and its `allmyram serve`'s, and
can be selected and copied.

## Developing Hoard

`just app` builds the app for yourself, with this checkout's `allmyram`
inside it, and `just app-test` runs its unit
tests. `just app-e2e` drives the app with XCUITest, which takes over the
whole screen, so it runs the tests in a disposable allmyram macOS guest:
see [Run Hoard UI tests in the VM](add-a-mac-runner.md#run-hoard-ui-tests-in-the-vm).
CI runs them with `just app-e2e-local`, which runs them on the machine
itself and refuses unless that machine is a VM, as GitHub's macOS runners
are.
