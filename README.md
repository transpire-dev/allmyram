# allmyram

Run development jobs on machines you already own and aren't using: a home server, a gaming desktop, a Mac mini. Each job runs sandboxed, with its output streamed back as if it had run locally. There's no control plane and no cluster to operate: your machines talk over [tailcat](https://github.com/tailscale/tailcat), authenticated by one root key on your laptop.

Runners are Debian 13 hosts and Apple-silicon Macs. A Linux runner keeps job data in a directory you choose (`--data-dir`) and refuses or stops jobs when that disk runs low; the images it pulls stay in its own containerd's store under `/var/lib/allmyram`.

## Try it

You need:

- An Apple-silicon Mac with Touch ID, as the laptop you run jobs from.
- A machine to be a runner: a Debian 13 or Bazzite host (amd64) where you
  have `sudo`, or an Apple-silicon Mac, which can be the laptop itself.

You don't need a Tailscale account, though the machines talk over tailcat.

Then:

1. Download the newest `vX.Y.Z` release from the
   [releases page](https://github.com/transpire-dev/allmyram/releases). On
   the Mac, the easiest start is `Hoard-vX.Y.Z.zip`:
   [Hoard](docs/how-to/install-hoard.md) is a menu bar app that shows your
   runners and runs, and it installs the `allmyram` command too. Hoard needs
   macOS 15 or later; [Set up the laptop](docs/how-to/set-up-the-laptop.md#install-allmyram)
   has the steps for the command alone.
2. [Set up the laptop](docs/how-to/set-up-the-laptop.md).
3. Add a [Linux](docs/how-to/add-a-linux-runner.md) or
   [Mac](docs/how-to/add-a-mac-runner.md) runner.
4. [Run a job](docs/how-to/run-a-job.md), with `--runner` and the name you
   gave your runner. The guides' examples call theirs `smaug`; put your
   runner's name in its place.
5. If a coding agent such as Claude Code works in your checkouts, install
   the `using-allmyram` skill, which teaches it when and how to send work
   to your runners: run `allmyram link-skill`, or choose Install Agent
   Skill in Hoard's Settings. Releases after v0.1.4 have both. [Install
   the agent skill](docs/how-to/set-up-the-laptop.md#install-the-agent-skill)
   says where it goes, and what to do with an older release.

Something not working? Each guide ends with what to do when a step fails;
[Look after keys and machines](docs/how-to/look-after-keys-and-machines.md)
covers certificates and keys; and you can
[open an issue](https://github.com/transpire-dev/allmyram/issues/new/choose).

## Documentation

The documentation site lives at [docs.allmyram.org](https://docs.allmyram.org/) (source in [`docs/`](docs/index.md)):

- [How allmyram runs](docs/explanation/how-allmyram-runs.md) — one job end to end
- [Set up the laptop](docs/how-to/set-up-the-laptop.md) / [Install Hoard, the Mac app](docs/how-to/install-hoard.md)
- [Add a Linux runner](docs/how-to/add-a-linux-runner.md) / [Add a Mac runner](docs/how-to/add-a-mac-runner.md)
- [Run a job](docs/how-to/run-a-job.md)
- [CLI reference](docs/reference/cli.md)

## Building and testing

```sh
just vet
just test
just license-check
just docs-build
```

## Contributing and security

- See [CONTRIBUTING.md](CONTRIBUTING.md) for code and documentation guidelines.
- See [SECURITY.md](SECURITY.md) to report a security issue privately.

## License

Licensed under the [Apache License, Version 2.0](LICENSE).
