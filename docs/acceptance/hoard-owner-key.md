---
search:
  exclude: true
---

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
owner says so; check 9 decides whether it can be.

Every check but 3 needs someone at the Mac's screen, to answer macOS's
dialog or to look at Hoard. Check 6's step 4 and check 9 also need an ssh
session from another machine (Remote Login on).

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
   Expect the first dialog to read `Hoard is trying to approve the client
   key SHA256:....` and the second `Hoard is trying to renew allmyram's day
   key, good from ... until ....`; note the first's fingerprint. Expect the
   screen to show `This laptop is set up`, `Owner key` and
   `Client key` with their fingerprints, the client key the one the first
   dialog named, `Next, add a runner` with the
   invite steps, and a **Done** button. Choose Done and expect the runs.
4. `ls -ld "$HOME/Library/Application Support/Hoard"` and `ls -l` inside it.
   Expect the directory `drwx------` and `owner-key` `-rw-------`, with
   `agent.sock` and `agent.lock`; no `owner-key.new`.
   Then quit Hoard, `chmod 755 "$HOME/Library/Application Support/Hoard"`,
   open Hoard, and `ls -ld` again. Expect `drwx------`: Hoard makes its
   directory private at every launch.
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

## 9. The screen locked, from ssh

This check decides whether the owner's own laptop can be moved to Hoard: a
key that can't be used while the screen is locked fails commands run by
agents and scripts while the owner is away. With Hoard running and its key
set up, first note the key file:

```sh
shasum "$HOME/Library/Application Support/Hoard/owner-key"
```

1. Lock the screen (Control-Command-Q), then from another machine `ssh`
   in. Hoard's socket variable is set again in that shell.
