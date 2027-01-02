# Release Process

This document describes how to publish a new release of LLM Proxy, including Docker images, Helm charts, and the GitHub release created for production-ready tags.

## Overview

Releases are automated through GitHub Actions workflows that trigger on git tags:

- **Version tags** (`v*`): Build Docker images and publish Helm charts for a semver tag
- **Stable tags** (`v*-stable`): Run release validation and create a GitHub release with generated release notes for an already-published version tag

## Published Addresses

| Version | Image | Chart |
|---|---|---|
| 0.1.0 to 0.1.3 | `ghcr.io/sofatutor/llm-proxy` | `oci://ghcr.io/sofatutor/charts/llm-proxy` |
| 0.1.4 and 0.2.0 | `ghcr.io/mfittko/g-way` | `oci://ghcr.io/mfittko/charts/llm-proxy` |
| After 0.2.0 | `ghcr.io/mfittko/gway` | `oci://ghcr.io/mfittko/charts/llm-proxy` |

For a chart up to 0.2.0, set `image.tag` to the version without `v`, because the default tag of these charts does not exist in the registry.

## Creating a Release

### 1. Prepare the Release

Before you start the release PR, update the built-in price list with its own pull request. The script needs `curl`, `jq` and network access:

```bash
make update-model-prices
git diff internal/proxy/model_prices.json
```

Check each changed price in the diff against the price page of the provider. If the script fails, the old file stays. Run it again, or release with the old file.

Then check the built-in list of OpenAI models. These commands print the models that are new in the price list since the last release, with their prices:

```bash
git fetch origin --tags
git show "$(git describe --tags --abbrev=0 origin/main)":internal/proxy/model_prices.json |
  jq -r --slurpfile new internal/proxy/model_prices.json \
    '.models as $old | $new[0].models | to_entries[] | select($old[.key] | not) | "\(.key) \(.value | tojson)"'
```

No output means that the price list has no new model. If git prints an error, the comparison did not run.

