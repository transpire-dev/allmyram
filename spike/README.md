# spike

Throwaway scripts, configs, and one-off probes for the feasibility experiments that shape `allmyram`'s design (transport, gVisor/containerd sandboxing, cgroup limits, forced egress, macOS Lima VMs, Garden Linux images, GPU passthrough, scratch pads, and root overlays).

New experiments still land here whenever an open design question needs a small, isolated test on real hardware before building it into the product.

Nothing in this directory is part of the `allmyram` binaries or releases. It is kept alongside the dated write-ups so the measurements and design choices stay reproducible.

See the [spike experiments archive](../docs/experiments/index.md) (also published at [docs.allmyram.org/experiments](https://docs.allmyram.org/experiments/)) for what each script tested and what changed in the design.
