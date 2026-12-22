# Tag a release after its build is accepted: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A release's tag reaches a remote only after its notarized files have been accepted, and the rehearsal mode is gone.

**Architecture:** `just release vX.Y.Z` checks and then starts `release.yml` by hand with the version as an input. `build` tags locally in the runner so Go stamps the version; `publish`, behind an approval of its own, pushes the tag and publishes. `just release-tag` copies the tag from `github` to `origin`.

**Tech Stack:** GitHub Actions, bash in the justfile, `gh`.

**Spec:** `docs/superpowers/specs/2026-12-22-release-tag-after-build-design.md`

## Global Constraints

- Every action stays pinned to a commit, as now. `build` and `build-app` hold no secrets.
- `publish`'s environment holds no secrets; it must not be `release`.
- A tag is never moved or deleted. `publish` refuses when the tag exists on GitHub pointing anywhere but the run's commit.
- The run must be on `refs/heads/main`; `version` must match `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`.
- No GitHub repository setting is changed by the implementer. The new environment is named in the report for Gavin to create.
- Commit subjects `subsystem: imperative summary`; use the repo's `commit-messages` and `writing-docs` skills.

## Review Focus

- A run started with a version whose tag already exists on GitHub: refused in `build`, before anything is signed.
- `publish` re-run after it pushed the tag but failed to publish: continues (tag points at this commit), does not fail on "tag exists".
- `bad_notary_key: true`: never reaches `publish`; no tag pushed.
- main moves between start and `publish`: the tag is made on the run's commit (`GITHUB_SHA`), not on main's new head.
- `just release-tag` run twice, or before the run has published: second run changes nothing; before publish it refuses with what to do.

---

### Task 1: The workflow

**Files:**
- Modify: `.github/workflows/release.yml`

**Interfaces:**
- Produces: `workflow_dispatch` inputs `version` (string, required) and `bad_notary_key` (boolean, default false). The `final` artifact holds `Hoard-<version>.zip` and `allmyram`. `publish` runs in environment `publish` (name may change; say so).

- [ ] **Step 1:** Remove the `push: tags` trigger. Add the `version` input. Rewrite the header comment for the new flow.
- [ ] **Step 2:** In `build`, before vetting: fail unless `GITHUB_REF == refs/heads/main`, `version` matches the pattern, and `git ls-remote --tags origin "refs/tags/$version"` is empty. Then `git tag "$version"` (local, lightweight is enough for Go's stamping; check that it is). The version check requires exactly `$version`; delete the pseudo-version branch.
- [ ] **Step 3:** In `build-app`, the version is `${version#v}` always. In `sign`/`notarize`, the zip is `Hoard-$version.zip` always; remove every `rehearsal` branch.
- [ ] **Step 4:** `publish`: `needs: [build, notarize]`, `if: ${{ !inputs.bad_notary_key }}`, `environment: publish`. Replace `GITHUB_REF_NAME` with the input. Before packaging: if the tag exists on GitHub, require it to point at `GITHUB_SHA`, else make an annotated tag `allmyram $version` on `GITHUB_SHA` as `github-actions[bot]` and push it. Keep the draft-then-publish logic and `--verify-tag`.
- [ ] **Step 5:** Lint: run `actionlint` if available (`go run github.com/rhysd/actionlint/cmd/actionlint@latest` is acceptable for a one-off check; don't add it to the repo unless a recipe for it already exists). Extract each changed `run:` script and `bash -n` it.
- [ ] **Step 6:** Commit.

### Task 2: `just release` and `just release-tag`

**Files:**
- Modify: `justfile`
- Test: wherever `scripts/` tests live, if the recipe's logic is moved into a script; otherwise a dry run described below.

- [ ] **Step 1:** `release`: keep every check. Replace the tag-and-push tail with `gh workflow run release.yml --repo "$repo" --ref main -f version="$version"`, then print the `gh run list` command, that the run stops three times for approval, and `just release-tag $version` for afterwards. Update the recipe's comment and `[doc]`.
- [ ] **Step 2:** `release-tag VERSION`: refuse unless the tag exists on `github`; `git fetch github "refs/tags/$version:refs/tags/$version"` (refuse if a local tag of that name points elsewhere); if `origin` already has it at the same object, say so and exit 0; else `git push origin "$version"`.
- [ ] **Step 3:** Prove the refusals without touching a remote: in a scratch clone with `github` and `origin` pointed at local bare repos, run `release-tag` for the cases in Review Focus and record the output in the report. `release`'s final `gh workflow run` is not run.
- [ ] **Step 4:** Commit.

### Task 3: The release guide

**Files:**
- Modify: `docs/how-to/cut-a-release.md`, `CHANGELOG.md` (only if it records release-process changes; check earlier entries)

- [ ] **Step 1:** Rewrite for one path: start with `just release`, approve `sign`, approve `notarize`, check the `final` artifact on another Mac (keep the existing Gatekeeper steps, now about the real files), approve `publish` or cancel, `just release-tag`. A failed or cancelled run leaves no tag: say the same version can be tried again, and fix every sentence that says a failed release takes the next patch version. Say how to create the `publish` environment (required reviewer, main only, no secrets) as a one-time setup step.
- [ ] **Step 2:** `just docs-build` clean. Grep the docs for `rehears` and `0.0.0` and fix what describes the old flow (not dated archive records).
- [ ] **Step 3:** Commit.
