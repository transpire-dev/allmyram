# Run the unit tests. Use after any code change.
test:
    go test ./...

# Vet all packages. Use before committing.
vet:
    go vet ./...

# Build both binaries for linux/amd64 into dist/linux-amd64/. Use to get binaries to run on a Linux host.
build-linux:
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/linux-amd64/ ./cmd/allmyram ./cmd/allmyram-warden

# Run PKG's integration tests on smaug (cross-compiled here, copied over, run there). Use for tests that need Linux and gVisor.
# The binary runs by its absolute path, as go test runs one: tests that hand
# themselves to git as its ssh (os.Args[0]) break on a relative path.
test-smaug PKG:
    mkdir -p dist/test
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test {{PKG}}
    ssh smaug "mkdir -p allmyram-test"
    scp dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test smaug:allmyram-test/
    ssh smaug "bash -c 'cd allmyram-test && ~/allmyram-test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test -test.v'"

# The desktop is set up by spike/install_bazzite_cri.sh and spike/install_bazzite_gpu.sh; containerd's socket is root's there.
# Run the warden's GPU integration tests on HOST (the Bazzite desktop) after changing how the warden runs GPU jobs. Asks for sudo there.
test-gpu HOST:
    mkdir -p dist/test
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags 'integration gpu' -o dist/test/warden-gpu.test ./internal/warden
    ssh {{HOST}} "mkdir -p allmyram-test"
    scp dist/test/warden-gpu.test {{HOST}}:allmyram-test/
    ssh -t {{HOST}} "sudo ./allmyram-test/warden-gpu.test -test.run GPU -test.v"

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
