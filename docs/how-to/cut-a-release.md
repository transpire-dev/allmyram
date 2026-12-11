# How to cut a release

A release is a `vX.Y.Z` tag on main. Pushing the tag to GitHub starts the
release workflow (`.github/workflows/release.yml`), which builds, checks
and publishes the binaries on the [releases
page](https://github.com/transpire-dev/allmyram/releases). Release builds
happen only in GitHub Actions. You need a clean checkout of main, `gh`
signed in to GitHub, and push access to both remotes: `github` (the public
repository, `transpire-dev/allmyram`) and `origin`.

## Pick the version

While the version is 0.x:

- Raise the **minor** number (`v0.3.0` after `v0.2.4`) when a message
  between machines changes in a way an older node can't read. A new minor
  means upgrading every runner, sink and laptop.
- Raise the **patch** number (`v0.2.5` after `v0.2.4`) for anything else.

A version is used once. A pushed tag is never moved or deleted, so a
release that fails gets the next patch version.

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

4. Find the run and watch it:

    ```sh
    gh run list --repo transpire-dev/allmyram --workflow release.yml --limit 1
    gh run watch RUN_ID --repo transpire-dev/allmyram --exit-status
    ```

    `RUN_ID` is the number in the list's ID column. The run vets and tests
    the code, builds the linux/amd64 and darwin/arm64 binaries, checks that
    each one's version is the tag, packages the tarballs and `SHA512SUMS`,
    attests the tarballs' build provenance, and publishes the release as
    the latest. It creates the release as a draft and publishes it only once
    every file is uploaded, so a run that fails leaves at most a draft that
    nobody else sees.

5. Check the published release from a fresh directory:

    ```sh
    gh release download vX.Y.Z --repo transpire-dev/allmyram
    shasum -a 512 -c SHA512SUMS
    gh attestation verify allmyram-vX.Y.Z-linux-amd64.tar.gz --repo transpire-dev/allmyram
    gh attestation verify allmyram-vX.Y.Z-darwin-arm64.tar.gz --repo transpire-dev/allmyram
    ```

    The release holds `allmyram-vX.Y.Z-linux-amd64.tar.gz` (`allmyram` and
    `allmyram-warden`), `allmyram-vX.Y.Z-darwin-arm64.tar.gz` (`allmyram`)
    and `SHA512SUMS`. Both tarballs should check `OK` and verify.

6. Back in the checkout, replace the generated notes with the changelog's section:

    ```sh
    just release-notes vX.Y.Z
    ```

Then upgrade your machines: runners first, then the laptop. See [Upgrade a
runner](add-a-linux-runner.md#upgrade-a-runner), [Upgrade a Mac
runner](add-a-mac-runner.md#upgrade-a-mac-runner) and [Upgrade the
laptop](set-up-the-laptop.md#upgrade-the-laptop).

## If the release fails

The tag stays where it is. Never move or delete a pushed tag.

- If the run failed for a reason outside the code, such as a download that
  timed out, re-run it: `gh run rerun RUN_ID --repo
  transpire-dev/allmyram`. The re-run deletes the failed run's draft and
  starts over.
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
