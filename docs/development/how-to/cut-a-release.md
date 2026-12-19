# How to cut a release

A release is a `vX.Y.Z` tag on main. Pushing the tag to GitHub starts the
release workflow (`.github/workflows/release.yml`), which builds, checks,
signs and publishes the binaries and the Mac app, Hoard, on the [releases
page](https://github.com/transpire-dev/allmyram/releases). Release builds
happen only in GitHub Actions. You need a clean checkout of main, `gh`
signed in to GitHub, and push access to both remotes: `github` (the public
repository, `transpire-dev/allmyram`) and `origin`.

The Mac app and the darwin `allmyram` are signed with Transpire LLC's
Developer ID certificate, and Apple notarizes the app. The keys live in the
repository's `release` environment on GitHub. Two jobs, `sign` and
`notarize`, use it, and each waits for your approval, so you must be at
GitHub twice during a release.

## Pick the version

While the version is 0.x:

- Raise the **minor** number (`v0.3.0` after `v0.2.4`) when a message
  between machines changes in a way an older node can't read. A new minor
  means upgrading every runner, sink and laptop.
- Raise the **patch** number (`v0.2.5` after `v0.2.4`) for anything else.

A version is used once. A pushed tag is never moved or deleted, so a
release that fails gets the next patch version.

## Rehearse first

Rehearse before the first release that changes how it is built or signed,
and whenever a key has been renewed. A rehearsal runs the whole workflow
but publishes nothing, even if you start it on a tag:

```sh
gh workflow run release.yml --repo transpire-dev/allmyram --ref main
gh run list --repo transpire-dev/allmyram --workflow release.yml --limit 1
```

The rehearsal builds the app as version 0.0.0 (the CLI keeps Go's
pseudo-version, or the `vX.Y.Z` tag when the commit has one), signs it, has Apple
notarize it as for a release, and leaves a `final` artifact on the run: the zip
`Hoard-rehearsal-<short sha>.zip` and the signed `allmyram`. The run stops
at `sign` and again at `notarize` until you approve them (see [Approve the
signing](#approve-the-signing)).

To check the result, use a Mac other than the one that built it, and
download with a browser, as an owner would, so that macOS quarantines the
download and Gatekeeper checks it:

1. Open the run's page on GitHub in Safari and download the `final`
   artifact from its Artifacts list.
2. Open it in Finder, if Safari has not already, then open the
   `Hoard-rehearsal-<short sha>.zip` inside it in Finder too. Finder keeps
   the quarantine on what it unpacks; `unzip` in Terminal may not. Check
   that it is there: type `xattr -p com.apple.quarantine ` in Terminal, drag
   the new `Hoard.app` onto the window and press Return. It prints a value.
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
```

The `chmod` is needed because a workflow artifact loses the executable
bit.

To rehearse a failure, start the run with the box `bad_notary_key` ticked:

```sh
gh workflow run release.yml --repo transpire-dev/allmyram --ref main -f bad_notary_key=true
```

`sign` then submits with a notary key ID that does not exist, so the run
must stop at `sign`, and nothing may reach `notarize` or `final`.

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

    It refuses, and changes nothing, unless all of these hold:

    - the version has the form `vX.Y.Z`, with no leading zeros in the numbers;
    - the checkout is on main, with no uncommitted or untracked files;
    - `github`'s main is the checkout's HEAD;
    - the tag exists neither locally nor on `github` or `origin`;
    - a CI run on GitHub has passed on HEAD;
    - the release `vmimage-<ver>` for the image `internal/vmimage/vmimage.go`
      pins exists on GitHub, is not a draft, and has that image file, and the pinned `URL` is
      that file's download link in the release.

    Then it makes an annotated tag, pushes it to `github` and then
    `origin`, and prints the command that finds the release run.

4. Find the run, watch it, and approve the signing when it asks (see
   [Approve the signing](#approve-the-signing)):

    ```sh
    gh run list --repo transpire-dev/allmyram --workflow release.yml --limit 1
    gh run watch RUN_ID --repo transpire-dev/allmyram --exit-status
    ```

    `RUN_ID` is the number in the list's ID column. The run vets and tests
    the code, builds the linux/amd64 and darwin/arm64 binaries and Hoard,
    checks that each binary's version is the tag, signs the darwin binary
    and the app, has Apple notarize the app and staples its ticket, packages
    the tarballs, the app's zip and `SHA512SUMS`, attests their build
    provenance, and publishes the release as the latest. It creates the release as a draft and publishes it only once
    every file is uploaded, so a run that fails leaves at most a draft that
    nobody else sees.

5. Check the published release from a fresh directory:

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

6. Back in the checkout, replace the generated notes with the changelog's section:

    ```sh
    just release-notes vX.Y.Z
    ```

Then upgrade your machines: runners first, then the laptop. See [Upgrade a
runner](../../how-to/add-a-linux-runner.md#upgrade-a-runner), [Upgrade a Mac
runner](../../how-to/add-a-mac-runner.md#upgrade-a-mac-runner) and [Upgrade the
laptop](../../how-to/set-up-the-laptop.md#upgrade-the-laptop).

## Approve the signing

`sign` and `notarize` each stop with "Waiting" until you approve them. Open
the run on GitHub, choose Review deployments, tick `release` and approve.
Approve a run you started, and only one you recognize: approval hands the
signing keys to that run's code. You are asked once for `sign`, and again
for `notarize` after Apple has had the app for a while. Nobody else needs
to approve, and a run you don't approve does nothing but wait.

Apple usually accepts an app within minutes and sometimes takes much
longer. `notarize` gives up after 3 hours. If it does, the submission is
still with Apple: re-run only the failed jobs, which runs `notarize` and
`publish` against the same submission, so nothing is signed or submitted
twice:

```sh
gh run rerun RUN_ID --repo transpire-dev/allmyram --failed
```

You approve `notarize` again. Don't use a plain re-run for this; it would
sign and submit again.

## The certificate ends in January 2028

The Developer ID certificate ends 2028-01-16. A release signed before then
keeps working after, but the workflow can't sign with an expired
certificate. Before it ends, make a new Developer ID Application certificate
for Transpire LLC, replace the `release` environment's signing secrets with
it, and rehearse.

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

The tag stays where it is. Never move or delete a pushed tag.

- If the run failed for a reason outside the code, such as a download that
  timed out, re-run it: `gh run rerun RUN_ID --repo
  transpire-dev/allmyram`. The re-run deletes the failed run's draft and
  starts over, and you approve `sign` and `notarize` again. If only
  `notarize` timed out, use `--failed` as in [Approve the
  signing](#approve-the-signing).
- If the code or the workflow needs a fix, fix it on main, push main to
  GitHub, and cut the next patch version: after a failed `v0.2.5`, release
  `v0.2.6`. Rename the changelog's `v0.2.5` section to `v0.2.6` in the same
  fix.
- If `just release` refused before pushing, nothing was tagged. Fix what it
  names and run it again with the same version.
- If the push to `github` failed, GitHub may still have taken the tag, for
  instance when the connection dropped after the push. Check with
  `git ls-remote --tags github vX.Y.Z`. If it lists the tag, the release
  is running: run `git push origin vX.Y.Z` and watch the run as in step 4.
  If it lists nothing, delete the local tag with `git tag -d vX.Y.Z`, then
  run `just release vX.Y.Z` again.
- If the push to `origin` failed after the push to `github` succeeded, the
  release is running. Run `git push origin vX.Y.Z` to finish.
