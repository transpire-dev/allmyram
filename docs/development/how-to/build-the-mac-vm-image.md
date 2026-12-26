# How to build the Mac VM image

Rebuild the image after changing `deploy/vmimage/feature/`,
`deploy/components.toml` (a component, or one of image `mac`'s pins), or a
`deploy/linux` template the image's files are rendered from: allmyram's
containerd config and unit, the runsc settings, the CNI network, the egress
rules, the polkit rule `50-allmyram.rules`, the `allmyram.slice`,
`allmyram-jobs.slice`, egress, warden and proxy units, and containerd's
proxy drop-in. Every step runs on an Apple-silicon Mac as you, never
as root. [Mac VM image](../reference/mac-vm-image.md) describes what the
image holds; `deploy/vmimage/build.sh --help` and `check.sh --help` describe
the scripts.

## Steps

1. Bump image `mac`'s `revision` in `deploy/components.toml`. The runner
   pins the image by name and sha512, so every change needs a new
   revision.

2. Remove the previous revision's files from `dist/vmimage/`. The check,
   publish and cache recipes below want exactly one image there, and a build replaces
   only files of its own name.

3. Build it:

    ```sh
    just vm-image
    ```

    The image, its sums and `build.log` land in `dist/vmimage/`. The build
    ends by printing the image's sha512, the component versions and two
    digests, `ComponentsDigest` and `RenderedDigest`, for step 6.

4. Boot it in a scratch VM and check it:

    ```sh
    just vm-image-check
    ```

    The check also measures the VM's idle footprint. A change must not
    raise it above the bar in
    [Mac VM image](../reference/mac-vm-image.md#idle-footprint); boot a few
    times, since footprints vary by about 20 MB between boots.

5. Publish it, so runners can download it from the URL you pin in step 6:

    ```sh
    just vm-image-publish
    ```

    This needs `gh`, signed in. It checks `dist/vmimage/SHA512SUMS`, then
    creates a GitHub release named `vmimage-<ver>` in
    `transpire-dev/allmyram` (the recipe's `REPO` argument changes the
    repository), where `<ver>` is the image's name without `allmyram-vm-`
    and `.raw.zst`. The release holds the `.raw.zst` image, `SHA512SUMS`,
    `manifest.txt` and `release.txt`, as far as the build wrote them, and is never marked Latest, so it
    doesn't stand in for an allmyram release. A release that exists is
    never replaced; that is why step 1 wants a new revision.

6. Pin the new image in `internal/vmimage/vmimage.go`: `File`, `URL`,
   `SHA512`; `ComponentsDigest` and `RenderedDigest`, as the build printed
   them; and `stagedSources`, the hashes of the files the build read and
   of the parts of `build.sh` and the components tool that stage them.
   `URL` is the download link of the release asset from step 5,
   `https://github.com/transpire-dev/allmyram/releases/download/vmimage-<ver>/`
   followed by `File`. `SHA512` is in the `SHA512SUMS` the build printed.
   Tests fail while the digests or `stagedSources` don't match the
   repository, so no change to a component or a rendered file reaches Linux
   hosts while the Mac VM stays behind. If the image has grown, check
   `maxBytes`, the most the runner will download, against the new size.

7. If you want a runner to boot the image without downloading it, copy it
   into the runner's cache:

    ```sh
    just vm-image-cache
    ```

    This copies the `.raw.zst` into `cache/` in the runner's state
    directory, `~/Library/Application Support/allmyram` unless you give
    another as `STATE`, and prints its sha512. The runner uses the copy once
    its pin names that file and sha512.

8. Roll it out: the pin is compiled into the runner, so it reaches your
   runners in a release. [Cut a release](cut-a-release.md), which refuses
   unless the image `vmimage.go` pins is published, then [upgrade each Mac
   runner](../../how-to/add-a-mac-runner.md#upgrade-a-mac-runner). Each one recreates
   its VM from the new image. If you want to try the image on a runner
   before a release, build the binary with `just build-darwin`, which
   writes `dist/darwin-arm64/allmyram`, and run its `install` as the
   upgrade section does.

If a build fails while its VM is still running, `just vm-image` keeps the
scratch Lima home and prints the commands to remove it.
