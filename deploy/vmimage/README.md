# deploy/vmimage

Builds the Mac runner's VM image: Garden Linux's `lima` platform plus the
`allmyram` feature in `feature/allmyram`. `build.sh --help` and
`check.sh --help` say what each script does and takes; `just vm-image`,
`just vm-image-check` and `just vm-image-cache` run them.

The documentation site (`just docs-serve`) covers it:

- `docs/how-to/build-the-mac-vm-image.md`: rebuild, check and pin the
  image.
- `docs/reference/mac-vm-image.md`: what the image holds, its pins, the
  feature, how the binaries and the job data disk reach it at boot, and its
  idle footprint.
