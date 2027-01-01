# Run the unit tests. Use after any code change.
test:
    go test ./...

# Run the tests of the Ansible inventory script (development-ansible/hoard_inventory.py). Needs python3.
test-ansible:
    python3 -m unittest discover -s development-ansible

# Run the unit tests of the repo helper scripts under scripts/. Needs python3, 3.11 or newer.
test-scripts:
    python3 -m unittest discover -s scripts

# Check that every tracked Go file is formatted with gofmt. Use before committing.
[group('check')]
fmt-check:
    #!/usr/bin/env bash
    set -euo pipefail
    bad=$(git ls-files -z '*.go' | xargs -0 gofmt -l)
    if [[ -n $bad ]]; then
        printf 'fmt-check: unformatted Go file(s) (run just check-fix):\n%s\n' "$bad" >&2
        exit 1
    fi

# Run all Go checks: SPDX headers, gofmt, host and cross-OS go vet, and unit tests.
[group('check')]
check-go:
    #!/usr/bin/env bash
    set -euo pipefail
    echo "==> license-check"
    just license-check
    echo "==> fmt-check"
    just fmt-check
    echo "==> go vet (host)"
    go vet ./...
    if [[ $(uname -s) == Darwin ]]; then
        echo "==> go vet (linux/amd64)"
        GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...
    else
        echo "==> go vet (darwin/arm64)"
        GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go vet ./...
    fi
    echo "==> go test"
    go test ./...

# Run Mac app checks: SPDX headers and HoardKit/HoardUI + fakeserve tests (macOS only).
[group('check')]
check-app:
    #!/usr/bin/env bash
    set -euo pipefail
    [[ $(uname -s) == Darwin ]] || { echo "check-app: requires macOS" >&2; exit 1; }
    just license-check
    just app-test

# Check the documentation site build (strict links and no merged plans).
[group('check')]
check-docs: docs-build

# Run local CI parity checks: Go, Python scripts, Mac app (on macOS), and docs.
[group('check')]
check:
    #!/usr/bin/env bash
    set -euo pipefail
    just check-go
    echo "==> test-ansible"
    just test-ansible
    echo "==> test-scripts"
    just test-scripts
    echo "==> fakeserve-test"
    just fakeserve-test
    if [[ $(uname -s) == Darwin ]]; then
        echo "==> app-swift-test"
        just app-swift-test
    fi
    echo "==> docs-build"
    just docs-build

# Apply safe local fixes: format tracked Go files with gofmt and add missing SPDX headers.
[group('check')]
check-fix:
    #!/usr/bin/env bash
    set -euo pipefail
    git ls-files -z '*.go' | xargs -0 gofmt -w
    just license-add

[group('dev')]
[positional-arguments]
[doc("Install managed pre-commit, commit-msg, and post-checkout git hooks into the common hooks dir without touching post-commit/post-rewrite/pre-push.")]
install-hooks *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/install_hooks.py "$@"

[group('dev')]
[positional-arguments]
[doc("Check SSH reachability and installed allmyram/warden versions across configured development runners (development-ansible/hoard_inventory.py).")]
fleet-status *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/fleet_status.py "$@"

[group('dev')]
[positional-arguments]
[doc("Symlink local-only files (.kata.toml, .roborev.toml, CLAUDE.local.md) from the main checkout into this worktree (or all repo-local worktrees with --all).")]
worktree-init *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/worktree_manage.py init "$@"

[group('dev')]
[positional-arguments]
[doc("List repo-local worktrees grouped by prune safety (clean and merged vs kept), with external worktrees listed separately.")]
worktree-status *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/worktree_manage.py status "$@"

[group('dev')]
[positional-arguments]
[doc("Prune clean, merged repo-local worktrees under .worktrees/ and .claude/worktrees/ (dry-run by default; pass --yes to remove).")]
worktree-prune *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/worktree_manage.py prune "$@"

[group('dev')]
[positional-arguments]
[doc("Count repeated shell command patterns in local Claude Code transcripts for this repository.")]
transcript-census *ARGS:
    #!/usr/bin/env bash
    exec python3 scripts/transcript_command_census.py "$@"

# Vet all packages. Use before committing.
vet:
    go vet ./...

