#!/usr/bin/env bash
# Checks that commit subjects and a PR title are Conventional Commits:
#   type(scope)!: subject      with (scope) and ! optional
# Usage: conventional.sh [--title "<PR title>"] [<git range>]
# It reads the subjects of the range's commits, merge commits left out. A
# subject that git wrote itself (Revert "...") passes. It prints each
# subject that fails and exits 1 if any did.
# Run by CI on every pull request, and by hand: scripts/conventional.sh origin/main..HEAD
set -uo pipefail
types='feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert'
pattern="^($types)(\([^()]+\))?!?: [^ ]"
bad=0
check() { # what, subject
    if [[ $2 =~ $pattern || $2 == 'Revert "'* ]]; then
        return
    fi
    echo "not a conventional commit ($1): $2"
    bad=1
}
range=""
while [ $# -gt 0 ]; do
    case "$1" in
    --title) [ $# -ge 2 ] || { echo "conventional.sh: --title needs a value" >&2; exit 2; }
        check "PR title" "$2"; shift 2 ;;
    *) range="$1"; shift ;;
    esac
done
if [ -n "$range" ]; then
    subjects="$(git log --no-merges --format='%h %s' "$range")" || exit 2
    while IFS= read -r line; do
        [ -n "$line" ] && check "commit ${line%% *}" "${line#* }"
    done <<<"$subjects"
fi
if [ "$bad" -ne 0 ]; then
    echo "Write it as type(scope): subject, with a type of ${types//|/, }. See AGENTS.md, \"Commits and PRs\"."
    exit 1
fi
