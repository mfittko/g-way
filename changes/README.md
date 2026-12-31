# Changelog Files

A pull request adds its changelog entry as a new file in this directory and leaves `CHANGELOG.md` unchanged. At a release, `scripts/assemble-changelog.sh` moves all entries into `CHANGELOG.md` and deletes the files. The [release process](../docs/release-process.md#1-prepare-the-release) describes this step.

## When a PR needs a file

A PR needs a file when a person who uses, runs or contributes to the project notices the change. Other PRs need none. dev-loops can still print a changelog warning for such a PR. This warning needs no action.

## Name

The name is `changes/<issue or PR>-<short-name>.md`, for example `changes/92-changelog-files.md`. It does not start with a dot, because the script does not see such a file.

## Format

```markdown
### Added

- The chart can set a second host for the admin UI (#123)
```

- The first line can be `### Added`, `### Changed` or `### Fixed`. Without it, the section is Changed. A PR with entries for two sections adds two files.
- Each other line is one entry: `- <visible effect> (#<issue or PR>)`. Several numbers have the form `(#123, #124)`. Empty lines are allowed.
- An entry has at most 200 characters, no line break and no bold start.
- An entry that needs an action during the update starts with `Breaking: `.

## Long texts

An entry names only the effect. Write the steps of an update into the document in `docs/` that describes the setting or the feature, and link to it from the entry. The link starts at the root of the repository, because the entry moves into `CHANGELOG.md`:

```markdown
- Breaking: the chart needs a new image address, see [Upgrading](docs/deployment/helm.md#upgrading) (#123)
```

## Check

Run the script from the root of the repository. Without an argument, it only checks the files. The unit tests run the same check.

```bash
scripts/assemble-changelog.sh
```
