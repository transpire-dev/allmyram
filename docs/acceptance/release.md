---
search:
  exclude: true
---

# Release acceptance: v0.1.0 and v0.1.1

The first tagged release, `v0.1.0`, was cut with `just release v0.1.0` on
2026-12-05 from main at `db5ea3f`, then installed from its published
tarballs on the Mac mini and smaug by following the how-tos' upgrade steps.
onyx was offline then and was upgraded to v0.1.1 later the same day ([below](#onyx-upgrade-to-v011)).

## Cutting the release

`just release v0.1.0` passed its checks once CI was green on `db5ea3f`, and
pushed the tag to `github` and `origin`. The release workflow (run
47583815715) took 3 minutes, and every step passed: vet (host and
darwin/arm64), test, both builds, the check that each binary's version is
the tag, packaging, attestation and publishing. `allmyram v0.1.0` is the
Latest release; `vmimage-2150.15.0-4` no longer is.

Downloaded on Gavin's laptop with `gh release download v0.1.0`:

- `shasum -a 512 -c SHA512SUMS`: both tarballs `OK`.
- `gh attestation verify FILE --repo transpire-dev/allmyram`: both pass
  (exit 0). The certificate names `https://github.com/transpire-dev/allmyram`,
  `refs/tags/v0.1.0` and
  `.github/workflows/release.yml@refs/tags/v0.1.0`.
- The darwin binary unpacked by `tar` has no `com.apple.quarantine`
  attribute, and its `version` prints:

```
allmyram v0.1.0
commit db5ea3f53c7c102a48511a81d55b00abc4853781
go1.27.4
```

## Mac mini: upgrade from a release

The mini's `gh` was not signed in, so it took the curl path of
[Add a Mac runner](../how-to/add-a-mac-runner.md), steps 1 and 2, in a new
`~/allmyram-v0.1.0`: `curl -fL -O` of the tarball and `SHA512SUMS`, then
`shasum` (`OK`) and `tar`, with the checksum as the only check. The binary
ran unquarantined.

`allmyram-v0.1.0-darwin-arm64/allmyram install`, with no flags, stopped the
agent, said `limavm: VM is broken or out of date, recreating it`, passed the
egress self-check 17 seconds later (including `proxy to a Tailscale
address`: `CONNECT 100.100.100.100:22` → 403), and ended its summary with
`allmyram v0.1.0`. Afterwards:

- `~/Library/Application Support/allmyram/bin/allmyram version`:
  `allmyram v0.1.0`.
- `runner.log`: `INFO allmyram runner starting version=v0.1.0`.

## smaug: upgrade from a release

Steps 1 to 3 of [Add a Linux runner](../how-to/add-a-linux-runner.md) on
the laptop: download, `shasum` and `gh attestation verify` chained with
`tar`, then `scp` of both binaries to `smaug:allmyram-install/`. Gavin ran
the install, which needs his sudo password:

```
ssh -t smaug 'sudo ~/allmyram-install/allmyram-warden install'
```

(The quotes matter: unquoted, the laptop's shell expands `~` to the
laptop's home.) It restarted `allmyram-warden` and `allmyram-runner`,
passed the egress self-check, and its status section read:

```
allmyram v0.1.0
containerd 2.4.2, runc 1.6.0, gVisor release-20261116.0 (/var/lib/allmyram/bin/2c627f96dd4b)
egress self-check: passed
```

Afterwards `allmyram-warden version` and `allmyram version` on smaug both
print `v0.1.0` first, and the journal has `allmyram-warden starting
version=v0.1.0` and `allmyram runner starting version=v0.1.0`.

Heartbeats: the sink's newest metrics file on smaug,
`/var/lib/allmyram-sink/data/metrics-20261206T00.jsonl`, carries
`service.version` `v0.1.0`.

## A message the runner can't read

A probe client, v0.1.0 with one extra field (`acceptance_probe`) in the
submit request and built from a scratch worktree, so it reports
`v0.1.0+dirty`, ran a job against smaug:

```
allmyram: runner "smaug": submit: allmyram v0.1.0 can't read the request: json: unknown field "acceptance_probe"; this laptop runs allmyram v0.1.0+dirty, so upgrade whichever is older
```

## Findings

- **The sink on smaug still ran the old binary.** Its unit runs
  `/usr/local/bin/allmyram`, which the runner install replaced, but install
  restarted only the warden and the runner; `allmyram-sink` had been active
  since 2026-12-03. Fixed in v0.1.1 (below).
- **The Mac upgrade recreated the VM.** The how-to says the runner
  recreates the VM from the cached image; it did, after logging that the VM
  was "broken or out of date". It downloaded nothing and took 17 seconds.
- **`gh attestation verify` prints nothing when its output isn't a
  terminal;** only the exit status shows the result.
- **The host-canary self-check lines list every host address,** so on a
  host with many IPv6 addresses they run to several hundred characters.

## v0.1.1: the sink restarts with the runner

v0.1.1 (release run 47586746816, every step passed) makes each install
restart the other role's running unit when `/usr/local/bin/allmyram`
changed since it started. Downloaded and checked on the laptop as before
(`shasum` `OK`, `gh attestation verify` exit 0), copied to smaug, and
installed with the same command. Install printed:

```
allmyram-sink runs /usr/local/bin/allmyram too, which changed since it started: restarting it
restarted: allmyram-warden allmyram-runner allmyram-sink
```

All three units became active at 17:08:21 and logged `allmyram sink
starting version=v0.1.1`, `allmyram-warden starting version=v0.1.1` and
`allmyram runner starting version=v0.1.1`; the egress self-check passed at
17:08:30, and `allmyram version` on smaug prints `allmyram v0.1.1`.

## onyx: upgrade to v0.1.1

onyx (the Bazzite desktop), a joined runner with no sink, was back on the
tailnet later on 2026-12-05. The v0.1.1 binaries already checked on the
laptop were copied to `onyx:allmyram-install/`, and Gavin ran
`ssh -t onyx 'sudo ~/allmyram-install/allmyram-warden install'`. The egress
self-check passed, the status section read `allmyram v0.1.1` above the
containerd line, and `allmyram-warden version` and `allmyram version` on
onyx both print `v0.1.1` first. Every host now runs a release.
