// Package deploy carries what a Mac runner's VM is built from inside the
// allmyram binary, so the binary that is signed and notarized is the whole of
// what the VM installs, apart from gVisor, which is too big to carry and is
// pinned by hash instead (see internal/vmpayload). go:embed reaches only
// files at or below its package's directory, hence this package here.
package deploy

import "embed"

// Linux is deploy/linux: install.sh and every file it installs from beside
// itself. Its paths start with "linux/".
//
//go:embed linux
var Linux embed.FS

// Payload is deploy/payload, which `just build-darwin` fills with the
// gzipped linux/arm64 builds payload/linux-arm64/allmyram.gz and
// payload/linux-arm64/allmyram-warden.gz. Without that build it holds only
// its README.
//
//go:embed payload
var Payload embed.FS
