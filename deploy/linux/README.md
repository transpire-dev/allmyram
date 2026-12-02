# deploy/linux

The templates `allmyram-warden install` renders on a Debian 13 or Bazzite
runner or sink: the systemd units, containerd's CRI config and gVisor's
flags, the jobs' CNI network and nft rules, and the sink's unit. They are
embedded in the `allmyram-warden` binary (`deploy/linux.go`) and filled in
by `internal/hostrender`, which the Mac runner's VM image build uses too.
`sink.sql` holds the DuckDB views for reading the sink's data.

`legacy/` holds the containerd 1.7 config that the retired `install.sh`
wrote, which install compares a migrating host's config with.

The documentation site (`just docs-serve`) covers them:

- `docs/how-to/add-a-linux-runner.md`: install, upgrade, rejoin, move a host
  set up by `install.sh`, and remove a runner.
- `docs/how-to/collect-telemetry-with-a-sink.md`: run the sink and read
  its data with `sink.sql`.
- `docs/how-to/give-a-runner-a-gpu.md`: the warden's GPU section (beta).
- `docs/reference/linux-runner.md`: what install sets up, its files,
  constraints and config, and `uninstall`.

A Mac runner's VM runs these units, egress rules and CNI network too,
built into its image (`deploy/vmimage`); `docs/reference/mac-runner.md` says
what differs there.

`move-to-zfs.sh`, `dev-host.sh` and `host-checksums.sh` explain themselves in
their headers.
