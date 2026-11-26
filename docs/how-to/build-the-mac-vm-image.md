# How to build the Mac VM image

Rebuild the image after changing `deploy/vmimage/feature/` or anything
`build.sh` stages into it: `deploy/linux`'s units, `egress.nft`, the CNI
conflist, or gVisor. Both steps run on an Apple-silicon Mac as you, never as
root. [Mac VM image](../reference/mac-vm-image.md) describes what the image
holds.

## Steps

1. Bump `IMAGE_REVISION` in `deploy/vmimage/build.sh`. The runner pins the
   image by name and sha512, so every change needs a new revision.

2. Build it:

    ```sh
    just vm-image
    ```

    The image and its sums land in `dist/vmimage/`. `build.sh --help`
    lists every output.

3. Boot it in a scratch VM and check it:

    ```sh
    just vm-image-check
    ```

    The check also measures the VM's idle footprint. A change must not
    raise it above the bar in
    [Mac VM image](../reference/mac-vm-image.md#idle-footprint); boot a few
    times, since footprints vary by about 20 MB between boots.

4. Copy it into an installed runner's cache, which also prints its sha512.
   Until the image is published as a release asset, this is how a runner
   gets it.

    ```sh
    just vm-image-cache
    ```

5. Pin the new image in `internal/vmimage/vmimage.go`: `File`, `URL`,
   `SHA512`, and `stagedSources`, the hashes of the files the build staged.
   A test fails while `stagedSources` doesn't match the repository.

If a build fails while its VM is still running, `just vm-image` keeps the
scratch Lima home and prints the commands to remove it.