# Check that every tracked Go and Swift file carries the SPDX Apache-2.0 header. Use before committing.
license-check:
    #!/usr/bin/env bash
    set -euo pipefail
    missing=()
    while IFS= read -r f; do
        if [[ $(head -n 2 "$f") != *"// SPDX-License-Identifier: Apache-2.0"* ]]; then
            missing+=("$f")
        fi
    done < <(git ls-files '*.go' '*.swift')
    if (( ${#missing[@]} > 0 )); then
        printf 'license-check: missing SPDX header in %d file(s) (run just license-add):\n' "${#missing[@]}" >&2
        printf '  %s\n' "${missing[@]}" >&2
        exit 1
    fi

# Prepend the SPDX Apache-2.0 header to any tracked Go or Swift file missing it.
license-add:
    #!/usr/bin/env bash
    set -euo pipefail
    year=$(date +%Y)
    header=$'// Copyright '"$year"$' Gavin Carothers\n// SPDX-License-Identifier: Apache-2.0\n\n'
    added=0
    while IFS= read -r f; do
        if [[ $(head -n 2 "$f") != *"// SPDX-License-Identifier: Apache-2.0"* ]]; then
            tmp=$(mktemp "${f}.XXXXXX")
            # SwiftPM needs `// swift-tools-version:` on a manifest's first
            # line, so the header goes after it, with the SPDX line second.
            if [[ $(head -n 1 "$f") == "// swift-tools-version:"* ]]; then
                { head -n 1 "$f"; printf '// SPDX-License-Identifier: Apache-2.0\n// Copyright %s Gavin Carothers\n' "$year"; tail -n +2 "$f"; } > "$tmp"
            else
                printf '%s' "$header" > "$tmp"
                cat "$f" >> "$tmp"
            fi
            mv "$tmp" "$f"
            added=$((added + 1))
        fi
    done < <(git ls-files '*.go' '*.swift')
    echo "license-add: added header to $added file(s)"

# Build both binaries for linux/amd64 into dist/linux-amd64/. Use to get binaries to run on a Linux host.
# The warden carries containerd, runc and the CNI plugins as deploy/hostpayload/linux-amd64/payload.tar.zst, built
# first from the pins in deploy/components.toml (downloads are cached in dist/cache), and the probe it mounts in every
# job's container, built first into internal/probebin/linux-amd64.
build-linux:
    go run ./deploy/tools/components payload --arch amd64 --out deploy/hostpayload/linux-amd64/payload.tar.zst
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o internal/probebin/linux-amd64/allmyram-probe ./cmd/allmyram-probe
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/linux-amd64/ ./cmd/allmyram ./cmd/allmyram-warden

# Build allmyram for macOS (arm64) into dist/darwin-arm64/. Use to get the binary the Mac runner's LaunchAgent runs.
# It carries the VM's linux/arm64 allmyram and allmyram-warden, built and gzipped into deploy/payload/linux-arm64/
# first, without the host payload (nohostpayload: the VM image has those components baked in). The VM's warden carries
# the linux/arm64 probe, built first into internal/probebin/linux-arm64, so the VM image needs no rebuild. gzip -n
# leaves out names and times, so the same build gives the same bytes. This binary is ad-hoc signed by Go's linker (there is no
# Developer ID yet) and not notarized.
# -trimpath keeps the builder's paths out of it, so it doesn't depend on where the checkout is.
build-darwin:
    rm -rf deploy/payload/linux-arm64
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o internal/probebin/linux-arm64/allmyram-probe ./cmd/allmyram-probe
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags nohostpayload -trimpath -ldflags='-s -w' -o deploy/payload/linux-arm64/ ./cmd/allmyram ./cmd/allmyram-warden
    gzip -9 -n deploy/payload/linux-arm64/allmyram deploy/payload/linux-arm64/allmyram-warden
    GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dist/darwin-arm64/ ./cmd/allmyram

# Build both binaries for linux/arm64 into dist/linux-arm64/. Use to debug the Mac runner's VM by hand; the runner
# itself takes them from its own binary (just build-darwin). The warden carries the host payload and the probe, as in
# build-linux.
build-linux-arm64:
    go run ./deploy/tools/components payload --arch arm64 --out deploy/hostpayload/linux-arm64/payload.tar.zst
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o internal/probebin/linux-arm64/allmyram-probe ./cmd/allmyram-probe
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o dist/linux-arm64/ ./cmd/allmyram ./cmd/allmyram-warden

# Run PKG's integration tests on HOST (cross-compiled here, copied over, run there as USER). Use for tests that need Linux and gVisor.
# HOST must have had allmyram-warden installed; USER is the host user the tests run as: allmyram-warden for the warden's
# and jobslice's tests, allmyram-runner for the runner's.
# The binary runs by its absolute path, as go test runs one: tests that hand
# themselves to git as its ssh (os.Args[0]) break on a relative path. It runs in
# PKG's directory of a copy of the repo's tracked testdata files, as go test
# would, so tests that read another package's fixtures find them. The copy is in
# a fresh world-readable /tmp directory, removed afterwards, because USER can't
# read your home there.
[doc("Run PKG's integration tests on installed runner HOST as USER (allmyram-warden for warden and jobslice, allmyram-runner for runner). Use for tests that need Linux and gVisor.")]
test-linux HOST PKG USER: (run-installed-test HOST PKG USER "integration" "")

# Run the unit tests on RUNNER, a runner in your allmyram client config, as an allmyram job against a snapshot of this
# working tree. Use to take the suite off the laptop, or to check on Linux (it also runs the tests `just test` on a Mac
# skips) without installing anything on a host. ARGS, one string split on spaces, go to `go test`, e.g. "-run TestRegistryAllowlist ./internal/warden".
# The Go module cache is a global pad and the build cache a pad of this repo, both kept between jobs, so only the first
# run downloads and compiles everything; set ALLMYRAM_FRESH_PADS=1 to empty both for one run when one has gone bad.
# Go's build directory (about 900 MiB while it links the test binaries) is in the build pad as well, not in /tmp, which
# is memory; the tests themselves run without GOTMPDIR, as their temp files need /tmp's real filesystem semantics. The
# image's tag is go.mod's toolchain line, so the job uses the toolchain the repo asks for and downloads none. The
# client is `allmyram` on your PATH with its default config; ALLMYRAM_CLIENT names another binary and ALLMYRAM_CONFIG
# another config file. The job's usual end-of-run line says what it held in /tmp and wrote to disk: if it names a large
# directory, a cache has landed outside the pads.
# It cannot run tests that need real containerd, cgroups or root (the integration-tagged tests): a job is a gVisor
# sandbox with none of those. Those stay on `just test-linux`. A unit test that needs a host capability the sandbox
# lacks (/proc/pressure, adjtimex, /tmp block counts that cannot show a hole) checks for it and skips itself with a reason naming it; `go test -v`
# shows which. The recipe keeps no list of skipped tests.
[doc("Run the unit tests on RUNNER as an allmyram job, with the Go caches in scratch pads. Use instead of `just test` to run them on a runner; ALLMYRAM_CLIENT and ALLMYRAM_CONFIG pick another client binary and config. Integration tests need `just test-linux`.")]
test-hoard RUNNER $ARGS="./...":
    #!/usr/bin/env bash
    set -uo pipefail
    client=${ALLMYRAM_CLIENT:-allmyram}
    command -v "$client" >/dev/null || { echo "test-hoard: no $client on PATH; install it or set ALLMYRAM_CLIENT to a client binary" >&2; exit 1; }
    config=()
    [[ -z ${ALLMYRAM_CONFIG:-} ]] || config=(--config "$ALLMYRAM_CONFIG")
    # ARGS is split on spaces only: no quoting, and no globbing, so a -run regex with | and ( ) is safe.
    read -r -a args <<<"$ARGS"
    fresh=
    [[ -z ${ALLMYRAM_FRESH_PADS:-} ]] || fresh=:fresh
    # golang:<toolchain>-trixie has linux/amd64 and linux/arm64 builds, for Linux and Mac runners alike.
    toolchain=$(sed -n 's/^toolchain go//p' go.mod)
    [[ -n $toolchain ]] || { echo "test-hoard: no toolchain line in go.mod to pick the image from" >&2; exit 1; }
    "$client" run ${config[@]+"${config[@]}"} --runner {{quote(RUNNER)}} --no-compose \
        --image "docker.io/library/golang:$toolchain-trixie" --memory 3G --cpus 4 \
        --global-pad "go-mod:/cache/go-mod$fresh" --pad "go-build:/cache/go-build$fresh" \
        --env GOMODCACHE=/cache/go-mod --env GOCACHE=/cache/go-build --env GOTMPDIR=/cache/go-build/tmp \
        -- sh -c 'rm -rf "$GOTMPDIR" && mkdir -p "$GOTMPDIR" && exec go test -exec "env -u GOTMPDIR" "$@"' sh ${args[@]+"${args[@]}"}
    rc=$?
    case $rc in
        0) ;;
        1) echo "test-hoard: the tests failed on {{RUNNER}} (see above)" >&2 ;;
        124) echo "test-hoard: the job hit its time limit on {{RUNNER}}" >&2 ;;
        125) echo "test-hoard: allmyram failed, {{RUNNER}} refused the job or it never started (see allmyram's message above); check the runner name against: $client info ${config[*]-}" >&2 ;;
    130) echo "test-hoard: cancelled" >&2 ;;
        *) echo "test-hoard: exit status $rc from allmyram or the job (see above)" >&2 ;;
    esac
    exit $rc

