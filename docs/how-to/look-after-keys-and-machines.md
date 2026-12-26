# How to look after keys and machines

Most of this happens by itself. This page covers what doesn't.
`allmyram info` shows the state of every key, certificate, runner and sink.

## A runner's certificate expired

A host certificate lasts 30 days and renews whenever the laptop connects
with under 10 days left. After a long absence, run:

```sh
allmyram renew smaug
```

## A client key may have leaked

If it is this laptop's key, replace it. Do the same when `allmyram info`
shows the client key as `REVOKED`.

```sh
allmyram rotate-client-key
```

The owner key asks you to approve twice, or three times if the day key
needs renewing too. It
prints `replaced the client key and revoked the old one`, lists the runners
it reached after `reached: `, and names on stderr any it couldn't reach.
The new key works at once on every runner.

For any other client key, revoke it everywhere. `KEY` is a `.pub` file or a
quoted authorized-key line. A new revocation asks for your approval once, and
once more if the day key needs renewing. It prints `revoked SHA256:...` and reports the runners
as `rotate-client-key` does.

```sh
allmyram revoke KEY
```

Runners it can't reach get the revocation on the laptop's next connection;
run `revoke` again to retry them now.

## The owner key is lost

First check that it is. Run `allmyram info` and read the `agent:` line:

- `Hoard isn't running` means Hoard holds the owner key and couldn't be
  started, as in an ssh session with nobody logged in at the screen. Open
  Hoard and check again. If it says `Hoard isn't running, and starting it
  failed:` the cause follows.
- `Hoard does not offer the owner key: it is lost` means Hoard is running
  and has no key for the one this laptop trusts. Hoard's Settings shows the
  Owner Key section as lost. The key works only on the Mac that made it, so
  a restore onto another Mac, Migration Assistant, or deleting
  `~/Library/Application Support/Hoard/owner-key` loses it, and nothing can
  bring it back.
- `Hoard was opened, but its ssh-agent did not answer` means the launch of
  Hoard worked but its agent did not answer within 10 seconds. Hoard's
  Settings says why when its agent could not start; nobody logged in at the
  screen has the same effect. Quit Hoard, open it again and check again.
- `Hoard could not use the owner key just now; the Mac may be locked` means
  Hoard has the owner key's file but macOS would not let it use the key.
  Hoard keeps the file. Unlock the Mac and check again. Hoard's Settings
  shows the Owner Key section as `Hoard can't use the owner key just now`,
  with the reason, and offers no new key while it does. If it stays so
  with the Mac unlocked, the file may have been restored from another Mac,
  where it never works, and the key is lost. First fix any problem the
  reason names, such as a file's permissions, and check again. Only for a
  file you know came from another Mac, move it, `owner-key` and
  `owner-key.new` if both came from there, out of
  `~/Library/Application Support/Hoard/`, keeping a copy. Leave a
  `owner-key.new` made on this Mac, so Hoard can finish an interrupted
  replacement. Then quit Hoard, open it again and run `allmyram info`. If
  the `owner-key.new` left is the key the laptop trusts and Hoard can load
  it, Hoard makes it the owner key, and Settings shows `The owner key is in
  Hoard`: nothing is lost. If Settings says `Hoard can't use the owner key
  just now`, keep `owner-key.new`, fix the reason it gives, and open Hoard
  again. Only when Settings shows `The owner key is lost` is a new key the
  way on. Settings offers **Make a New Owner Key…** in both cases, so the
  button alone says nothing about the key being lost.
- `Hoard did not answer at ...` means Hoard is running but stuck. Quit
  Hoard, open it again and retry; the line says so too. It can follow
  `cannot be reached:`, as in `agent: cannot be reached: Hoard did not
  answer at ...`.
- `cannot be reached: ` followed by anything else means a key in another
  ssh-agent: the agent isn't running, or `client.json` names the wrong
  socket. Read the reason after `cannot be reached:`: start the agent, or
  correct `owner_agent_socket` in `client.json` if it names the wrong path.
  `SSH_AUTH_SOCK` is used only when `owner_agent_socket` is unset; when no
  socket is set at all, set one of them. Then check again.
- `does not offer the owner key (if it is lost, run ...` means the agent at
  the socket in `client.json` (`owner_agent_socket`, or `$SSH_AUTH_SOCK` when
  that is unset) doesn't hold it. (Hoard's own lost-key line is the one
  above, which begins `Hoard does not offer`.) List that agent's keys with
  `SSH_AUTH_SOCK=SOCKET ssh-add -l`. If the socket is not the agent that
  holds the key, set `owner_agent_socket` to the right one and run `info`
  again. If it is, and the owner key isn't listed, the key is gone.

