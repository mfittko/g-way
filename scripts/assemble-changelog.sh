#!/usr/bin/env bash
#
# Usage:
#   scripts/assemble-changelog.sh          Check the files in changes/.
#   scripts/assemble-changelog.sh v1.2.3   Check them, move their entries into CHANGELOG.md and delete them.
#
# changes/README.md describes the format.
set -euo pipefail
export LC_ALL=C.UTF-8

fail() {
  echo "Error: $*. Nothing was changed." >&2
  exit 1
}

version="${1:-}"
entry='^- [^[:space:]].* \(#[0-9]+(, #[0-9]+)*\)$'
files=()
changed="" added="" fixed=""

for file in changes/*; do
  [[ "$file" == changes/README.md ]] && continue
  [[ "$file" == *.md && -f "$file" && ! -L "$file" ]] || fail "$file is not a regular .md file"
  section="" entries=""
  while IFS= read -r line || [[ -n "$line" ]]; do
    [[ -z "$line" ]] && continue
    if [[ -z "$section" ]]; then
      section=Changed
      if [[ "$line" =~ ^###\ (Added|Changed|Fixed)$ ]]; then
        section="${BASH_REMATCH[1]}"
        continue
      fi
    fi
    [[ "$line" =~ $entry ]] || fail "$file: this line is not '- <effect> (#<number>)': $line"
    [[ "$line" != "- **"* && "$line" != "- __"* ]] || fail "$file: this entry starts with bold text: $line"
    ((${#line} <= 200)) || fail "$file: this entry has ${#line} characters, the limit is 200: $line"
    entries+="$line"$'\n'
  done <"$file"
  [[ -n "$entries" ]] || fail "$file has no entry"
  case "$section" in
    Changed) changed+="$entries" ;;
    Added) added+="$entries" ;;
    Fixed) fixed+="$entries" ;;
  esac
  files+=("$file")
done

[[ -n "$version" ]] || exit 0
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "$version is not a version such as v1.2.3"
! grep -qE "^## $version( |\$)" CHANGELOG.md || fail "CHANGELOG.md already has the heading $version, see docs/release-process.md"
! grep -q '^## Unreleased' CHANGELOG.md || fail "CHANGELOG.md has a section Unreleased, move its entries to changes/"
((${#files[@]} > 0)) || fail "changes/ has no entry"
first="$(grep -n -m1 '^## ' CHANGELOG.md | cut -d: -f1)" || fail "CHANGELOG.md has no version heading"

{
  head -n "$((first - 1))" CHANGELOG.md
  printf '## %s (%s)\n\n' "$version" "$(date +'%B %d, %Y')"
  [[ -z "$changed" ]] || printf '### Changed\n\n%s\n' "$changed"
  [[ -z "$added" ]] || printf '### Added\n\n%s\n' "$added"
  [[ -z "$fixed" ]] || printf '### Fixed\n\n%s\n' "$fixed"
  tail -n "+$first" CHANGELOG.md
} >CHANGELOG.md.tmp
mv CHANGELOG.md.tmp CHANGELOG.md
rm "${files[@]}"
