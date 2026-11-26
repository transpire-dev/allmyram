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

If it is this laptop's key, replace it. The new key works at once on every
runner.

```sh
allmyram rotate-client-key
```

For any other client key, revoke it everywhere. `KEY` is a `.pub` file or a
quoted authorized-key line.

```sh
allmyram revoke KEY
```

Runners it can't reach get the revocation on the laptop's next connection;
run `revoke` again to retry them now.

## The owner key is lost

This includes a Secretive key that a change of fingerprints invalidated.

1. Make a new owner key.
2. Run `allmyram init --new-owner` with it. Every runner is dropped.
3. [Rejoin each runner](add-a-linux-runner.md#rejoin-a-runner) with `--join`,
   and [add the sink](collect-telemetry-with-a-sink.md) again. A join under
   a new owner key drops the revocations, the sink record and the telemetry
   kept under the old one.

## Stop using a runner

```sh
allmyram remove smaug
```

Nothing changes on the runner, which keeps admitting the laptop's key. To
retire the machine, [uninstall it](add-a-linux-runner.md#remove-a-runner).

## A certificate is refused because of the clocks

The laptop and a runner must agree on the time to within five minutes. When
they don't, the client says by how much, and the runner logs the refusal
with both times. To tell which clock is wrong, each side checks its own
against `pool.ntp.org`, run by the volunteers of the
[NTP Pool project](https://www.ntppool.org/):

- the runner when its kernel doesn't keep the clock in sync (as chrony or
  systemd-timesyncd do), every six hours or so, and whenever a refusal
  looks like clock trouble;
- the laptop only when it disagrees with a runner, at most once an hour.
  `allmyram info` shows its last result.

Fix the clock that is wrong. NTP only explains a refusal; the clocks' gap
decides it. To ask another NTP server, or never ask, set `ntp_server` in
`client.json` or `/etc/allmyram/runner.json`.

## Clients can't reach a runner after a relay region was retired

A runner keeps the tailcat relay (DERP) region it chose when it joined. If
Tailscale retires that region, delete
`/var/lib/allmyram/runner/state/tailcat-key.json` on the runner and
[rejoin it](add-a-linux-runner.md#rejoin-a-runner).
