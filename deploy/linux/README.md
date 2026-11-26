# deploy/linux

The files `install.sh` installs on a Debian 13 runner: the script itself,
the systemd units, containerd's CRI config, the jobs' CNI network and nft
rules, and the sink's unit and DuckDB views (`sink.sql`).

The documentation site (`just docs-serve`) covers them:

- `docs/how-to/add-a-linux-runner.md`: install, upgrade, rejoin and remove a
  runner.
- `docs/how-to/collect-telemetry-with-a-sink.md`: run the sink and read
  its data with `sink.sql`.
- `docs/how-to/give-a-runner-a-gpu.md`: the warden's GPU section (beta).
- `docs/reference/linux-runner.md`: what the script sets up, its files,
  constraints and config.

A Mac runner's VM runs these units, egress rules and CNI network too,
built into its image (`deploy/vmimage`); `docs/reference/mac-runner.md` says
what differs there.

`move-to-zfs.sh`, `remove-spike.sh` and `dev-host.sh` explain themselves in
their headers.
