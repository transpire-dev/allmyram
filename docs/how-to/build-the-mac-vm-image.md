# How to build the Mac VM image

Rebuild the image after changing `deploy/vmimage/feature/`,
`deploy/components.toml` (a component, or one of image `mac`'s pins), or a
`deploy/linux` template the image's files are rendered from: allmyram's
containerd config and unit, the runsc settings, the CNI network, the egress
rules, the polkit rule `50-allmyram.rules`, and the `allmyram.slice`,
`allmyram-jobs.slice`, egress, warden and proxy units. Every step runs on an Apple-silicon Mac as you, never
as root. [Mac VM image](../reference/mac-vm-image.md) describes what the
image holds; `deploy/vmimage/build.sh --help` and `check.sh --help` describe
the scripts.

## Steps

1. Bump image `mac`'s `revision` in `deploy/components.toml`. The runner
   pins the image by name and sha512, so every change needs a new
   revision.

2. Remove the previous revision's files from `dist/vmimage/`. The check and
   cache recipes below want exactly one image there, and a build replaces
   only files of its own name.

3. Build it:

    ```sh
    just vm-image
    ```

    The image, its sums and `build.log` land in `dist/vmimage/`. The build
    ends by printing the component versions and two digests,
    `ComponentsDigest` and `RenderedDigest`, for step 6.

4. Boot it in a scratch VM and check it:

    ```sh
    just vm-image-check
    ```

    The check also measures the VM's idle footprint. A change must not
    raise it above the bar in
    [Mac VM image](../reference/mac-vm-image.md#idle-footprint); boot a few
    times, since footprints vary by about 20 MB between boots.

5. Copy it into an installed runner's cache, which also prints its sha512.
   Until the image is published as a release asset, this is how a runner
   gets it.

    ```sh
    just vm-image-cache
    ```

6. Pin the new image in `internal/vmimage/vmimage.go`: `File`, `URL`,
   `SHA512`; `ComponentsDigest` and `RenderedDigest`, as the build printed
   them; and `stagedSources`, the hashes of the files the build read and
   of the parts of `build.sh` and the components tool that stage them. Tests
   fail while the digests or `stagedSources` don't match the repository,
   so no change to a component or a rendered file reaches Linux hosts
   while the Mac VM stays behind. If the
   image has grown, check `maxBytes`, the most the runner will download,
   against the new size.

7. Roll it out: the pin is compiled into the runner, so build it with
   `just build-darwin` and [upgrade each Mac
   runner](add-a-mac-runner.md#upgrade-a-mac-runner). Each one recreates
   its VM from the new image.

If a build fails while its VM is still running, `just vm-image` keeps the
scratch Lima home and prints the commands to remove it.