# Run the unit tests under Go's race detector on RUNNER, as an allmyram job against a snapshot of the working tree, COUNT
# passes. Use after changing code that shares state between goroutines, and before a release. A race shows far more
# readily when goroutines really run at once, so pick the runner with the most cores and give the job most of them (CPUS); one
# pass proves little (one race here showed about 1 run in 30), which is what COUNT is for. `just test` runs without the
# detector, and CI's race job makes one pass on a small hosted runner without DuckDB, so this recipe is the thorough look.
# The job (scripts/race-job.sh) puts the DuckDB the sink is tested with on the PATH, so the sink's query tests run and
# are not skipped, and lists the tests that did skip themselves, with their reasons. It shares test-hoard's pads, so
# the Go caches are kept between runs; ALLMYRAM_FRESH_PADS, ALLMYRAM_CLIENT and ALLMYRAM_CONFIG work as they do there.
# PKGS, one string split on spaces, goes to `go test`. Like test-hoard, it cannot run the integration-tagged tests.
[doc("Run the unit tests under the race detector on RUNNER as an allmyram job, COUNT passes on CPUS cores. Use after changing concurrent code and before a release; pick the runner with the most cores.")]
test-race RUNNER COUNT="3" CPUS="16" $PKGS="./...":
    #!/usr/bin/env bash
    set -uo pipefail
    client=${ALLMYRAM_CLIENT:-allmyram}
    command -v "$client" >/dev/null || { echo "test-race: no $client on PATH; install it or set ALLMYRAM_CLIENT to a client binary" >&2; exit 1; }
    [[ {{quote(COUNT)}} =~ ^[1-9][0-9]*$ ]] || { echo "test-race: COUNT must be a whole number of passes, 1 or more; got {{COUNT}}" >&2; exit 1; }
    config=()
    [[ -z ${ALLMYRAM_CONFIG:-} ]] || config=(--config "$ALLMYRAM_CONFIG")
    read -r -a pkgs <<<"$PKGS"
    fresh=
    [[ -z ${ALLMYRAM_FRESH_PADS:-} ]] || fresh=:fresh
    toolchain=$(sed -n 's/^toolchain go//p' go.mod)
    [[ -n $toolchain ]] || { echo "test-race: no toolchain line in go.mod to pick the image from" >&2; exit 1; }
    # The detector multiplies memory use: one pass over ./... on 24 cores peaked near 5 GiB.
    "$client" run ${config[@]+"${config[@]}"} --runner {{quote(RUNNER)}} --no-compose \
        --image "docker.io/library/golang:$toolchain-trixie" --memory 12G --cpus {{quote(CPUS)}} \
        --global-pad "go-mod:/cache/go-mod$fresh" --pad "go-build:/cache/go-build$fresh" \
        --env GOMODCACHE=/cache/go-mod --env GOCACHE=/cache/go-build \
        -- sh scripts/race-job.sh {{quote(COUNT)}} ${pkgs[@]+"${pkgs[@]}"}
    rc=$?
    case $rc in
        0) ;;
        1) echo "test-race: a test failed or the detector found a race on {{RUNNER}} (see above)" >&2 ;;
        124) echo "test-race: the job hit its time limit on {{RUNNER}}" >&2 ;;
        125) echo "test-race: allmyram failed, {{RUNNER}} refused the job or it never started (see allmyram's message above); check the runner name against: $client info ${config[*]-}" >&2 ;;
        130) echo "test-race: cancelled" >&2 ;;
        *) echo "test-race: exit status $rc from allmyram or the job (see above)" >&2 ;;
    esac
    exit $rc

# Run the warden's GPU integration tests on HOST (a runner installed with a GPU) as allmyram-warden, after changing how the
# warden runs GPU jobs. Asks for sudo there.
[doc("Run the warden's GPU integration tests on installed runner HOST as allmyram-warden. Use after changing how the warden runs GPU jobs; asks for sudo there.")]
test-gpu HOST: (run-installed-test HOST "./internal/warden" "allmyram-warden" "integration,gpu" "-test.run GPU")

