# Run the unit tests. Use after any code change.
test:
    go test ./...

# Vet all packages. Use before committing.
vet:
    go vet ./...

# Build both binaries for linux/amd64 into dist/linux-amd64/. Use to get binaries to run on a Linux host.
build-linux:
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/linux-amd64/ ./cmd/allmyram ./cmd/allmyram-helper

# Run PKG's integration tests on smaug (cross-compiled here, copied over, run there). Use for tests that need Linux and gVisor.
test-smaug PKG:
    mkdir -p dist/test
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test {{PKG}}
    ssh smaug "mkdir -p allmyram-test"
    scp dist/test/{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test smaug:allmyram-test/
    ssh smaug "bash -c 'cd allmyram-test && ./{{replace(trim_start_match(PKG, "./"), "/", "_")}}.test -test.v'"
