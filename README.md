# allmyram

Run development jobs on machines you already own and aren't using: a home server, a gaming desktop, a Mac mini. Each job runs sandboxed, with its output streamed back as if it had run locally. There's no control plane and no cluster to operate: your machines talk over [tailcat](https://github.com/tailscale/tailcat), authenticated by one root key on your laptop.

Runners are Debian 13 hosts and Apple-silicon Macs. A Linux runner keeps job data in a directory you choose (`--data-dir`) and refuses or stops jobs when that disk runs low; the images it pulls stay in its own containerd's store under `/var/lib/allmyram`.

## Documentation

The documentation site lives at [docs.allmyram.org](https://docs.allmyram.org/) (source in [`docs/`](docs/index.md)):

- [How allmyram runs](docs/explanation/how-allmyram-runs.md) — one job end to end
- [Set up the laptop](docs/how-to/set-up-the-laptop.md)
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
