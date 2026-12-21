# Owner key in Hoard acceptance: setting the laptop up from Hoard alone

**Status: not yet run.** Everything below is the plan for the first trial
of the owner key in Hoard. Nothing on this page has happened yet; the
Result lines are empty until it has. The tests (Go, and the app's Swift
tests with software keys) have checked the agent's protocol, the CLI's
choices and the Owner Key model, but not the Secure Enclave key under a
signed build, nor macOS's own dialog, which is why this page exists. The
design is [the owner key in Hoard
design](../superpowers/specs/2026-12-21-hoard-owner-key-design.md); the
steps a user follows are in [How to set up the
laptop](../how-to/set-up-the-laptop.md).

Run it on the Mac mini, never on the laptop that holds the real owner key
or the laptop's own runner. The laptop is moved to Hoard's key only when its
owner says so.

| | |
|---|---|
| Build under test | |
| Hoard (version, signed or not) | |
| Mac and macOS version | |
| Date | |

The checks are in order: each leaves the Mac set up for the next. Check 2
needs a Mac with no `client.json`, no Hoard directory and no other agent
running. Before it, quit Hoard (moving `agent.sock` and `agent.lock` from
under a running Hoard leaves its agent dead) and quit Secretive (check 1
needed it), then move both aside:

```sh
mv ~/.config/allmyram ~/.config/allmyram.before
mv ~/Library/Application\ Support/Hoard ~/Library/Application\ Support/Hoard.before
```

The build under test must have Hoard's production owner-key wiring: the Set
Up screen and Settings' Owner Key section. Record the commit.

`allmyram` in the commands below is the copy inside Hoard, so use its full
path to be sure which build runs, `/Applications/Hoard.app/Contents/Helpers/allmyram`
(Settings' Install Command-Line Tool links it at `~/.local/bin/allmyram`,
which is on the `PATH` only if you put it there, and an older `allmyram`
earlier on the `PATH` would run instead). Joins on a runner or sink use that
host's own release binary.

Hoard's socket, in the commands below:

```sh
HOARD="$HOME/Library/Application Support/Hoard/agent.sock"
```

(In fish: `set HOARD "$HOME/Library/Application Support/Hoard/agent.sock"`.)

## 1. A laptop set up with Secretive still works untouched

Run this first, on a Mac set up before this build with a Secretive key (the
mini, after an `allmyram init --agent-socket ... --owner-key ...`), with
this build of Hoard installed over it and the old `client.json` in place.

1. `allmyram info`. Expect `agent: offers the owner key` and the same owner
   key as before; nothing was changed by installing Hoard.
2. `allmyram renew-day-key`. Expect Secretive's prompt, not macOS's dialog
   from Hoard, and a new day key end on the command line.
3. Open Hoard, then Settings from its menu-bar item (the window scrolls;
   scroll to Owner Key). Expect the section to say `The owner key is in
   another ssh-agent` with `Its socket is` Secretive's socket, and a **Move
   to Hoard…** button. The window shows the runs, not
   the setup screen. Do not choose Move to Hoard… yet.
4. Quit Hoard if it is running, then `allmyram renew-day-key` again.
   Expect it to work as in step 2 and Hoard not to start.

Result:

Then, if this Mac is to continue to the other checks, choose **Move to
Hoard…**: expect a dialog that begins `Hoard will make a new owner key in
this Mac's Secure Enclave and set this laptop up with it, in place of the
key SHA256:... in the other ssh-agent.` and names every joined runner and
sink; confirm with **Move to Hoard**; expect two macOS prompts, then a
sheet that says `Hoard holds the new owner key` with the rejoin steps, and
**Done**. Or leave the Mac as it is and run the other checks on another one.

Result:

## 2. A new laptop set up from Hoard alone

On a Mac with no `client.json` and no Hoard directory (see above), with
Hoard in Applications and no other tool installed or running.

1. Open Hoard. Expect the window to show `Set up this laptop`, with the
   paragraph `Hoard keeps allmyram's owner key in this Mac's Secure Enclave.
   The key never leaves this Mac. macOS asks for your password, Touch ID or
   Apple Watch each time it signs.`, a **Set Up** button, and under it
   `Already keep an owner key in an ssh-agent?` followed by a line telling
   you to run `allmyram init --owner-key …` in a terminal instead.
