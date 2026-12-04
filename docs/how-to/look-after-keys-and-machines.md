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

Touch ID asks twice, or three times if the day key needs renewing too. It
prints `replaced the client key and revoked the old one`, lists the runners
it reached after `reached: `, and names on stderr any it couldn't reach.
The new key works at once on every runner.

For any other client key, revoke it everywhere. `KEY` is a `.pub` file or a
quoted authorized-key line. A new revocation asks for Touch ID once, and
once more if the day key needs renewing. It prints `revoked SHA256:...` and reports the runners
as `rotate-client-key` does.

```sh
allmyram revoke KEY
```

Runners it can't reach get the revocation on the laptop's next connection;
run `revoke` again to retry them now.

## The owner key is lost

First check that it is. Run `allmyram info` and read the `agent:` line:

- `cannot be reached` means the agent isn't running, or `client.json` names
  the wrong socket. Start Secretive and check again.
- `does not offer the owner key` means the agent at the socket in
  `client.json` (`owner_agent_socket`, or `$SSH_AUTH_SOCK` when that is
  unset) doesn't hold it. List that agent's
  keys with `SSH_AUTH_SOCK=SOCKET ssh-add -l`. If the socket is not
  Secretive's, set `owner_agent_socket` to Secretive's and run `info`
  again. If it is Secretive's and the owner key isn't listed, the key is
  gone.

Adding or removing a fingerprint in System Settings makes a key in the
"current biometry" mode unusable for good. If you did that, and every
command that needs Touch ID now fails with `the ssh-agent would not sign`,
treat the key as lost too.

To start again with a new owner key:

1. Make a new key and copy its fingerprint, as in steps 1 and 2 of [How to
   set up the laptop](set-up-the-laptop.md#steps).
2. Replace the owner key. Pass `--agent-socket` again, since `init`
   rewrites `client.json` and forgets the socket you gave before.

    ```sh
    allmyram init --new-owner --agent-socket "$SECRETIVE" --owner-key SHA256:...
    ```

    Touch ID asks twice. Every runner and the sink are dropped, and `init`
    lists the ones you need to rejoin.

3. Rejoin each [Linux](add-a-linux-runner.md#rejoin-a-runner) and
   [Mac](add-a-mac-runner.md#rejoin-a-mac-runner) runner with `--join`,
   and [add the sink](collect-telemetry-with-a-sink.md) again. A join under
   a new owner key drops the revocations, the sink record and the telemetry
   kept under the old one.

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
