# Run the unit tests. Use after any code change.
test:
    go test ./...

# Vet all packages. Use before committing.
vet:
    go vet ./...

# Build both binaries for linux/amd64 into dist/linux-amd64/. Use to get binaries to run on a Linux host.
build-linux:
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/linux-amd64/ ./cmd/allmyram ./cmd/allmyram-warden

# Build allmyram for macOS (arm64) into dist/darwin-arm64/. Use to get the binary the Mac runner's LaunchAgent runs.
# It carries the VM's linux/arm64 allmyram and allmyram-warden, built and gzipped into deploy/payload/linux-arm64/
# first (gzip -n leaves out names and times, so the same build gives the same bytes). This binary is signed and
# notarized: -trimpath keeps the builder's paths out of it, so it doesn't depend on where the checkout is.
build-darwin:
    rm -rf deploy/payload/linux-arm64
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o deploy/payload/linux-arm64/ ./cmd/allmyram ./cmd/allmyram-warden
    gzip -9 -n deploy/payload/linux-arm64/allmyram deploy/payload/linux-arm64/allmyram-warden
    GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dist/darwin-arm64/ ./cmd/allmyram

# Build both binaries for linux/arm64 into dist/linux-arm64/. Use to debug the Mac runner's VM by hand; the runner
# itself takes them from its own binary (just build-darwin).
build-linux-arm64:
    GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o dist/linux-arm64/ ./cmd/allmyram ./cmd/allmyram-warden

# Run PKG's integration tests on smaug (cross-compiled here, copied over, run there). Use for tests that need Linux and gVisor.
test-smaug PKG:
    mkdir -p dist/test
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test {{PKG}}
    ssh smaug "mkdir -p allmyram-test"
    scp dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test smaug:allmyram-test/
    ssh smaug "bash -c 'cd allmyram-test && ./{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test -test.v'"

# The docs build runs zensical in its own tool environment through uvx, so the
# repo needs no Python project. zensical publishes no free-threaded wheels, so
# it asks for a GIL-enabled Python rather than whichever 3.14 uv finds first.
zensical := "uvx --python 3.14+gil --from 'zensical>=0.0.52' zensical"

# Build the documentation site (docs/ -> site/). Use before committing a docs change; fails on any warning, such as a broken link or a missing diagram file.
[group('docs')]
docs-build *ARGS:
    {{zensical}} build --clean --strict {{ARGS}}

# Serve the documentation site locally with live reload. Use while writing docs.
[group('docs')]
docs-serve *ARGS:
    {{zensical}} serve {{ARGS}}

# Run PKG's integration tests on this Mac against a real Lima VM. Use for limavm changes.
test-mac PKG:
    go test -tags integration -v {{PKG}}
