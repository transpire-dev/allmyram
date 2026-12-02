# How to give a runner a GPU (beta)

GPU jobs are unavailable on runners installed with `allmyram-warden install`.
The warden talks only to allmyram's own containerd, whose config install
renders with two handlers, `runc` and `runsc`, and writes again on every
rerun. GPU jobs need a third handler running `runsc` with nvproxy, and
install will add it to the rendered config once GPU support (plan 2 of the
[Linux installer design](../superpowers/specs/2026-12-01-linux-installer-design.md))
lands. Until then a runner refuses `allmyram run --gpu` with `this runner
has no GPU`.

A handler added to `/etc/allmyram/containerd/config.toml` by hand is removed
by the next install, and so is a `gpu` section added to
`/etc/allmyram/warden.json`. `allmyram-warden install` accepts
`--gpu auto|off` and stores it for GPU support to act on; today it changes
nothing else.

## What the host will need

These stay true when GPU support lands:

- An NVIDIA GPU with its driver loaded (`cat /sys/module/nvidia/version`
  prints the driver version).
- nvidia-container-toolkit's CDI spec for the GPU (`/etc/cdi/nvidia.yaml`).
- A driver gVisor's nvproxy supports. `runsc nvproxy list-supported-drivers`
  lists them; a driver newer than its last entry runs with
  `nvproxy-driver-version` set to that entry.
- After a driver update (Bazzite updates drivers with its image), the
  handler has to be checked again with the new driver before GPU jobs run.

Experiments [19](../experiments/19-gpu-jobs-bazzite.md) and
[20](../experiments/20-gpu-inference-bazzite.md) show GPU jobs working on
Bazzite with a hand-made handler on the host's own containerd, before
allmyram had a containerd of its own.
