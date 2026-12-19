# How to run the tests

## Before you offer a change

Run the local checks from the root of a checkout:

```sh
just vet
just test
just license-check
just docs-build
```

`just vet` and `just test` cover the Go code, `just license-check` the SPDX
headers, and `just docs-build` this site. For the Mac app, see [How to build
and test Hoard](build-and-test-hoard.md).

## Where the tests run

- `just test` runs the unit tests on your machine.
- If you want them run on Linux, or off your laptop, run `just test-hoard RUNNER`.
  It runs them as an allmyram job on a runner in your client config, with the
  Go caches in scratch pads, so only the first run downloads and compiles
  everything. If you want other `go test` arguments, give them as one string:
  `just test-hoard smaug "-run TestRegistryAllowlist ./internal/warden"` (split on spaces, without quoting). It uses the
  `allmyram` on your PATH and its default config; set `ALLMYRAM_CLIENT` and
  `ALLMYRAM_CONFIG` to use another binary or config. A job is a gVisor sandbox
  with no `/proc/pressure`, no `adjtimex`, and block counts in /tmp that cannot show a hole, so a test that
  needs one of those checks for it and skips itself, with a reason that names
  it. Pass `-v` to see which. A Mac runner can't run it, because it refuses pads.
- If the tests need real containerd, cgroups or root (the `integration` tag),
  run `just test-linux HOST PKG USER` on an installed Linux host. A job can't
  run them.
- If you changed a package whose tests build only on Linux, such as
  `internal/warden`, `just test-linux-unit HOST PKG` runs them on a Linux host
  with no sandbox.
