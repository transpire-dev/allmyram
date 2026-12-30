---
search:
  exclude: true
---

## 41. The warden's address allow-list

**2026-12-29: the warden address allow-list this experiment was written for was not built:
previews connect from the runner to the pod, so the experiment gates nothing.**

**Result so far: the allow-list holds in the Mac VM image, and a denied TCP connect there times
out; onyx and smaug are not run yet.** In the Mac mini's VM (2026-12-29) a unit with the
allow-list reached the pod, and its TCP connects to the egress proxy and to the gateway timed
out where they connect without the list. A UDP datagram to each denied target failed with
`EPERM`. The probes need root, and neither onyx nor smaug gives the session `sudo` without a
password. The third host is not where the plan put it: the laptop's runner has no Linux VM,
only the Mac mini's does.

**The script prints `INCONCLUSIVE` for those denials: a denied TCP connect times out, and does
not fail with `EPERM`.** The plan accepts only `EPERM` or `EACCES` as a denial. In the kernel
source (v6.12 and v7.3), `tcp_connect` returns early only when sending the SYN gives
`ECONNREFUSED`; any other error, a filter's `EPERM` included, is dropped and the SYN is sent
again until the connect times out. A stand-in on smaug agreed: with an nftables drop rule in
place of systemd's filter, a TCP connect timed out and a UDP send failed with `EPERM`.

**Learning goal:** the [preview forward design](../superpowers/specs/2026-12-29-preview-forward-design.md)
gives `allmyram-warden` `AF_INET` so it can connect to a job's pod. Do `IPAddressDeny=any` and an
`IPAddressAllow=` list hold a unit to the pods' addresses, away from the egress proxy and the
LAN, on each kind of Linux host? Which errno does a denied connect give, for the warden's own
check to look for?

### Set-up

| Host | systemd | Kernel | cgroup | Root without a password |
|---|---|---|---|---|
| onyx (Bazzite) | 262 (262.2-1.fc45) | 7.3.6-ogc4.1.fc45 | v2 | no |
| smaug (Debian 13) | 257 (257.13-1~deb13u1) | 6.12.122+deb13 | v2 | no |
| Mac VM image (Garden Linux, on gavins-mac-mini) | 259 (259.11-1gl0+bp2150) | 6.18.63-cloud-arm64 | v2 | yes, inside the VM |

Both Linux hosts' systemd is built with `+BPF_FRAMEWORK`. Neither `allmyram-warden.service` nor
its slice, `allmyram.slice`, sets an address list today.

`spike/41-warden-address-allow/run.sh` makes a transient unit per probe with
`RestrictAddressFamilies=AF_UNIX AF_NETLINK AF_INET`, `IPAddressDeny=any` and
`IPAddressAllow=10.78.0.10/31 10.78.0.12/30 10.78.0.16/28 10.78.0.32/27 10.78.0.64/26
10.78.0.128/25`. Those six ranges are exactly 10.78.0.10 to 10.78.0.255 (computed). It tries the
proxy (10.78.0.1:3128), the default gateway, and a pod, each first without the allow-list. For
each denied target it also sends a UDP datagram, as evidence and not as a verdict.

### What the man page says (read, not measured)

`systemd.resource-control(5)` says the same on onyx and smaug:

- `IPAddressAllow=` wins: access is granted if the address matches it, otherwise denied if it
  matches `IPAddressDeny=`, otherwise granted.
- Lists on parent slices are combined with the unit's.
- Both directions are filtered: outgoing by destination, incoming by source.
- Where the kernel lacks eBPF control group support the settings "will have no effect". The
  page does not say that the unit then fails, so the warden has to check for itself.

### What was measured without root

As an ordinary user on each host, with a job running `python3 -m http.server 8000`:

| Target | onyx | smaug |
|---|---|---|
| Proxy, 10.78.0.1:3128 | connected | connected |
| Gateway, ports 53 and 80 | connected | connected |
| Pod, port 8000 | connected (10.78.0.222) | connected (10.78.0.178) |

So every target is reachable without the allow-list, as the probes need. The pod was found by
trying port 8000 on each address from 10.78.0.10 up. `ip neigh show dev allmyram-e0`, read just
before each job was submitted, was empty on smaug and listed another address on onyx. The script
does the same scan when `POD_IP` is not set.

The stand-in ran on smaug in a throwaway user and network namespace (`unshare -Urn`), with an
nftables output chain whose policy is `drop`, against 127.0.0.1:9:

| Protocol | Result |
|---|---|
| TCP connect | timed out after the probe's 5 s |
| UDP send | `EPERM` |

It shows how the kernel treats a dropped SYN. It does not exercise systemd's eBPF filter.

The script's verdicts were checked on smaug with a stub in place of `systemd-run`. That tests
the script and says nothing about the allow-list.

### What was measured with root: the Mac VM

Run on 2026-12-29 inside the Lima VM on gavins-mac-mini, as root through `limactl shell`, with
one job serving port 8000. The script's output, whole:

```text
note host: systemd 259 (259.11-1gl0+bp2150); kernel 6.18.63-cloud-arm64; cgroup cgroup2fs
INCONCLUSIVE denied proxy 10.78.0.1:3128: timeout-after-5s
note udp to proxy 10.78.0.1:3128: without the allow-list sent, with it EPERM
INCONCLUSIVE denied gateway 192.168.5.2:53: timeout-after-5s
note udp to gateway 192.168.5.2:53: without the allow-list sent, with it EPERM
ok allowed pod 10.78.0.12:8000: connected
```

Exit status 1, because a timeout is not one of the script's `ok` verdicts. The script reaches
each denied target without the allow-list before it tries with it, so the timeouts are the
filter's doing. The job was cancelled afterwards and nothing in the VM was changed.

### Still to run

onyx and smaug.

Per host: start the job, run the script as root, cancel the job. `--help` has the job's command.

### Decisions

| Question | Seen | Changes |
|---|---|---|
| Does the allow-list hold? | Yes in the Mac VM: the pod connected, the proxy and the gateway did not. Not run on onyx or smaug | The warden's unit change can go ahead for the VM image; the Linux hosts still wait |
| Which errno does a denied TCP connect give? | None in the Mac VM: it timed out after the probe's 5 s. A UDP send to the same address gave `EPERM` | A check that accepts only `EPERM` or `EACCES` from a TCP connect would refuse previews there. The warden's check needs the UDP send as its evidence |

### Not established

- Anything about systemd's own filter on onyx or smaug.
- Whether a denied TCP connect in the Mac VM ever fails sooner than a timeout: one run, with a
  5 s probe.
