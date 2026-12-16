#!/usr/bin/env bash
# Tests for scripts/conventional.sh with a throwaway git repo.
# Run: make test/scripts
set -uo pipefail
script="$(cd "$(dirname "$0")" && pwd)/conventional.sh"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
fails=0
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX

ok()   { echo "ok   $1"; }
fail() { echo "FAIL $1: $2"; fails=$((fails+1)); }

# passes NAME TITLE / refuses NAME TITLE: the script on one PR title.
passes()  { if out="$(bash "$script" --title "$2" 2>&1)"; then ok "$1"; else fail "$1" "refused: $out"; fi; }
refuses() {
    out="$(bash "$script" --title "$2" 2>&1)"
    if [ $? -eq 1 ] && grep -qF "not a conventional commit (PR title): $2" <<<"$out"; then ok "$1"; else fail "$1" "passed or said: $out"; fi
}

passes  title-feat             "feat: add the thing"
passes  title-scope            "fix(store): close the rows (#12)"
passes  title-breaking         "feat!: drop the old flag"
passes  title-scope-breaking   "refactor(engine)!: one loop"
passes  title-git-revert       'Revert "feat: add the thing"'
refuses title-no-type          "Add the thing"
refuses title-unknown-type     "v2: the engine"
refuses title-capital-type     "Feat: add the thing"
refuses title-no-space         "feat:add the thing"
refuses title-no-subject       "feat: "
refuses title-empty-scope      "feat(): add the thing"
refuses title-shell-characters 'feat $(touch '"$tmp"'/pwned)'
[ -e "$tmp/pwned" ] && fail title-shell-characters "the title was run"

# A range: every commit that is not a merge is checked, and each bad one named.
repo="$tmp/repo"
git init -q -b main "$repo"
cd "$repo" || exit 1
git commit -q --allow-empty -m "not conventional, but before the range"
git switch -q -c work
git commit -q --allow-empty -m "feat: one"
git commit -q --allow-empty -m "Second thing"
git commit -q --allow-empty -m "fix(cli): three"
git switch -q -c side main; git commit -q --allow-empty -m "docs: side"
git switch -q work; git merge -q --no-ff -m "Merge branch 'side' into work" side

out="$(bash "$script" main..work 2>&1)"; code=$?
if [ $code -eq 1 ] && [ "$(grep -c '^not a conventional commit' <<<"$out")" -eq 1 ] && grep -q "): Second thing$" <<<"$out" && grep -q "AGENTS.md" <<<"$out"; then
    ok range-names-the-bad-commit
else
    fail range-names-the-bad-commit "exit $code: $out"
fi
git switch -q -c good main
git commit -q --allow-empty -m "chore: tidy"
if out="$(bash "$script" --title "chore: tidy" main..good 2>&1)" && [ -z "$out" ]; then ok range-and-title-pass; else fail range-and-title-pass "$out"; fi
out="$(bash "$script" --title "Tidy" main..good 2>&1)"
[ $? -eq 1 ] && ok good-range-bad-title || fail good-range-bad-title "$out"
out="$(bash "$script" no-such-ref..good 2>&1)"
[ $? -eq 2 ] && ok bad-range-is-an-error || fail bad-range-is-an-error "$out"

[ "$fails" -eq 0 ] || { echo "$fails failed"; exit 1; }