2. Choose **Set Up**. Expect the line `Setting this laptop up with the owner
   key…` while it works. Cancel the first macOS prompt. Expect `Setup did
   not finish` with the error text, and the button to read **Try Again**.
3. Choose **Try Again** and answer both prompts with the account password.
   Expect the screen to show `This laptop is set up`, `Owner key` and
   `Client key` with their fingerprints, `Next, add a runner` with the
   invite steps, and a **Done** button. Choose Done and expect the runs.
4. `ls -ld "$HOME/Library/Application Support/Hoard"` and `ls -l` inside it.
   Expect the directory `drwx------` and `owner-key` `-rw-------`, with
   `agent.sock` and `agent.lock`; no `owner-key.new`.
5. `allmyram info`. Expect `agent: offers the owner key`, `client key:
   SHA256:... (approval valid, not revoked)`, a day key with about 24 hours
   left, and the owner key the same as the screen showed.
6. `grep owner_agent_socket ~/.config/allmyram/client.json`. Expect Hoard's
   socket.

Result:

## 3. `ssh-add -l` against Hoard's socket

```sh
SSH_AUTH_SOCK="$HOARD" ssh-add -l
```

Expect exactly one line: 256 bits, the owner key's fingerprint as `allmyram
info` shows it, and `(ECDSA)`. No prompt appears: listing does not sign.

Then `SSH_AUTH_SOCK="$HOARD" ssh-add -D`. Expect it to fail, and `ssh-add -l`
to list the key still: the agent adds, removes and locks nothing.

Result:

## 4. A renewal answered with the password alone

On the Mac mini, which has no Touch ID sensor, so the password is the only
way to answer. This is the same path a closed lid with an external keyboard
takes.

1. `allmyram renew-day-key`, with Hoard running and its owner logged in.
2. Expect macOS's dialog to read `Hoard is trying to renew allmyram's day
   key, good from 2026-12-21 22:00 until 2026-12-22 22:05.` (an example;
   the times are local time, 24 hours and a few minutes apart), with a password field
   and a Cancel button. Type the account password.
3. Expect the command to print the new day key's end, and `allmyram info`
   to show a day key with about 24 hours left.

Result:

The closed-lid case itself is checked on the owner's own MacBook, when the
owner moves it to Hoard. With the lid closed and an external display,
keyboard and power attached, run `allmyram renew-day-key` from a terminal
on the display. Expect the same dialog, answered by typing the password on
the external keyboard, and a new day key.

Result:

## 5. A cancelled prompt

1. `allmyram renew-day-key`, and choose Cancel on the dialog.
2. Expect the command to fail with an error, such as `the ssh-agent would
   not sign`, and exit non-zero.
3. `allmyram info`. Expect the day key to be the one from before, and
   everything else unchanged.
4. Run `allmyram renew-day-key` again and answer. Expect it to work.

Result:

## 6. Hoard quit, then a command starts it

1. Quit Hoard from its menu. `SSH_AUTH_SOCK="$HOARD" ssh-add -l` now fails
   to connect.
2. `allmyram renew-day-key`. Expect Hoard to start (its menu bar item
   appears), then the dialog of check 4, and the command to finish as
   there.
3. Quit Hoard again, and `allmyram info`. Expect `info` to start Hoard too,
   since it asks the agent whether it holds the owner key, and to print
   `agent: offers the owner key`. Quit Hoard once more.
4. With nobody logged in at the screen (log out at the Mac, then ssh in
   from another machine), `allmyram renew-day-key`. Expect it to fail with
   `allmyram renew-day-key: ` and a message that begins `Hoard holds the
   owner key and isn't running; open Hoard and try again` when Hoard's
   launch itself failed (the launch error follows), or `Hoard was opened,
   but its ssh-agent did not answer` when the launch worked and Hoard never
   came up, and no Hoard window. Record which. This variant needs Remote
   Login turned on, to ssh in with nobody at the screen. Log back in at the
   Mac before the next check, which needs the desktop.

Result:

## 7. Make a New Owner Key with a runner joined, then rejoin it

First join a disposable runner to this laptop, and a disposable sink if you
test the sink path: joining a host to this laptop's owner key replaces the
trust it had, and deletes the telemetry a runner has buffered. Use [Add a
Linux runner](../how-to/add-a-linux-runner.md) or [Add a Mac
runner](../how-to/add-a-mac-runner.md), and for the sink [Collect telemetry
with a sink](../how-to/collect-telemetry-with-a-sink.md).
`allmyram info` then lists it.