# Run PKG's unit tests on HOST as yourself, with no sudo and no integration tag, so nothing touches the installed
# runner. `just test` on a Mac skips the files that build only on Linux (all of internal/warden, much of
# internal/hostinstall); this runs them. ARGS go to the test binary as shell words, the way you would type them after
# its name, so quote a filter that holds | or ( : "-test.run 'TestA|TestB'".
[doc("Run PKG's unit tests on Linux HOST as yourself (no sudo, no integration tests). Use after changing a package whose tests build only on Linux, such as internal/warden or internal/hostinstall, which `just test` on a Mac skips.")]
test-linux-unit HOST PKG ARGS="": (run-installed-test HOST PKG "" "" ARGS)

# What test-linux, test-linux-unit and test-gpu share: build PKG's test binary with TAGS, stage it and the testdata in a
# fresh /tmp directory on HOST (with the probe built into it, as the warden carries it), run it there with ARGS (through sudo -u USER, or as yourself when USER is empty), and
# remove the directory. ARGS (an environment variable here, so no shell parses it on this side) is shell text, as typed
# after the test binary's name. The command that runs the test goes to HOST as a script file beside the test binary, and
# bash runs that file there, so neither this shell nor the login shell there (fish on smaug) sees quotes, | or ( in ARGS;
# only the bash that runs the script does. ssh -t gives the test a terminal, so Ctrl-C here stops it there.
[private]
run-installed-test HOST PKG USER TAGS $ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    pkg='{{trim_start_match(PKG, "./")}}'
    name='{{replace(trim_start_match(PKG, "./"), "/", "_")}}'
    mkdir -p dist/test
    # The probe the test binary embeds: the warden mounts it in the containers its tests start.
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o internal/probebin/linux-amd64/allmyram-probe ./cmd/allmyram-probe
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags '{{TAGS}}' -o "dist/test/$name.test" '{{PKG}}'
    # smaug's login shell is fish: the remote commands are bash -c.
    dir=$(ssh {{HOST}} "bash -c 'mktemp -d /tmp/allmyram-test-$name-XXXX'")
    trap 'ssh {{HOST}} "rm -rf $dir"' EXIT
    ssh {{HOST}} "bash -c 'chmod 755 $dir && mkdir -p $dir/src/$pkg'"
    git ls-files -z -- ':(glob)**/testdata/**' | rsync -a --from0 --files-from=- . {{HOST}}:$dir/src/
    as_user=''
    [ -z '{{USER}}' ] || as_user='sudo -u {{USER}}'
    scp "dist/test/$name.test" {{HOST}}:$dir/
    # The script goes straight into this run's own directory on HOST, so runs at the same time can't swap scripts.
    printf '%s\n' "chmod -R a+rX $dir && cd $dir/src/$pkg && $as_user $dir/$name.test -test.v $ARGS" | ssh {{HOST}} "cat > $dir/$name.run.sh"
    ssh -t {{HOST}} "bash $dir/$name.run.sh"

# The docs build runs zensical in its own tool environment through uvx, so the
# repo needs no Python project. zensical publishes no free-threaded wheels, so
# it asks for a GIL-enabled Python rather than whichever 3.14 uv finds first.
zensical := "uvx --python 3.14+gil --from 'zensical>=0.0.52' zensical"

# Ansible runs through uvx too, pinned to one minor release of ansible-core. development-ansible/ansible.cfg holds its settings and
# builds the inventory from your client config and Tailscale (so no host names are in the repo). PYTHONWARNINGS keeps a deprecation warning of
# a library ansible-core imports out of every run's output. Python 3.13 because uv would otherwise pick the free-threaded 3.14.
ansible := "env ANSIBLE_CONFIG=development-ansible/ansible.cfg PYTHONWARNINGS=ignore uvx --python 3.13 --from 'ansible-core>=2.22,<2.23'"

# Upgrade runner HOST (a runner in your client config, ALLMYRAM_CONFIG; see development-ansible/hoard_inventory.py) to a build of this checkout, then check it. Builds the binaries
# for HOST's allmyram_os (build-linux or build-darwin), has development-ansible/upgrade.yml copy them to the host's staging_dir, keep
# the installed binaries for rollback, run the host's installer with no flags (the installer keeps the flags of earlier
# installs, such as --gpu) and check the installed version, and the installer's egress self-check. A second run changes
# nothing. Upgrade runners before clients. The install restarts the runner, which ends the jobs running on it.
[doc("Upgrade runner HOST to a build of this checkout and check it (development-ansible/upgrade.yml). Use to put a new build on a runner; `just rollback-runner` undoes it. The runner restarts, which ends its running jobs.")]
upgrade-runner HOST:
    #!/usr/bin/env bash
    set -euo pipefail
    os=$({{ansible}} ansible-inventory --host {{quote(HOST)}} | sed -n 's/.*"allmyram_os": "\([a-z]*\)".*/\1/p')
    case $os in
        linux) just build-linux; dist=dist/linux-amd64 ;;
        darwin) just build-darwin; dist=dist/darwin-arm64 ;;
        *) echo "upgrade-runner: {{HOST}} has allmyram_os '$os' in the inventory; want linux or darwin" >&2; exit 1 ;;
    esac
    ALLMYRAM_HOST={{quote(HOST)}} ALLMYRAM_DIST="$PWD/$dist" {{ansible}} ansible-playbook development-ansible/upgrade.yml

# Put runner HOST back on the binaries the last upgrade kept in its staging_dir/previous (development-ansible/rollback.yml), and check it
# as an upgrade does. Use when an upgrade left the runner broken. The runner restarts, which ends its running jobs.
[doc("Roll runner HOST back to the binaries `just upgrade-runner` kept on it (development-ansible/rollback.yml). The runner restarts, which ends its running jobs.")]
rollback-runner HOST:
    #!/usr/bin/env bash
    set -euo pipefail
    # One exact host: ansible-inventory fails for a group, a pattern or an unknown name.
    {{ansible}} ansible-inventory --host {{quote(HOST)}} >/dev/null
    ALLMYRAM_HOST={{quote(HOST)}} {{ansible}} ansible-playbook development-ansible/rollback.yml