If a command that needs the owner key fails and the Mac's screen is locked,
unlock the Mac and try again: the owner key in Hoard is expected to be
unusable while the Mac is locked, whatever the prompt setting. When Hoard
can't load the key at all, the command says `Hoard could not use the owner
key just now; the Mac may be locked: unlock it and try again`.

A key whose agent has an unlock mode that a change on this Mac ends for good
(Secretive's "current biometry" mode after you add or remove a fingerprint
in System Settings) is lost too: if every command that needs it now fails
with `the ssh-agent would not sign`, treat it as lost.

To start again with a new owner key, in Hoard:

1. Open Hoard's Settings from its menu-bar item, and scroll to the Owner Key
   section. Choose **Make a New Owner
   Key…**, which is there whether the key in Hoard works or is lost, since a
   working key has to be replaced to change whether it asks. For a laptop
   whose key is in another ssh-agent the button is **Move to Hoard…**, which
   does the same.
2. A dialog names the key it replaces and each runner and sink that will be
   dropped. Confirm with **Make New Key** (**Move to Hoard** for another
   agent's key); the dialog's own Cancel stops. Hoard makes a key and runs
   `allmyram init --new-owner` in a sheet. The new key asks you to approve
   twice during this. If `init` fails, the sheet shows the error with **Try
   Again**, and **Cancel** while Hoard can verify that the laptop does not
   yet name the new key; otherwise the sheet offers **Close**, which
   dismisses it and leaves the new key as it is, and Try Again, which
   retries once the reported problem is resolved. Cancel says why when it
   keeps the key. If a runner or sink joined, or the owner key changed,
   since you confirmed, Try Again runs nothing and says `This laptop's runners, sinks or owner key have
   changed since you confirmed`; Try Again once more shows the question with
   what it would drop now. When it succeeds the sheet says `Hoard holds the
   new owner key` and lists the rejoin steps; choose **Done**.
3. Rejoin what Hoard lists. Each runner needs `allmyram invite` on the
   laptop and the invite pasted into `sudo allmyram-warden install --name
   NAME --join` on a [Linux](add-a-linux-runner.md#rejoin-a-runner) runner
   or `allmyram install --name NAME --join` on a
   [Mac](add-a-mac-runner.md#rejoin-a-mac-runner) runner, and [add the
   sink](collect-telemetry-with-a-sink.md) again. A join under a new owner
   key drops the revocations, the sink record and the telemetry kept under
   the old one.

A second client config (`--config`) set up from Hoard's key is not updated
when Hoard replaces it, and can no longer renew: run `allmyram init
--config PATH --new-owner` for it.

With a key in another agent, or with no Hoard, make the new key in that
agent and copy its fingerprint, as in [Using another
ssh-agent](set-up-the-laptop.md#using-another-ssh-agent), then replace the
owner key. Pass `--agent-socket` again, since `init` rewrites `client.json`
and forgets the socket you gave before. `$SECRETIVE` is Secretive's socket
as defined in [Using another
ssh-agent](set-up-the-laptop.md#using-another-ssh-agent); for another agent,
use its socket:

```sh
allmyram init --new-owner --agent-socket "$SECRETIVE" --owner-key SHA256:...
```

The agent asks you to approve twice. Every runner and the sink are dropped,
and `init` lists the ones you need to rejoin, which you do as in step 3.

## You no longer want a runner

```sh
allmyram remove smaug
```

Nothing changes on the runner, which keeps admitting the laptop's key. To
retire the machine, uninstall it there ([Linux](add-a-linux-runner.md#remove-a-runner),
[Mac](add-a-mac-runner.md#remove-a-mac-runner)).

## A certificate is refused because of the clocks

1. Read the gap the client reports, and the runner's log line with both
   times (the journal on Linux, `runner.log` on a Mac).
2. Find the wrong clock: `allmyram info` shows the laptop's last NTP check,
   and the runner's log shows its own.
3. Fix that clock, for instance by enabling chrony or systemd-timesyncd on
   the runner.

If you want another NTP server, or none, set `ntp_server` in `client.json`
or the runner's `runner.json`. [Certificates and
clocks](../reference/cli.md#certificates-and-clocks) has the rules.

## Clients can't reach a runner after a relay region was retired

A runner keeps the tailcat relay (DERP) region it chose when it joined. If
Tailscale retires that region, delete the runner's `tailcat-key.json` and
rejoin it:

- on Linux, `/var/lib/allmyram/runner/state/tailcat-key.json`, then
  [rejoin](add-a-linux-runner.md#rejoin-a-runner);
- on a Mac, `~/Library/Application Support/allmyram/tailcat-key.json`, then
  [rejoin](add-a-mac-runner.md#rejoin-a-mac-runner).