1. Hoard's Settings, Owner Key. Expect `The owner key is in Hoard`, the
   fingerprint with `in this Mac's Secure Enclave`, `macOS asks you to
   approve each signature`, `A new owner key would ask too`, and **Make a
   New Owner Key…**.
2. Choose it. Expect a dialog that says `Hoard will make a new owner key and
   set this laptop up with it, in place of the owner key SHA256:....
   This laptop will drop the runner NAME` (and `, and the sink NAME`, if
   any) `; rejoin each one afterwards.` Dismiss it with its Cancel, and
   `allmyram info`. Expect nothing changed and `ls` of the Hoard directory
   with no `owner-key.new`.
3. Choose it again and confirm with **Make New Key**. A sheet shows `Setting
   this laptop up with the new owner key…`. Answer both macOS prompts.
   Expect `Hoard holds the new owner key`, `Owner key` and `Client key`
   with the new fingerprints, a **Done** button, and one rejoin step for
   the runner (and the sink): run `allmyram invite` here, paste the invite
   into `sudo allmyram-warden install --name NAME --join` on a Linux runner
   (`allmyram install --name NAME --join` on a Mac); for the sink,
   `allmyram invite --sink` and `sudo allmyram-warden install --role sink
   --name NAME --join` (`allmyram install --role sink --name NAME --join` on
   a Mac).
4. `allmyram info`. Expect the new owner key, no runners, and
   `agent: offers the owner key`. `ls` shows `owner-key` and no
   `owner-key.new`.
5. Rejoin the runner as the step says. Expect `NAME joined`, and `allmyram
   run --runner NAME ...` to work. Rejoin the sink too, if there was one,
   with its own invite: compare the fingerprints, approve the invite and
   then the sink-record signature. If you cancel the signature, the join
   still counts: the command prints `sink NAME joined`, then an error that
   the sink is recorded on the laptop but making it the runners' sink
   failed, and exits 1. In that case run `allmyram invite --sink` again,
   rejoin the sink and approve the signature before the next part. Then
   show telemetry reaching the sink after the rejoin, by
   running a job on the runner and seeing its output in the sink's data
   (`allmyram hoard` reads the sink only with DuckDB set up, see [Collect
   telemetry with a sink](../how-to/collect-telemetry-with-a-sink.md); a
   runner shown `up` by `hoard` may only have a recent heartbeat).
6. Optional: the question asked again from the sheet. Repeat step 3 with
   a second disposable runner ready to join, and cancel the first macOS
   prompt: the sheet shows `The owner key was not replaced` with the error,
   **Cancel** and **Try Again**. Before Try Again, join that second runner
   to this laptop from a terminal (`allmyram invite`, answered with the old
   owner key, which the laptop still trusts). Choose Try Again: expect
   `This laptop's runners, sinks or owner key have changed since you
   confirmed. Try Again to see what it would drop now.` and nothing run.
   Choose Try Again once more: expect the dialog again, now naming the new
   runner too. Confirm, and continue as in step 3. That drops both runners
   and any sink again: choose Done and repeat step 5 for each of them
   before check 8.

Result:

## 8. `owner-key` deleted, then recovery

1. Quit Hoard, then `rm "$HOME/Library/Application Support/Hoard/owner-key"`,
   and open Hoard.
2. Expect Settings to show `The owner key is lost` with `Hoard has no key
   for SHA256:....` and **Make a New Owner Key…**; the window still shows
   the runs, not the setup screen.
3. `allmyram info`. Expect `agent: Hoard does not offer the owner key: it
   is lost (make a new one in Hoard's Settings)`.
4. `allmyram renew-day-key`. Expect it to fail with the owner key missing
   from the agent, and `If it is lost, make a new owner key in Hoard's
   Settings, then rejoin each runner`.
5. Make a New Owner Key as in check 7, step 3, and rejoin as step 5. Expect
   `allmyram info` to say `agent: offers the owner key`.

Result:

## Not covered

The wording of the dialog for an approval, a revocation and a sink record
is tested from the data to be signed, without the enclave; this page checks
only the day key's. A second client config (`--config`) that shares Hoard's
key and then needs `init --new-owner` after a replacement is not run here.
