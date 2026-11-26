# How to give a runner a GPU (beta)

GPU jobs are beta, and `install.sh` doesn't set them up: the only GPU host
so far is the Bazzite desktop, which it can't install on, and the GPU half
of the install step waits for the single-binary installer (kata 0d5n).
Until then, the warden's GPU section is written by hand.

## Before you start

The host needs an NVIDIA GPU, nvidia-container-toolkit's CDI spec
(`/etc/cdi/nvidia.yaml`), and a containerd CRI handler that runs `runsc`
with `nvproxy = "true"`. If the loaded driver is newer than the last entry
of `runsc nvproxy list-supported-drivers`, the handler's runsc config also
sets `nvproxy-driver-version` to that last entry. NVIDIA's own `nvidia`
handler won't do: it runs runc, and the warden refuses any GPU handler that
isn't gVisor's. Experiments 19 and 20 in
the [spike experiments](../experiments/index.md) show this setup working.

## Steps

1. Check the handler with a CUDA sample before giving it to the warden. A
   GPU sandbox that dies at boot leaves a shim behind.
2. Read the loaded driver: `cat /sys/module/nvidia/version`.
3. Add a `gpu` section to `/etc/allmyram/warden.json`:

    ```json
    "gpu": {
      "runtime_handler": "runsc-gpu-pinned",
      "cdi_device": "nvidia.com/gpu=all",
      "driver": "620.70.06"
    }
    ```

4. Restart the warden: `sudo systemctl restart allmyram-warden`.

Jobs now ask for the GPU with `allmyram run --gpu`.

## After a driver update

The warden refuses GPU jobs while the loaded driver isn't the one in
`driver`. Check the handler again with the new driver, then change
`driver`.

Rerunning `install.sh` rewrites `warden.json` without the section. Add it
again afterwards.