# The implementation plans this checkout has that main also tracks: plans whose branch has merged. A branch's own new plan
# isn't on main, so it never counts. Without a main branch to compare with, it fails rather than finding none.
merged_plans := "git rev-parse --verify --quiet main^{commit} >/dev/null || { echo 'no main branch to compare plans with' >&2; exit 1; }; comm -12 <(git ls-tree -r --name-only HEAD -- docs/superpowers/plans/ | sort) <(git ls-tree -r --name-only main -- docs/superpowers/plans/ | sort)"

[doc("Build the documentation site (docs/ -> site/). Use before committing a docs change; fails on any warning, such as a broken link or a missing diagram file, on a merged plan still in the tree, on a using page that links into the developing half, on a living page missing from its reader's group of the nav, and on an archive record that is in search or in no index.")]
[group('docs')]
docs-build *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    merged=$({{merged_plans}}) || exit 1
    if [[ -n $merged ]]; then
        printf 'docs-build: these plans have merged and should be deleted (just drop-merged-plans):\n%s\n' "$merged" >&2
        exit 1
    fi
    # A using page must not link into the developing half, every living page needs a nav entry, and the archive stays
    # out of search and in its indexes.
    uv run -q --no-project --python 3.13 python -B scripts/docs_audience_check.py
    {{zensical}} build --clean --strict {{ARGS}}

[doc("Delete the implementation plans whose branch has merged and commit just those deletions. Use right after merging a branch that brought a plan; git history keeps the plans.")]
[group('docs')]
drop-merged-plans:
    #!/usr/bin/env bash
    set -euo pipefail
    plans=()
    list=$({{merged_plans}}) || exit 1
    while IFS= read -r p; do if [[ -n $p ]]; then plans+=("$p"); fi; done <<< "$list"
    if (( ${#plans[@]} == 0 )); then
        echo "drop-merged-plans: no merged plans in this checkout"
        exit 0
    fi
    # A rerun after a refused commit finds the deletions already staged.
    git rm --quiet --ignore-unmatch -- "${plans[@]}"
    git commit --quiet -m "docs: drop the merged implementation plans" \
        -m "$(printf 'Each plan'"'"'s branch has merged:\n'; printf -- '- %s\n' "${plans[@]##*/}")" -- "${plans[@]}"
    git log --oneline -1

# Serve the documentation site locally with live reload. Use while writing docs.
[group('docs')]
docs-serve *ARGS:
    {{zensical}} serve {{ARGS}}

# The tests build allmyram from this checkout and fakeserve (app/macos/fakeserve, a stand-in for serve's network side in
# its own Go module) into app/macos/.build/test-bin. The test against a real `allmyram serve` skips itself, saying so,
# while allmyram has no serve command. No test reads ~/.config/allmyram or can prompt for Touch ID.
[group('app')]
[positional-arguments]
[doc("Test the Mac app: its Swift code (app-swift-test), then the Go server its UI tests talk to (fakeserve-test). Use after changing app/macos. ARGS go to swift test, such as --filter HoardStoreTests.")]
app-test *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    just fakeserve-test
    just app-swift-test "$@"

[doc("Vet and test fakeserve, the Go server Hoard's UI tests talk to. Needs no Mac.")]
[group('app')]
fakeserve-test:
    cd app/macos/fakeserve && go vet ./... && go test ./...

[doc("Test the Mac app's Swift code, HoardKit and HoardUI, with swift test (macOS only). ARGS go to swift test.")]
[group('app')]
[positional-arguments]
app-swift-test *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    # Leave out the line for each test started and passed; failures, skips with their reasons, and the count stay.
    cd app/macos && swift test "$@" 2>&1 | grep -vE '^(◇ |✔ Test [^ (]+\(|✔ Suite |\[[0-9]+/[0-9]+\] |Building for|Build complete|Test Suite .All tests|	 Executed 0 tests)'

# The bundle is signed ad hoc after its Info.plist is written: without that signature macOS never asks whether the app
# may notify (spike/mac-app on wip/mac-app-spike). LSUIElement keeps it out of the Dock; it lives in the menu bar. The
# bundle identifier is org.allmyram.hoard.dev: macOS keeps the notification answer under it. app/macos/bundle.sh writes
# the bundle; the release workflow uses it with the release identifier.
[group('app')]
[doc("Build the Mac app into build/Hoard.app, with this checkout's allmyram inside it, signed ad hoc. Use to run the app: open build/Hoard.app.")]
app:
    #!/usr/bin/env bash
    set -euo pipefail
    # The build's output is shown only when it fails, or for its warnings.
    # Pass -isysroot to clang when linking: swiftc passes --sysroot, which
    # causes clang to fall back to the deployment target as the SDK version
    # and puts the app in legacy pre-macOS 26 compatibility mode.
    sdk=$(xcrun --sdk macosx --show-sdk-path)
    log=$(mktemp)
    trap 'rm -f "$log"' EXIT
    if ! swift build -c release --package-path app/macos --product Hoard \
        -Xswiftc -Xclang-linker -Xswiftc -isysroot -Xswiftc -Xclang-linker -Xswiftc "$sdk" >"$log" 2>&1; then
        cat "$log" >&2; exit 1
    fi
    grep -E 'warning:' "$log" || true
    bin=$(swift build -c release --package-path app/macos --show-bin-path)/Hoard
    [[ -x $bin ]] || { echo "app: no binary at $bin" >&2; exit 1; }
    # Hoard sets the laptop up, and serves the owner key, only with the
    # allmyram inside it, where a release has one too; built for the Mac, as
    # release does, whatever GOOS the shell holds. Built before bundle.sh
    # replaces the app, so a failed build leaves the last app and the
    # command-line link into it working. Go's linker signs it ad hoc, which
    # the app's signature below needs of code inside it.
    helper=$(mktemp -d)
    trap 'rm -f "$log"; rm -rf "$helper"' EXIT
    GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$helper/allmyram" ./cmd/allmyram
    app=build/Hoard.app
    app/macos/bundle.sh --binary "$bin" --id org.allmyram.hoard.dev --version 0.0.0 --out "$app"
    mkdir -p "$app/Contents/Helpers"
    mv "$helper/allmyram" "$app/Contents/Helpers/allmyram"
    codesign --force --sign - "$app"
    codesign --verify --strict "$app"
    echo "app: built $app, signed ad hoc"

# The result is checked in, so building the app needs nothing from here. The ram is Noto Emoji's, under Apache-2.0.
[group('app')]
[doc("Draw the Mac app's icon, app/macos/Icon/Hoard.icns, from ram.svg. Use after changing the drawing or its background.")]
app-icon:
    swift app/macos/Icon/draw-icon.swift app/macos/Icon/ram.svg app/macos/Icon/Hoard.icns

# Renders with HoardFixtures' made-up hoard and no network, so nothing here reads the real hoard or ~/.config/allmyram.
[group('app')]
[positional-arguments]
[doc("Render the Mac app's menu, window and settings to PNG files in build/app-previews/, light and dark. Pass --only SUBSTR, --light, --dark, or --list to filter.")]
app-previews *ARGS:
    #!/usr/bin/env bash
    set -euo pipefail
    sdk=$(xcrun --sdk macosx --show-sdk-path)
    log=$(mktemp)
    trap 'rm -f "$log"' EXIT
    if ! swift build --package-path app/macos --product HoardPreviews \
        -Xswiftc -Xclang-linker -Xswiftc -isysroot -Xswiftc -Xclang-linker -Xswiftc "$sdk" >"$log" 2>&1; then
        cat "$log" >&2; exit 1
    fi
    grep -E 'warning:' "$log" || true
    bin="$(swift build --package-path app/macos --show-bin-path)/HoardPreviews"
    case "${1:-}" in
        --list | --scenario | --help | -h)
            exec "$bin" "$@" ;;
        "")
            rm -rf build/app-previews
            exec "$bin" build/app-previews ;;
        *)
            exec "$bin" build/app-previews "$@" ;;
    esac