Compare the new general models of OpenAI with the built-in list, and ask the operator which ones to add, because a new model can be expensive. The list is in two places that must stay equal: `param_whitelist` in `config/api_providers.yaml` and `fallbackAPIConfig` in `internal/server/server.go`. Add exact names and no patterns. Also update the table in [Fallback Behavior](guides/api-configuration.md#fallback-behavior). Merge a change to the list with its own pull request, including a file in `changes/`, before you start the release PR.

Before you create the tag, move the entries from `changes/` into `CHANGELOG.md` with a release PR. Start its branch from the current `origin/main`, and run the script from the root of the repository:

```bash
git fetch origin
git switch -c <release branch> origin/main
scripts/assemble-changelog.sh v1.2.3
```

The script checks all files in `changes/`. It then adds a section with the version and the date of the day, for example `## v1.2.3 (January 31, 2027)`, above the newest version and deletes the files. [changes/README.md](../changes/README.md) describes the format of the files. The release branch adds no file to `changes/`.

Edit the new section by hand only after the last run of the script. If the tag follows on another day, correct the date.

Before you merge the release PR, check that `changes/` contains only `README.md` on the release branch. Start again on a new branch in these cases:

- The script stopped early, for example after a crash. If the version is already in `CHANGELOG.md`, the script refuses to run again.
- A merge of `main` brought a new file into `changes/`.

If a release PR is open, close it. These commands discard all uncommitted changes and start again:

```bash
git fetch origin
git switch --discard-changes -c <new release branch> origin/main
scripts/assemble-changelog.sh v1.2.3
```

A file that reaches `main` after the merge of the release PR stays in `changes/` for the next version. If the tag contains its change, move the entry into the section by hand and delete the file, in a PR before the tag.

Ensure all changes are merged to `main` and tests pass:

```bash
# Update your local main branch
git checkout main
git pull origin main

# Verify all tests pass
make test
make lint
```

### 2. Choose the Correct Tag Type

The repository uses two tag classes:

- `vMAJOR.MINOR.PATCH`: a valid version tag that publishes build artifacts, but does **not** create a GitHub release.
- `vMAJOR.MINOR.PATCH-stable`: a production-eligible stable tag that creates a GitHub release after validation passes.

Tags matching the `v*` trigger but outside these formats fail the release validation workflow with a clear error. Tags outside the `v*` family are ignored by the release workflow.

Examples:

- Valid: `v1.4.0`
- Valid: `v1.4.0-stable`
- Invalid: `1.4.0`
- Invalid: `v1.4`
- Invalid: `v1.4.0stable`
- Invalid: `v1.4.0-rc1`

Any suffix other than `-stable` is invalid for this workflow, including `-rc1`, `-beta`, and `-alpha`.

### 3. Create and Push a Tag

Use semantic versioning (for example `v1.0.0` during release preparation, then `v1.0.0-stable` once the release is approved):

```bash
# Create an annotated tag
VERSION="1.0.0"
git tag -a "v${VERSION}" -m "Release v${VERSION}"

# Push the tag to GitHub
git push origin "v${VERSION}"
```

For the stable release cutover:

```bash
# Promote the validated version tag to a production release
VERSION="1.0.0"
git tag -a "v${VERSION}-stable" "v${VERSION}^{}" -m "Stable release v${VERSION}"
git push origin "v${VERSION}-stable"
```

This ensures the stable tag points at the exact commit that produced the version-tag artifacts.

### 4. Automated Workflows

Pushing a tag triggers automated workflows:

#### Docker Workflow (`.github/workflows/docker.yml`)
- Builds multi-arch images (`linux/amd64`, `linux/arm64`)
- Publishes to `ghcr.io/mfittko/gway` with tags:
  - `1.0.0` (exact version)
  - `1.0` (major.minor)
  - `sha-xxxxxxx` (git commit SHA)
  - `latest` (each version tag, and each push to `main` after the smoke test)
- Ignores stable tags so production cutover does not republish artifacts

#### Helm Chart Workflow (`.github/workflows/helm-publish.yml`)
- Updates `Chart.yaml` version and appVersion to the version of the git tag, both without `v`
- Runs `helm lint` and validation tests
- Packages the chart
- Publishes to `oci://ghcr.io/mfittko/charts/llm-proxy` as version `1.0.0`
- Ignores stable tags so production cutover reuses the previously published chart

#### Release Workflow (`.github/workflows/release.yml`)
- Validates that the tag matches either `vMAJOR.MINOR.PATCH` or `vMAJOR.MINOR.PATCH-stable`
- Rejects invalid stable-like tags such as `v1.0-stable`
- Skips GitHub release creation for plain `vMAJOR.MINOR.PATCH` tags
- Runs `make build`, `make lint`, and `make test` before creating a release for `vMAJOR.MINOR.PATCH-stable`
- Creates the GitHub release with generated release notes for stable tags
- Uses GitHub CLI with the built-in workflow token, so the workflow stays compatible with organizations that block third-party actions
- Uses the full stable tag name in the release title and never forces every stable release to become the repository latest release

### 5. Verify the Release

After the workflows complete (check GitHub Actions), verify:

#### Docker Image
```bash
# Pull the image
docker pull ghcr.io/mfittko/gway:1.0.0

# Verify it runs
docker run --rm ghcr.io/mfittko/gway:1.0.0 --help
```

Read the version of a running program on `/health`:

```bash
# Proxy
curl -s http://localhost:8080/health | jq -r .version

# Admin UI
curl -s http://localhost:8081/health | jq -r .admin.version
```

An image of a version tag reports the version without `v`, for example `1.0.0`. An image of `main` reports `main`, and a program from `make build` reports `dev`. Images up to 0.4.0 always report `0.1.0`. For these images, use the image tag to find the version.

#### Helm Chart

You can view available chart versions in the GitHub Container Registry UI at https://github.com/mfittko/gway/pkgs/container/charts%2Fllm-proxy, or verify a specific version exists:

```bash
# Pull the chart
helm pull oci://ghcr.io/mfittko/charts/llm-proxy --version 1.0.0

# Verify the chart
helm show chart oci://ghcr.io/mfittko/charts/llm-proxy --version 1.0.0
```

#### GitHub Release

For stable tags, verify that GitHub created the release automatically and generated release notes:

1. Open https://github.com/mfittko/gway/releases
2. Confirm there is a release for `v1.0.0-stable`
3. Confirm the release notes were generated and summarize the merged changes

### 6. Release Checklist

Use this checklist for every production release:

1. Merge approved changes to `main`
2. Check the built-in list of OpenAI models as described in [Prepare the Release](#1-prepare-the-release)
3. Run `scripts/assemble-changelog.sh vMAJOR.MINOR.PATCH` on a new release branch, check that `changes/` contains only `README.md`, and merge the release PR
4. Run `make build`, `make lint`, and `make test` locally
5. Push a version tag `vMAJOR.MINOR.PATCH` and confirm artifact workflows complete
6. Push the corresponding stable tag `vMAJOR.MINOR.PATCH-stable` on the version tag's commit
7. Confirm `.github/workflows/release.yml` succeeds
8. Confirm the GitHub release exists and includes generated release notes
9. Record the successful stable-tag run and any invalid-tag rejection run in the issue or release notes

## Versioning Strategy

We follow [Semantic Versioning 2.0.0](https://semver.org/):

- **MAJOR** version (v1.0.0 → v2.0.0): Incompatible API changes
- **MINOR** version (v1.0.0 → v1.1.0): New functionality, backwards-compatible
- **PATCH** version (v1.0.0 → v1.0.1): Bug fixes, backwards-compatible

The stable production contract is layered on top of semver:

- `v1.2.3` means “build and publish artifacts for version `1.2.3`”
- `v1.2.3-stable` means “this exact version is approved for production and must create a GitHub release”

### Helm Chart Versioning

The Helm chart version matches the application version. When you push a tag `v1.2.3`:

- Chart `version` is set to `1.2.3`
- Chart `appVersion` is set to `1.2.3`
- The default image tag is `1.2.3`

The default `image.repository` in `values.yaml` is `llm-proxy`, which is no registry address. Each installation must set `image.repository` to `ghcr.io/mfittko/gway`.

## Troubleshooting

### Workflow Fails to Publish

Check the GitHub Actions logs for errors:
- https://github.com/mfittko/gway/actions

Common issues:
- Missing `packages: write` permission (should be set in workflow)
- Tag doesn't match the allowed patterns `vMAJOR.MINOR.PATCH` or `vMAJOR.MINOR.PATCH-stable`
- Chart dependencies not building (workflow uses `helm dependency build`)
- Stable tag failed local-equivalent validation (`make build`, `make lint`, `make test`)
- Organization policy blocks third-party GitHub Actions; the release workflow avoids this by using `gh release create` with `GH_TOKEN`

### Chart Not Found in GHCR

Charts are published to the registry of the user `mfittko`, under `charts`:
- Correct: `oci://ghcr.io/mfittko/charts/llm-proxy`
- Incorrect: `oci://ghcr.io/mfittko/gway` (this is the address of the image)

### Version Mismatch

If the chart version doesn't match the tag:
1. Check the workflow logs to see what version was extracted
2. Ensure tag follows `v1.2.3` or `v1.2.3-stable`
3. Re-run the workflow or delete and recreate the tag

## Rolling Back a Release

For a version up to 0.2.0, take the image address, the chart address and the `image.tag` setting from [Published Addresses](#published-addresses).

If you need to roll back:

1. **Docker**: Users can pull previous versions:
   ```bash
   docker pull ghcr.io/mfittko/gway:1.0.0
   ```

2. **Helm**: Users can install previous chart versions:
   ```bash
   helm install llm-proxy oci://ghcr.io/mfittko/charts/llm-proxy --version 1.0.0 \
     --set image.repository=ghcr.io/mfittko/gway
   ```

3. **Delete the tag** (if release should not exist):
   ```bash
   git tag -d v1.0.1
   git push origin :refs/tags/v1.0.1
   ```
   Note: This doesn't remove already-published artifacts from GHCR.

## Future Improvements

See [docs/issues/backlog/phase-7-release-plan.md](issues/backlog/phase-7-release-plan.md) for follow-up enhancements beyond the stable-tag release contract.
