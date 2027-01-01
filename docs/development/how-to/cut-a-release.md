# How to cut a release

A release is a `vX.Y.Z` or `vX.Y.Z-beta.N` tag on main. `just release` starts the release
workflow (`.github/workflows/release.yml`) on main with the version, and
the workflow builds, checks, signs and notarizes the binaries and the Mac
app, Hoard, then waits for you to try them. Once you accept them, it tags
the commit and publishes the release on the [releases
page](https://github.com/transpire-dev/allmyram/releases). The tag reaches
GitHub only then, so a run that fails, or that you cancel, before you
approve `publish` leaves no tag and no release. Release builds happen only in GitHub Actions. You need a clean
checkout of main, `gh` signed in to GitHub, and push access to both
remotes: `github` (the public repository, `transpire-dev/allmyram`) and
`origin`.

The Mac app and the darwin `allmyram` are signed with Transpire LLC's
Developer ID certificate, and Apple notarizes the app. The keys live in the
repository's `release` environment on GitHub. Two jobs, `sign` and
`notarize`, use it, and each waits for your approval. The last job,
`publish`, waits for a third approval in the `publish` environment, which
holds no secrets. You must be at GitHub three times during a release.

## Set up the publish environment

Do this once, before the first release that uses it. The `publish`
environment needs you as its required reviewer, main as the only branch
that may use it, and no secrets or variables. These commands work pasted
into fish, bash or zsh; the first builds the request from your GitHub
user ID:

```sh
gh api user --jq '{reviewers: [{type: "User", id: .id}], deployment_branch_policy: {protected_branches: false, custom_branch_policies: true}}' |
  gh api --method PUT repos/transpire-dev/allmyram/environments/publish --input -
gh api --method POST repos/transpire-dev/allmyram/environments/publish/deployment-branch-policies -f name=main -f type=branch
```

As on `release`, repository admins, you included, can bypass the
required reviewer by default; the environment's settings page on GitHub
can turn that off.

Until it exists with a required reviewer, `build` stops every release run
at its start. GitHub makes an environment that a job names and that does
not exist yet, with no rules, so a missing `publish` environment would
publish without waiting.

The `release` environment's `v*` tag deployment rule is no longer used,
since a release runs on main. Removing it is your choice; to do so, find
its ID and delete it:

```sh
gh api repos/transpire-dev/allmyram/environments/release/deployment-branch-policies --jq '.branch_policies[] | select(.type == "tag") | "\(.id) \(.name)"'
gh api --method DELETE repos/transpire-dev/allmyram/environments/release/deployment-branch-policies/ID
```

## Pick the version

While the version is 0.x:

- Raise the **minor** number (`v0.3.0` after `v0.2.4`) when a message
  between machines changes in a way an older node can't read. A new minor
  means upgrading every runner, sink and laptop.
- Raise the **patch** number (`v0.2.5` after `v0.2.4`) for anything else.

For a beta, append `-beta.1` to the planned version. Use the full tag
such as `v0.2.0-beta.1` everywhere the steps below show `vX.Y.Z`,
including the changelog heading and download filenames. Increment the
beta number for each subsequent beta. GitHub marks these releases as
prereleases and keeps the latest stable release in place.

A version is used once its tag is on GitHub, because a pushed tag is never
moved or deleted. Until `publish` pushes it, the version is free: a run
that fails or is cancelled can be followed by another with the same
version.

## Steps

Before the steps, add the release's section to `CHANGELOG.md` at the top of
the repository and get it onto main: what changed for someone who runs
allmyram, with anything they must do before upgrading first.

1. Push main to GitHub:

    ```sh
    git push github main
    ```

    Wait for CI to pass on that commit on GitHub. `just release` checks it.

2. Make sure the Mac VM image that `internal/vmimage/vmimage.go` pins is
   published. If you built a new one, publish it with `just
   vm-image-publish` ([Build the Mac VM image](build-the-mac-vm-image.md)
   has the steps before it).

3. From the checkout, on main:

    ```sh
    just release vX.Y.Z
    ```

    It refuses, and starts nothing, unless all of these hold:

    - the version has the form `vX.Y.Z` or `vX.Y.Z-beta.N`, with no leading
      zeros and beta numbers starting at 1;
    - the checkout is on main, with no uncommitted or untracked files;
    - `github`'s main is the checkout's HEAD;
    - the tag exists neither locally nor on `github` or `origin`;
    - the CI and Mac workflows on GitHub have each passed on HEAD (a commit
      that changes nothing the Mac runs starts no Mac run; start one with
      `gh workflow run mac.yml --repo transpire-dev/allmyram --ref main`);
    - the release `vmimage-<ver>` for the image `internal/vmimage/vmimage.go`
      pins exists on GitHub, is not a draft, and has that image file, and the pinned `URL` is
      that file's download link in the release.

    Then it starts the release workflow on main with the version and the
    commit it checked, prints that commit and the command that finds the
    run. It makes and pushes no tag.

4. Find the run, watch it, and approve `sign` and then `notarize` when they
   ask (see [Approve the jobs](#approve-the-jobs)):

    ```sh
    gh run list --repo transpire-dev/allmyram --workflow release.yml --limit 1
    gh run watch RUN_ID --repo transpire-dev/allmyram --exit-status
    ```

    `RUN_ID` is the number in the list's ID column. The run's title,
    `Release vX.Y.Z at <commit>`, names its version and the full commit
    `just release` printed; check both before you approve anything. Each
    job that reads the version or commit (`build`, `build-app`, `notarize`
    and `publish`) first checks the version's form and that the run checked
    out that commit, and `sign` runs only after `build` and `build-app`
    pass, so if main moved before GitHub took the dispatch, the run stops
    before anything is built or signed, and you run `just release` again.
    The run checks that the tag is not on GitHub, then vets and tests
    the code, builds the linux/amd64 and darwin/arm64 binaries and Hoard,
    checks that each binary's version is exactly the version, signs the
    darwin binary and the app, has Apple notarize the app and staples its
    ticket. It leaves the app's zip, `Hoard-vX.Y.Z.zip`, and the signed
    `allmyram` as the run's `final` artifact, and stops at `publish`.

5. Try the `final` files as [Check the files before you
   publish](#check-the-files-before-you-publish) says. If they are good,
   approve `publish`. If not, cancel the run; nothing is tagged or
   published, and you can fix main and run `just release vX.Y.Z` again.

    `publish` pushes an annotated tag `vX.Y.Z` to `github` on the commit
    the run built, packages the tarballs, the app's zip and `SHA512SUMS`,
    attests their build provenance, and publishes the release as a
    prerelease for a beta or as latest otherwise. It creates the release as a draft and publishes it only once
    every file is uploaded, so a run that fails leaves at most a draft that
    nobody else sees.

6. Check the published release from a fresh directory:

    ```sh
    gh release download vX.Y.Z --repo transpire-dev/allmyram
    shasum -a 512 -c SHA512SUMS
    gh attestation verify allmyram-vX.Y.Z-linux-amd64.tar.gz --repo transpire-dev/allmyram
    gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram
    gh attestation verify Hoard-vX.Y.Z.zip --repo transpire-dev/allmyram
    ```

    The release holds `allmyram-vX.Y.Z-linux-amd64.tar.gz` (`allmyram` and
    `allmyram-warden`), `allmyram-vX.Y.Z-darwin-arm64.tar.gz` (`allmyram`),
    `Hoard-vX.Y.Z.zip` and `SHA512SUMS`. All three files should check `OK`
    and verify.

    Check Apple's side of the zip too. Unzip it and ask Gatekeeper about the
    app and the signature of the CLI inside it:

    ```sh
    unzip -q Hoard-vX.Y.Z.zip
    spctl --assess --type execute --verbose Hoard.app
    codesign --verify --strict --verbose=2 Hoard.app/Contents/Helpers/allmyram
    ```

    `spctl` should say `accepted` and `source=Notarized Developer ID`.

7. Back in the checkout, copy the tag to `origin`, which GitHub's runners
   can't reach, and replace the generated notes with the changelog's
   section:

    ```sh
    just release-tag vX.Y.Z
    just release-notes vX.Y.Z
    ```

    `just release-tag` fetches the tag from `github` and pushes the same
    tag to `origin`. It refuses while the tag is not on `github` yet, and
    changes nothing when `origin` already has it.

Then upgrade your machines: runners first, then the laptop. See [Upgrade a
runner](../../how-to/add-a-linux-runner.md#upgrade-a-runner), [Upgrade a Mac
runner](../../how-to/add-a-mac-runner.md#upgrade-a-mac-runner) and [Upgrade the
laptop](../../how-to/set-up-the-laptop.md#upgrade-the-laptop).

## Check the files before you publish

While the run waits at `publish`, try the files it will publish. Use a Mac
other than the one that built it, and download with a browser, as an owner
would, so that macOS quarantines the download and Gatekeeper checks it.
Moving the new Hoard to Applications replaces any Hoard there, and the
command it installs, so on a Mac you use, reinstall the published Hoard
afterwards if you cancel the run:

1. Open the run's page on GitHub in Safari and download the `final`
   artifact from its Artifacts list.
2. Open it in Finder, if Safari has not already, then open the
   `Hoard-vX.Y.Z.zip` inside it in Finder too. Finder keeps the quarantine
   on what it unpacks; `unzip` in Terminal may not. Check that it is
   there: type `xattr -p com.apple.quarantine ` in Terminal, drag the new
   `Hoard.app` onto the window and press Return. It prints a value.
3. If Settings has a path to another `allmyram`, choose Use Default first,
   so Hoard runs its own. Quit any Hoard that is running, then open the new
   one where it was unpacked, under Downloads. macOS should ask once to confirm opening
   an app downloaded from the Internet, naming the developer, Transpire
   LLC. It must not say that it cannot check the app for malicious
   software. Hoard's menu should say to move it to Applications, and
   `pgrep -fl AppTranslocation` should list Hoard and no `allmyram`.
4. Quit Hoard, move it to Applications in Finder, and open it from there.
   The message should be gone. On a Mac set up with `allmyram init`, Hoard
   should start its own `allmyram serve` and show the runs; on one that is
   not set up, serve cannot start, and that is expected.
5. Hoard's Settings button should install the command.

To try the signed `allmyram` alone in Terminal, `gh` is quicker; it does not
quarantine, so it checks the signature but not Gatekeeper:

```sh
gh run download RUN_ID --repo transpire-dev/allmyram --name final
chmod +x allmyram
codesign --verify --strict --verbose=2 allmyram
./allmyram --version
```

The `chmod` is needed because a workflow artifact loses the executable
bit. The first line of `--version` should be `allmyram vX.Y.Z`.

## Approve the jobs

`sign`, `notarize` and `publish` each stop with "Waiting" until you approve
them. Open the run on GitHub, choose Review deployments, tick the
environment it names (`release` for `sign` and `notarize`, `publish` for
`publish`) and approve. Approve a run you started, and only one you
recognize: approving `sign` or `notarize` hands the signing keys to that
run's code, and approving `publish` makes the release public. You are asked
once for `sign`, again for `notarize` after Apple has had the app for a
while, and a third time for `publish`. Nobody else needs to approve, and a
run you don't approve does nothing but wait.

Apple usually accepts an app within minutes and sometimes takes much
longer. `notarize` gives up after 3 hours. If it does, the submission is
still with Apple: re-run only the failed jobs, which runs `notarize` and
`publish` against the same submission, so nothing is signed or submitted
twice:

```sh
gh run rerun RUN_ID --repo transpire-dev/allmyram --failed
```

You approve `notarize` again. It uploads a new `final` artifact, and
`publish` runs again too, waiting for approval whether or not you had
approved it before. Check the new `final` as in [Check the files before
you publish](#check-the-files-before-you-publish) before you approve it.
Don't use a plain re-run for this; it would sign and submit again.

## Check that a failed notarization stops the run

To see the failure path work, start a run by hand with `bad_notary_key`
ticked, giving a version whose tag is on neither remote and the full SHA
of GitHub's main, which `git rev-parse github/main` prints after `git
fetch github`:

```sh
gh workflow run release.yml --repo transpire-dev/allmyram --ref main -f version=vX.Y.Z -f commit=FULL_SHA -f bad_notary_key=true
```

`sign` then submits with a notary key ID that does not exist, so the run
must stop at `sign`, and nothing may reach `notarize`, `final` or
`publish`. No tag is pushed, so the version is still free.

## The certificate ends in January 2028

The Developer ID certificate ends 2028-01-16. A release signed before then
keeps working after, but the workflow can't sign with an expired
certificate. Before it ends, make a new Developer ID Application certificate
for Transpire LLC and replace the `release` environment's signing secrets
with it. The next release's stop before `publish` is where you see the new
signature work.

Set the secrets from your own terminal, so that none of them passes through
a chat, a log or your shell history. Export the certificate with its key as
a `.p12`; `gh` asks for the password at its prompt:

```sh
base64 -i DeveloperID.p12 | gh secret set DEVELOPER_ID_P12 --env release -R transpire-dev/allmyram
gh secret set DEVELOPER_ID_P12_PASSWORD --env release -R transpire-dev/allmyram
gh secret set NOTARY_KEY --env release -R transpire-dev/allmyram < AuthKey_KEYID.p8
```

The last line is needed only if the App Store Connect API key is renewed as
well. Then set the new key's ID too, or the jobs send the new key under the
old ID:

```sh
gh variable set NOTARY_KEY_ID --env release -R transpire-dev/allmyram --body KEYID
```

## If the release fails

Until `publish` pushes the tag, nothing is spent. Never move or delete a
pushed tag.

- If `just release` refused, nothing started. Fix what it names and run it
  again with the same version.
- If `gh workflow run` failed, check with `gh run list --repo
  transpire-dev/allmyram --workflow release.yml --limit 1` whether a run
  started anyway before running `just release` again.
- If the run failed before `publish`, or you cancelled it before approving
  `publish`, there is no tag and no release. If the code or the workflow needs a fix, fix it on main,
  push main to GitHub, wait for CI, and run `just release vX.Y.Z` again
  with the same version. If the run failed for a reason outside the code,
  such as a download that timed out, re-run it: `gh run rerun RUN_ID --repo
  transpire-dev/allmyram`, and approve the jobs again. A re-run builds the
  same commit, even if main has moved. If only `notarize` timed out, use
  `--failed` as in [Approve the jobs](#approve-the-jobs).
- If `publish` failed or was cancelled, check whether it pushed the tag:
  `git ls-remote --tags github vX.Y.Z`. Either way, re-run it and approve
  it again: `gh run rerun RUN_ID --repo transpire-dev/allmyram --failed`
  after a failure, or after a cancel `gh run rerun --job JOB_ID --repo
  transpire-dev/allmyram`, with `publish`'s ID from `gh run view RUN_ID
  --repo transpire-dev/allmyram`. It finds the tag it pushed the first
  time, on the same commit, deletes any draft and starts the release over.
  Once the tag is on GitHub, a new run for that version is refused.
- If the tag is on GitHub but the release can't be finished from that run,
  the version is used. First ask what GitHub has: `gh release view v0.2.5
  --repo transpire-dev/allmyram --json isDraft --jq .isDraft`.
    - `false`: the release is out after all, perhaps from a job that
      failed after publishing. Carry on from step 6 of
      [Steps](#steps) to the end, so `just release-tag` and `just
      release-notes` still run.
    - `true`: delete the draft, which keeps the tag (`gh release delete
      v0.2.5 --repo transpire-dev/allmyram --yes`, without
      `--cleanup-tag`), then cut the next version as below.
    - `release not found`: `publish` pushed the tag and stopped before
      making the release. There is nothing to delete; cut the next
      version as below.
    - Anything else: GitHub did not answer the question. Find out why
      before changing anything.

    To cut the next version, fix main and release the next patch: after a
    failed `v0.2.5`, release `v0.2.6`. Rename the changelog's `v0.2.5`
    section to `v0.2.6` in the same fix. Run `just release-tag v0.2.5` too,
    so `origin` has the tag that `github` already has.
- If `just release-tag` refuses because a tag of that name differs locally
  or on `origin`, look at both with `git show` before changing anything;
  the one on `github` is the release.
