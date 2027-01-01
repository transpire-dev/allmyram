# How to run the tests

## Before you offer a change

Run the full local check from the root of a checkout:

```sh
just check
```

CI also runs the Go tests under the race detector, and on macOS builds the
app and runs its UI tests. `just test-race` below and [How to build and test
Hoard](build-and-test-hoard.md) cover those.

If you are iterating on one area, run its part alone:

- `just check-go`: SPDX headers, `gofmt`, `go vet` for this machine and the
  other OS, and the Go unit tests.
- `just check-app`: SPDX headers and the Mac app's tests (macOS only). [How
  to build and test Hoard](build-and-test-hoard.md) has the rest of the
  app's recipes, UI tests included.
- `just check-docs`: the strict build of this site, the same as
  `just docs-build`.
- `just check-fix`: formats the tracked `.go` files with `gofmt` and adds
  missing SPDX headers.

## Where the tests run

- `just test` runs the Go unit tests on your machine; `just test-ansible` and
  `just test-scripts` run the Python unit tests of `development-ansible/` and
  `scripts/`.
- If you want the Go unit tests run on Linux, or off your laptop, run `just test-hoard RUNNER`.
  It runs them as an allmyram job on a runner in your client config, with the
  Go caches in scratch pads, so only the first run downloads and compiles
  everything. If you want other `go test` arguments, give them as one string:
  `just test-hoard smaug "-run TestRegistryAllowlist ./internal/warden"` (split on spaces, without quoting). It uses the
  `allmyram` on your PATH and its default config; set `ALLMYRAM_CLIENT` and
  `ALLMYRAM_CONFIG` to use another binary or config. A job is a gVisor sandbox
  with no `/proc/pressure`, no `adjtimex`, and block counts in /tmp that cannot show a hole, so a test that
  needs one of those checks for it and skips itself, with a reason that names
  it. Pass `-v` to see which. A Mac runner can't run it, because it refuses pads.
- If you want the race detector, `just test-race RUNNER` runs the Go unit
  tests under it on a runner, with DuckDB on PATH.
- If the tests need real containerd, cgroups or root (the `integration` tag),
  run `just test-linux HOST PKG USER` on an installed Linux host. A job can't
  run them.
- If you changed a package whose tests build only on Linux, such as
  `internal/warden`, `just test-linux-unit HOST PKG` runs them on a Linux host
  with no sandbox.

## Check a fresh hybrid hoard on macOS

On an Apple silicon Mac with Git 2.40 or later and Lima 2.3 or later
on `PATH`, use the pinned VM image from
`internal/vmimage/vmimage.go`. The test verifies its SHA-512 digest.
It needs internet access for tailcat and the Alpine image pull.

```sh
just build-darwin
ALLMYRAM_TEST_VMIMAGE=/absolute/path/to/allmyram-vm-2150.15.0-5.raw.zst \
  go test -tags integration -count=1 -v -timeout 12m ./cmd/allmyram -run '^TestHybridHoard$'
```

The test creates a temporary laptop, runner, sink and Lima VM. It runs
two jobs and advances the first artifact key's creation date into the
past to trigger rotation. It checks that the jobs used different
recipients, fetches both archives and verifies the original SSH key's
revocation on both members. It removes the temporary state on exit.
