# How to give a runner a GPU (beta)

`allmyram-warden install` accepts `--gpu auto|off` and stores it, but doesn't
set up GPUs yet, so you add the warden's GPU section by hand. Install the
runner first: [How to add a Linux runner](add-a-linux-runner.md).

## Before you start

The host needs an NVIDIA GPU, nvidia-container-toolkit's CDI spec
(`/etc/cdi/nvidia.yaml`), and a containerd CRI handler that runs `runsc`
with `nvproxy = "true"`. If the loaded driver is newer than the last entry
of `runsc nvproxy list-supported-drivers`, the handler's runsc config also
sets `nvproxy-driver-version` to that last entry. Use this handler, not
NVIDIA's own `nvidia` handler (see [`warden.json` GPU
section](../reference/linux-runner.md#wardenjson-gpu-section)).
Experiments [19](../experiments/19-gpu-jobs-bazzite.md) and
[20](../experiments/20-gpu-inference-bazzite.md) show this setup working.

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

Rerunning `allmyram-warden install` rewrites `warden.json` without the
section. Add it again afterwards.