2. `SSH_AUTH_SOCK="$HOARD" ssh-add -l`, recorded on its own: the listing and
   the renewal below are separate observations. Expect either the key listed, as in
   check 3, or `error fetching identities` (Hoard refuses a listing when its
   key won't load); never `The agent has no identities.` Record which: it
   tells whether the key's handle loads while the screen is locked, with
   only signing refused, or does not load at all.
3. `allmyram info`. Expect `agent: offers the owner key` or `agent: Hoard
   could not use the owner key just now; the Mac may be locked: unlock it
   and try again (Hoard's Settings says why)`, never that the key is lost.
   Record which.
4. First make sure no other allmyram command is running (`pgrep -fl allmyram`
   shows only Hoard's own `serve`), since one holding the day key would leave
   the renewal waiting before it reaches Hoard. Then `allmyram renew-day-key`,
   and wait up to two minutes. Record, without interpreting: whether the
   command had finished at two minutes; its exit status; and its last line of
   output, exactly. Do not conclude from a command still running that Hoard
   raised a dialog; step 5 says what to look for.
5. Unlock the screen at the Mac. Record whether a macOS dialog was on screen
   and, if so, which app it names and what it says; cancel it only if it names
   Hoard and the day-key renewal under test. If the renewal was still
   waiting, record what it prints now and its exit status.
6. Quit Hoard. Lock the screen again, and from the ssh session run
   `allmyram info`, which starts Hoard. Record what it prints.
7. Unlock the screen. Expect Hoard running, its Settings to show `The owner
   key is in Hoard`, and `shasum` of `owner-key` to match the one noted
   above: nothing replaced or lost. `allmyram info`: `agent: offers the
   owner key`.

Result:

## 10. Set up from a terminal while Hoard shows the setup screen

The terminal setup uses a throwaway key in a throwaway agent, then the
laptop's config is put back. Run the commands in bash or zsh, in one shell
window that stays open until the end, since the agent is stopped by a
`PID` variable that window holds. The window's own `SSH_AUTH_SOCK` is not
changed.

First check that nothing is left from an earlier attempt:

```sh
ls -d ~/.config/allmyram.check10 /tmp/check10.sock /tmp/check10-key /tmp/check10-key.pub 2>&1
```

Every line should say `No such file or directory`. If any of the four
exists, stop: inspect it by hand (`~/.config/allmyram.check10` may be the
real config of an earlier attempt) and clear it before going on. Also check
that `~/.config/allmyram` is the config you mean to keep. Then quit Hoard
and run the staging, which stops at the first failing step and prints
`staged` only when the throwaway agent holds the throwaway key:

```sh
mv ~/.config/allmyram ~/.config/allmyram.check10 &&
  PID=$(ssh-agent -a /tmp/check10.sock | sed -n 's/^SSH_AGENT_PID=\([0-9]*\);.*/\1/p') &&
  test -n "$PID" && test -S /tmp/check10.sock &&
  ssh-keygen -q -t ecdsa -b 256 -N '' -f /tmp/check10-key &&
  SSH_AUTH_SOCK=/tmp/check10.sock ssh-add /tmp/check10-key &&
  SSH_AUTH_SOCK=/tmp/check10.sock ssh-add -l &&
  echo "staged, agent pid $PID"
```

Do not go on without the `staged` line. If a step failed, look at what
state it left: put the config back with step 4's `if` and stop the agent if
one started (`kill "$PID"`, or `pgrep -f check10.sock`), then fix the cause.

1. Open Hoard and its window. Expect the setup screen.
2. In the same shell, `allmyram init --owner-key "$(ssh-keygen -lf
   /tmp/check10-key.pub | cut -d' ' -f2)" --agent-socket /tmp/check10.sock`.
   Expect `owner key:` with the throwaway key's fingerprint and `client
   key:` on the command line.
3. Click Hoard's window, so Hoard comes to the front. Expect the setup
   screen to give way to the runs within a few seconds, without quitting
   Hoard, and no `allmyram serve exited with status 1` among them.
   Settings' Owner Key shows `The owner key is in another ssh-agent` with
   `Its socket is /tmp/check10.sock`.
4. Put the laptop back. Quit Hoard, then in the same shell:

   ```sh
   kill "$PID"; rm -f /tmp/check10.sock
   rm -f /tmp/check10-key /tmp/check10-key.pub
   if [ -d ~/.config/allmyram.check10 ]; then
     rm -rf ~/.config/allmyram && mv ~/.config/allmyram.check10 ~/.config/allmyram
   fi
   ls -d ~/.config/allmyram ~/.config/allmyram.check10
   ```

   `kill` stops the throwaway agent. The `if`
   does nothing once `allmyram.check10` is gone, so the commands are safe to
   run again. The last line should list only `~/.config/allmyram` and say
   `No such file or directory` for `.check10`. If the shell was closed, find
   the agent with `pgrep -f check10.sock` and stop it with `kill` and that
   pid.

   Open Hoard and `allmyram info`: `agent: offers the owner key`, Hoard's.

Result:

## 11. A command stopped while the dialog is up

1. `allmyram renew-day-key`. When macOS's dialog appears, press Control-C
   in the terminal. Expect the command to end at once. Hoard calls off the
   signature of a command that hangs up, which is expected to take the
   dialog down; record whether it goes, and how soon.
2. `allmyram renew-day-key` again. Record whether one dialog shows or two
   stack, then answer it. Expect a new day key.

Result:

## 12. A replacement's dialog left unanswered for 5 minutes

First run `allmyram info` and keep what it prints (it shows the owner key,
client key, day key and client certificate ends, revocations, runners and
sinks), and `shasum` of Hoard's `owner-key`:

```sh
shasum "$HOME/Library/Application Support/Hoard/owner-key"
```

1. Settings, **Make a New Owner Key…**, confirm with **Make New Key**.
   Leave the first macOS dialog unanswered for over 5 minutes.
2. Expect the sheet to show `The owner key was not replaced` with `allmyram
   init did not finish within 5 minutes`, and **Cancel** and **Try Again**.
   Record whether the dialog is still up (Hoard ends `init`, whose hang-up
   is expected to take it down).
3. Choose **Try Again**. Expect a new dialog; cancel it. Expect the sheet
   to show the failure again with **Cancel**. Choose **Cancel**. Expect the
   sheet to close, `ls` of the Hoard directory with no `owner-key.new`, the
   same `shasum` of `owner-key`, and `allmyram info` to show `agent: offers
   the owner key` and the same owner key, client key, day key and client
   certificate end times, revocations, runners and sinks as before step 1
   (only the time left counts down). Compare them line by line.

Result:

## 13. Hoard quit while a signature waits

1. `allmyram renew-day-key`. While macOS's dialog is up, quit Hoard from
   its menu-bar item.
2. Expect the command to fail within a few seconds, with an error, and exit
   non-zero; record the error. Record whether the dialog goes.
3. Open Hoard. `allmyram info`: the day key is the one from before.

Result:

## 14. A second copy of Hoard

With Hoard running and the laptop set up with Hoard's key, note the Hoard
directory:

```sh
ls -l "$HOME/Library/Application Support/Hoard"
shasum "$HOME/Library/Application Support/Hoard"/owner-key*
```

1. `open -n /Applications/Hoard.app`, which starts a second Hoard beside
   the first. Open Settings in the second copy (from its own window or menu-bar
   item; record how you told the two apart). Expect
   the Owner Key section to show `Another copy of Hoard was running Hoard's
   agent when this one opened` with `Only that copy can set up this laptop
   or replace the owner key. If it has quit, open this one again.`, and no
   **Make a New Owner Key…** or **Move to Hoard…** button.
2. Run `ls -l` and `shasum` again. Expect the same output as noted: the
   second copy changed nothing.
3. Quit the first copy and run both commands once more. Expect `agent.sock`
   to be gone from the listing (a quit Hoard removes its socket), and the
   `owner-key` files and `shasum` output to match the baseline: the second
   copy neither settles a leftover candidate nor deletes anything.
   `SSH_AUTH_SOCK="$HOARD" ssh-add -l` now has no agent to answer; record
   what it prints.
4. Quit the second copy, then open Hoard again once, so a normal open starts
   a new process. Expect `SSH_AUTH_SOCK="$HOARD" ssh-add -l` to list the
   original owner key again.

Result:

## 15. Esc and Command-W on the replacement sheet

Try each key on its own: before each step, bring the sheet to the state
the step names, and afterwards leave nothing half done (if the sheet is
still up, cancel macOS's dialog if it is there and choose **Cancel**; if it
closed with the new key kept, choose **Make a New Owner Key…**, confirm,
cancel the dialog, and choose **Cancel** on the sheet).

1. Settings, **Make a New Owner Key…**, confirm with **Make New Key**.
   While the sheet shows `Setting this laptop up with the new owner key…`
   and macOS's dialog is up, click the Settings window and press Esc.
   Record what it does to the sheet, to the dialog and to Settings.
2. As step 1, pressing Command-W in place of Esc. Record what it does.
3. Start a replacement and cancel macOS's dialog. With the sheet showing
   `The owner key was not replaced`, press Esc. Record what it does.
4. As step 3, pressing Command-W in place of Esc. Record what it does.
5. Expect no `owner-key.new` in the Hoard directory.

Result:

## 16. A command with no terminal starts Hoard and renews once

While the day key is good, run a job on the runner of check 7 and note
its run ID (`allmyram run --detach --runner NAME ...` prints it alone). Then wait until
the day key has expired (`allmyram info` shows it ended), or run this a day
after the last renewal. Quit Hoard.

1. Run two commands at once, neither at a terminal, with that runner and
   run ID:

   ```sh
   (allmyram status --runner NAME RUN_ID </dev/null >/tmp/status1.json 2>/tmp/status1.err; echo "exit $?" >>/tmp/status1.err) &
   (allmyram status --runner NAME RUN_ID </dev/null >/tmp/status2.json 2>/tmp/status2.err; echo "exit $?" >>/tmp/status2.err) &
   ```

2. Expect Hoard to start and one macOS dialog, renewing the day key. The
   second command waits for the first's renewal, and asks for none of its
   own: expect no second dialog after you answer. Record each command's
   `.err` file, which ends with its exit status. Expect both `.json` files to
   hold the run's state as JSON, and `allmyram info` to show a day key
   with about 24 hours left.

Result:

## 17. Set Up with an `owner-key` that won't load

On a Mac with no `client.json`: quit Hoard, then move whatever config and
Hoard directory exist aside under names nothing uses, and stage a key file
that decodes but whose handle is not one this Mac's enclave made. Each move
happens only if its source exists, and the staging stops at the first
failing step.

```sh
H="$HOME/Library/Application Support/Hoard"
C="$HOME/.config/allmyram"
ls -d "$C.before17" "$H.before17" 2>&1   # both must say: No such file or directory
[ -e "$C" ] && echo "config existed" ; [ -e "$H" ] && echo "hoard dir existed"
```

Write down which of the two printed; they decide step 4's restore. Then:

```sh
{ [ ! -e "$C" ] || mv "$C" "$C.before17"; } &&
  { [ ! -e "$H" ] || mv "$H" "$H.before17"; } &&
  test ! -e "$H" &&
  mkdir -m 700 "$H" &&
  printf '{"prompts":true,"handle":"%s"}' "$(head -c 64 /dev/urandom | base64)" > "$H/owner-key" &&
  chmod 600 "$H/owner-key" &&
  shasum "$H/owner-key" &&
  echo staged
```

Go on only if it printed `staged`. If a step failed, your real directories
may still be in place: look at them and fix the cause before trying again,
because a failed `mv` of `$H` would let the write replace the real
`owner-key`.

1. Open Hoard. Expect the setup screen.
2. Choose **Set Up**. Expect it to fail and not to make a key: the screen
   shows `Setup did not finish` with a message that begins `Hoard could not
   make the owner key:` and the system's reason. Its wording is known to be
   imperfect; record what the screen says.
3. `shasum` of `owner-key` again. Expect the same output as before: the file
   is left alone, because it may hold a key the laptop trusts.
   `allmyram info`: record what it prints. No `client.json` should have
   been written.
4. The way out is to move `owner-key` aside (`mv` it to another name),
   quit and open Hoard, and choose Set Up again: expect a new key and
   `This laptop is set up`. Then quit Hoard and restore, one directory at a
   time, checking each with `ls` first. For a directory that existed (you
   wrote it down), remove the scratch one by hand and `mv` its `.before17`
   name back. For one that did not exist, there is no `.before17`: remove
   the scratch directory this check made, and leave nothing in its place.

Result:

## 18. Renew Day Key in Hoard

With the laptop set up with Hoard's key and Hoard running. Note the day
key's end from `allmyram info` first.

1. Hoard's window, Hoard tab. Expect **Renew Day Key** on the day key's
   row. Choose it. Expect the line `Waiting for the owner key to approve a
   new day key…` and the button dimmed, then macOS's dialog reading `Hoard is
   trying to renew allmyram's day key, good from ... until ...`. Answer it.
   Expect the line to go and, within a few seconds (Hoard starts its
   `allmyram serve` again), the day key's row to show an end about 24 hours
   from now. `allmyram info` shows the same end.
2. Choose **Renew Day Key** again, and Cancel the dialog. Expect `The day
   key was not renewed` under the rows, with the reason `allmyram
   renew-day-key` gave (record it), and the day key's row unchanged.
   `allmyram info` shows the end from step 1.
3. Wait for the next minute, so a new end shows as different, then choose
   it once more and answer. Expect the failure line to go and a new end.

Result:

Then the day key ended. This needs a sink that Hoard follows: the one from
check 7, or a disposable one joined now; with no sink nothing asks the sink,
and Hoard has nothing to lose. Wait until the day key has ended (`allmyram
info` shows it ended), or run this a day after the last renewal, with Hoard
running throughout.

4. A minute after `allmyram info` shows it ended, open Hoard's Runs tab.
   Expect exactly one line above the runs naming
   the ended day key, with **Renew Day Key** beside it, in one of two
   forms; record which appeared:
   - `Not live: the day key has ended`, saying when it ended, when the
     stream to the sink was lost to it;
   - `Without the sink's figures: the day key has ended.`, when the
     run list was stopped by it, whatever the stream did.

   If neither appears after that minute, wait up to five minutes more
   before recording a failure: the sink judges the day key by its own
   clock, which may be behind the laptop's by that much.

   A `Without the sink's figures` line with another reason can be left
   from a run list read before the day key ended; record it if so.
   Nothing in the window or the menu may mention a terminal, `allmyram
   renew-day-key` or a backtick, and in particular not the CLI's ``the day
   key has expired; run an allmyram command at a terminal to renew it (or
   run `allmyram renew-day-key`)``.
5. Hoard tab. With the first form in step 4, expect `Not live: the day key
   has ended` at the head, the day key's row ended with **Renew Day Key**,
   and the sink's row `could not be asked`; open the menu and expect the
   same head line with when it ended, and **Renew Day Key** under it. With
   the second form, expect **Renew Day Key** on the day key's row and in
   the menu, and record whether the line beside **Runners** says `Live` or
   `Not live`; it can change between the tabs.
6. Choose **Renew Day Key** in the menu and answer the dialog. Expect,
   within a few seconds, the Runs tab's day key line and any head line
   about the day key to go, the day key's row about 24 hours ahead, and the
   runs with the sink's figures again, live.

Result:

## Not covered

The wording of the dialog for a revocation and a sink record is tested
from the data to be signed, without the enclave; this page checks the day
key's and the approval's. A second client config (`--config`) that shares Hoard's
key and then needs `init --new-owner` after a replacement is not run here.