[group('app')]
[positional-arguments]
[doc("Run all Hoard XCUITests (HoardE2ETests and HoardSetupE2ETests) in an allmyram macOS VM. Set ALLMYRAM_UI_RUNNER or the local Git setting allmyram.uiRunner.")]
app-e2e *ARGS:
    #!/bin/bash
    exec bash app/macos/UITests/run-ui submit "$@"

[group('app')]
[positional-arguments]
[doc("Run only the fast fakeserve UI/layout XCUITests (HoardE2ETests) in an allmyram macOS VM. Picks the runner as app-e2e does.")]
app-e2e-fast *ARGS:
    #!/bin/bash
    exec bash app/macos/UITests/run-ui submit -only-testing:HoardE2ETests/HoardE2ETests "$@"

# The pictures come back as the job's artifacts. They show HoardFixtures' made-up hoard, never the real one.
[group('app')]
[positional-arguments]
[doc("Take screenshots of Hoard in an allmyram macOS VM and fetch them to build/app-screenshots/. Pass optional shot names (menu, setup, setup-done, runs, hoard, settings, run-window) and --light or --dark.")]
app-screenshots *ARGS:
    #!/bin/bash
    exec bash app/macos/UITests/run-ui screenshots "$@"

[group('app')]
[positional-arguments]
[doc("Run Hoard XCUITest on this machine, for CI and VMs: it refuses unless this Mac is a VM. Use app-e2e from a developer Mac (requires xcodegen).")]
app-e2e-local *ARGS:
    #!/bin/bash
    exec bash app/macos/UITests/run-ui local "$@"

# Run PKG's integration tests on this Mac against a real Lima VM. Use for limavm changes.
test-mac PKG:
    go test -tags integration -v {{PKG}}

# ARGS go to deploy/vmimage/build.sh (see its --help). Its build VM lives in a scratch Lima home under the temp dir.
# The home is removed afterwards unless it still holds the VM (a failed build, or --keep-vm), which build.sh leaves
# running: deleting the home under a running VM would leave a VM limactl can no longer reach.
[group('vm image')]
[doc("Build the Mac runner's VM image into dist/vmimage/. Use after changing deploy/vmimage, deploy/components.toml or the deploy/linux templates it renders, with image mac's revision in deploy/components.toml bumped.")]
vm-image *ARGS:
    #!/usr/bin/env bash
    set -uo pipefail
    lima_home=$(mktemp -d "${TMPDIR:-/tmp}/vmi.XXXXXX") || exit 1
    deploy/vmimage/build.sh --lima-home "$lima_home" {{ARGS}}
    rc=$?
    # Kept too when limactl can't say what the home holds.
    if ! vms=$(LIMA_HOME=$lima_home limactl list --quiet 2>/dev/null) || [[ -n $vms ]]; then
      echo "vm-image: kept $lima_home, which holds the build VM; when done:" >&2
      echo "  LIMA_HOME=$lima_home limactl delete --force build && rm -rf $lima_home" >&2
    else
      rm -rf "$lima_home"
    fi
    exit $rc

