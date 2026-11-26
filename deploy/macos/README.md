# deploy/macos

There is no install script for a Mac: `allmyram install` installs the
runner, and the LaunchAgent template it writes is
`cmd/allmyram/launchagent.plist.tmpl`.

The documentation site (`just docs-serve`) covers it:

- `docs/how-to/add-a-mac-runner.md`: install, upgrade, rejoin and remove a
  Mac runner.
- `docs/reference/mac-runner.md`: what the install sets up, the VM the
  runner keeps, and how the Linux setup inside it differs.
