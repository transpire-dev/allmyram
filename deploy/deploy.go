// Package deploy carries what a Mac runner's VM is built from inside the
// allmyram binary, so the binary that is signed and notarized is the whole of
// what the VM installs, apart from gVisor, which is too big to carry and is
// pinned by hash instead (see internal/vmpayload). go:embed reaches only
// files at or below its package's directory, hence this package here.
package deploy

import "embed"

// Linux holds install.sh and the files of deploy/linux that install.sh --vm
// reads from beside itself, and nothing else: each file here is part of the
// VM's build hash, so a file the VM doesn't use would rebuild it for nothing.
// Its paths start with "linux/". vmpayload's tests check this list against
// install.sh.
//
//go:embed linux/install.sh
//go:embed linux/allmyram.slice linux/allmyram-egress.service linux/allmyram-warden.service linux/allmyram-proxy.service
//go:embed linux/egress.nft linux/05-allmyram-egress.conflist linux/containerd-cri-1.7.toml
var Linux embed.FS