[group('vm image')]
[doc("Boot the VM image in a scratch Lima VM and check it (deploy/vmimage/check.sh). Use after `just vm-image`; IMAGE defaults to the one .raw in dist/vmimage/.")]
vm-image-check IMAGE="":
    #!/usr/bin/env bash
    set -euo pipefail
    image={{quote(IMAGE)}}
    if [[ -z $image ]]; then
      shopt -s nullglob
      raws=(dist/vmimage/allmyram-vm-*.raw)
      [[ ${#raws[@]} -eq 1 ]] || { echo "vm-image-check: want one dist/vmimage/allmyram-vm-*.raw, found ${#raws[@]}; give IMAGE" >&2; exit 1; }
      image=${raws[0]}
    fi
    deploy/vmimage/check.sh --image "$image"

# The copy goes in under the dot-name an interrupted download would have, which the runner removes, and is renamed
# into place, so the runner never sees half a copy. A raw unpacked beside an older .zst of the same name goes: the
# runner reuses any raw beside a .zst that matches its pin.
[group('vm image')]
[doc("Copy dist/vmimage's .raw.zst into the installed runner's cache (STATE: its state dir) and print the sha512 to paste into vmimage.SHA512. For use until the image is published as a release asset.")]
vm-image-cache STATE=(home_directory() / "Library/Application Support/allmyram"):
    #!/usr/bin/env bash
    set -euo pipefail
    shopt -s nullglob
    zsts=(dist/vmimage/allmyram-vm-*.raw.zst)
    [[ ${#zsts[@]} -eq 1 ]] || { echo "vm-image-cache: want one dist/vmimage/allmyram-vm-*.raw.zst, found ${#zsts[@]}; run just vm-image" >&2; exit 1; }
    state={{quote(STATE)}}
    [[ -d $state ]] || { echo "vm-image-cache: no runner state dir at $state; install the runner first, or give STATE" >&2; exit 1; }
    name=$(basename "${zsts[0]}")
    cache=$state/cache
    mkdir -p "$cache"
    cp "${zsts[0]}" "$cache/.$name.tmp-vm-image-cache"
    rm -f "$cache/${name%.zst}"
    mv "$cache/.$name.tmp-vm-image-cache" "$cache/$name"
    echo "vm-image-cache: copied $name into $cache"
    echo "The runner boots it once internal/vmimage pins File = \"$name\" and SHA512 ="
    shasum -a 512 "$cache/$name" | cut -d' ' -f1

[group('vm image')]
[doc("Publish dist/vmimage's .raw.zst (and checksums/manifest) as a GitHub Release tagged vmimage-<ver>. Use after `just vm-image` and `just vm-image-check`.")]
vm-image-publish REPO="transpire-dev/allmyram":
    #!/usr/bin/env bash
    set -euo pipefail
    shopt -s nullglob
    zsts=(dist/vmimage/allmyram-vm-*.raw.zst)
    [[ ${#zsts[@]} -eq 1 ]] || { echo "vm-image-publish: want one dist/vmimage/allmyram-vm-*.raw.zst, found ${#zsts[@]}; run just vm-image" >&2; exit 1; }
    zst=${zsts[0]}
    name=$(basename "$zst")
    ver=${name#allmyram-vm-}
    ver=${ver%.raw.zst}
    tag="vmimage-$ver"
    repo={{quote(REPO)}}
    if [[ -f dist/vmimage/SHA512SUMS ]]; then
      (cd dist/vmimage && shasum -a 512 -c SHA512SUMS)
    fi
    if gh release view "$tag" --repo "$repo" >/dev/null 2>&1; then
      echo "vm-image-publish: release $tag already exists in $repo; bump image mac's revision in deploy/components.toml before publishing a new image" >&2
      exit 1
    fi
    assets=("$zst")
    for extra in dist/vmimage/SHA512SUMS dist/vmimage/manifest.txt dist/vmimage/release.txt; do
      [[ -f $extra ]] && assets+=("$extra")
    done
    sha=$(shasum -a 512 "$zst" | cut -d' ' -f1)
    gh release create "$tag" \
      --repo "$repo" \
      --title "Mac VM image $ver" \
      --notes "$(printf 'Garden Linux VM image for the Mac runner.\n\n- File: `%s`\n- SHA-512: `%s`\n' "$name" "$sha")" \
      --latest=false \
      "${assets[@]}"

# Every check runs before anything starts, and each refusal is one line. CI must have passed on the commit on GitHub
# first, so the release run is unlikely to fail. A run that fails before its publish job pushes the tag costs nothing but
# time and can be started again with the same version; once the tag is pushed, re-run that run's failed publish job.
# git ls-remote takes one remote at a time, so each is asked in turn. The run builds github/main's HEAD, which the
# checks say is this checkout's HEAD.
[group('release')]
[doc("Start the release workflow on main for VERSION (vX.Y.Z or vX.Y.Z-beta.N) once CI has passed. It tags and publishes after approval.")]
release VERSION:
    #!/usr/bin/env bash
    set -euo pipefail
    version={{quote(VERSION)}}
    repo=transpire-dev/allmyram
    refuse() { echo "release: $*" >&2; exit 1; }
    # Go rejects numbers with leading zeros as semver; the workflow refuses them too, but only once a runner has started.
    num='(0|[1-9][0-9]*)'
    [[ $version =~ ^v$num\.$num\.$num(-beta\.[1-9][0-9]*)?$ ]] || refuse "$version is not vX.Y.Z or vX.Y.Z-beta.N (N starts at 1, no leading zeros)"
    [[ $(git rev-parse --abbrev-ref HEAD) == main ]] || refuse "not on main"
    [[ -z $(git status --porcelain) ]] || refuse "the checkout has uncommitted or untracked changes"
    git fetch -q github main || refuse "git fetch github main failed"
    head=$(git rev-parse HEAD)
    [[ $(git rev-parse refs/remotes/github/main) == "$head" ]] || refuse "github/main is not HEAD; push main to github first"
    if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then refuse "tag $version already exists locally"; fi
    for remote in github origin; do
      tags=$(git ls-remote --tags "$remote" "refs/tags/$version") || refuse "git ls-remote $remote failed"
      [[ -z $tags ]] || refuse "tag $version already exists on $remote"
    done
    for workflow in ci.yml mac.yml; do
      conclusions=$(gh run list --repo "$repo" --workflow "$workflow" --commit "$head" --json conclusion --jq '.[].conclusion') ||
        refuse "gh run list --workflow $workflow failed"
      grep -qx success <<<"$conclusions" ||
        refuse "$workflow has not passed on $head on GitHub (a commit that changes nothing the Mac runs has no mac.yml run; start one with: gh workflow run mac.yml --repo $repo --ref main)"
    done
    image=$(sed -n 's/^[[:space:]]*File[[:space:]]*=[[:space:]]*"\(allmyram-vm-.*\.raw\.zst\)"$/\1/p' internal/vmimage/vmimage.go)
    [[ -n $image ]] || refuse "no File = \"allmyram-vm-<ver>.raw.zst\" in internal/vmimage/vmimage.go"
    image_ver=${image#allmyram-vm-}
    image_ver=${image_ver%.raw.zst}
    draft=$(gh release view "vmimage-$image_ver" --repo "$repo" --json isDraft --jq .isDraft 2>/dev/null) ||
      refuse "cannot view release vmimage-$image_ver in $repo; publish it with just vm-image-publish"
    [[ $draft == false ]] || refuse "release vmimage-$image_ver in $repo is a draft; publish it"
    assets=$(gh release view "vmimage-$image_ver" --repo "$repo" --json assets --jq '.assets[].name' 2>/dev/null) ||
      refuse "cannot view release vmimage-$image_ver in $repo; publish it with just vm-image-publish"
    grep -qxF "$image" <<<"$assets" || refuse "release vmimage-$image_ver in $repo has no $image"
    # The runner downloads from URL, so URL must be the asset just checked.
    url=$(sed -n 's/^[[:space:]]*URL[[:space:]]*=[[:space:]]*"\(https:[^"]*\)"[[:space:]]*+[[:space:]]*File$/\1/p' internal/vmimage/vmimage.go)
    want="https://github.com/$repo/releases/download/vmimage-$image_ver/"
    [[ $url == "$want" ]] || refuse "URL in internal/vmimage/vmimage.go is \"$url\" + File, not the asset checked above; want \"$want\" + File"
    # The run refuses to build any commit but this one, so a push to main after these checks stops it before signing.
    gh workflow run release.yml --repo "$repo" --ref main -f version="$version" -f commit="$head" ||
      refuse "gh workflow run failed; check with gh run list --repo $repo --workflow release.yml --limit 1 whether a run started before trying again"
    echo "release: started the release workflow for $version at $head; its run, titled \"Release $version at $head\", is in:"
    echo "  gh run list --repo $repo --workflow release.yml --limit 1"
    echo "It stops for your approval at sign, at notarize, and at publish, which tags and publishes."
    echo "Once it has published, copy the tag to origin with: just release-tag $version"

# The release run pushes the tag to github only; GitHub's runners can't reach origin. Fetching it keeps the tag object
# GitHub made, so both remotes hold the same tag. A tag is never moved, so a different tag of that name, here or on
# origin, is refused rather than replaced.
[group('release')]
[doc("Copy the tag VERSION from github to origin. Use after the release workflow has published VERSION; running it again changes nothing.")]
release-tag VERSION:
    #!/usr/bin/env bash
    set -euo pipefail
    version={{quote(VERSION)}}
    repo=transpire-dev/allmyram
    refuse() { echo "release-tag: $*" >&2; exit 1; }
    num='(0|[1-9][0-9]*)'
    [[ $version =~ ^v$num\.$num\.$num(-beta\.[1-9][0-9]*)?$ ]] || refuse "$version is not vX.Y.Z or vX.Y.Z-beta.N (N starts at 1, no leading zeros)"
    on_github=$(git ls-remote --tags github "refs/tags/$version") || refuse "git ls-remote github failed"
    [[ -n $on_github ]] || refuse "tag $version is not on github; the release run pushes it when you approve publish. Find the run with: gh run list --repo $repo --workflow release.yml --limit 1"
    want=${on_github%%[[:space:]]*}
    if here=$(git rev-parse -q --verify "refs/tags/$version"); then
      [[ $here == "$want" ]] || refuse "the local tag $version is $here, not github's $want; see it with git show $version, and if it is not wanted delete it with git tag -d $version and run this again"
    else
      git fetch -q --no-tags github "refs/tags/$version:refs/tags/$version" || refuse "git fetch of $version from github failed"
    fi
    on_origin=$(git ls-remote --tags origin "refs/tags/$version") || refuse "git ls-remote origin failed"
    if [[ -n $on_origin ]]; then
      [[ ${on_origin%%[[:space:]]*} == "$want" ]] || refuse "origin has a different tag $version (${on_origin%%[[:space:]]*}, github has $want); a tag is never moved, so look at both before changing either"
      echo "release-tag: origin already has $version"
      exit 0
    fi
    git push -q origin "refs/tags/$version" || refuse "the push of $version to origin failed"
    echo "release-tag: pushed $version to origin"

# The release workflow publishes with GitHub's generated notes, a list of commits. The changelog's section says what
# changed for someone who runs allmyram, so it replaces them once the release exists. Links into docs/ are relative
# in CHANGELOG.md and would point nowhere from the releases page, so they are made links to the tagged tree.
[group('release')]
[doc("Set the GitHub release VERSION's notes to that version's section of CHANGELOG.md. Use after the release workflow has published VERSION.")]
release-notes VERSION:
    #!/usr/bin/env bash
    set -euo pipefail
    version={{quote(VERSION)}}
    repo=transpire-dev/allmyram
    refuse() { echo "release-notes: $*" >&2; exit 1; }
    notes=$(git show "$version:CHANGELOG.md" 2>/dev/null) || refuse "no CHANGELOG.md at tag $version"
    # The section runs from its "## VERSION" heading to the next "## " heading, without the heading itself.
    section=$(awk -v v="$version" '$1=="##" && $2==v {on=1; next} on && $1=="##" {exit} on' <<<"$notes")
    [[ -n ${section//[[:space:]]/} ]] || refuse "CHANGELOG.md at $version has no \"## $version\" section"
    draft=$(gh release view "$version" --repo "$repo" --json isDraft --jq .isDraft 2>/dev/null) ||
      refuse "cannot view release $version in $repo; has the release workflow published it?"
    [[ $draft == false ]] || refuse "release $version in $repo is still a draft"
    sed "s#](docs/#](https://github.com/$repo/blob/$version/docs/#g" <<<"$section" |
      gh release edit "$version" --repo "$repo" --notes-file - >/dev/null
    echo "release-notes: set the notes of $version from CHANGELOG.md"
