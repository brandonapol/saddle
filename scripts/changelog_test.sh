#!/usr/bin/env bash
# Tests for scripts/changelog.sh with a throwaway git repo and a fake gh.
# Run: make test/scripts
set -uo pipefail
script="$(cd "$(dirname "$0")" && pwd)/changelog.sh"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
fails=0
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_PREFIX

ok()   { echo "ok   $1"; }
fail() { echo "FAIL $1: $2"; fails=$((fails+1)); }

# A repo whose tag v0.1.0 was made at 2026-12-01T10:00:00Z.
repo="$tmp/repo"
git init -q -b main "$repo"
cd "$repo" || exit 1
echo 1 >f; git add f
GIT_COMMITTER_DATE="2026-12-01T10:00:00Z" GIT_AUTHOR_DATE="2026-12-01T10:00:00Z" git commit -qm one
git tag -a v0.1.0 -m v0.1.0

# The fake gh prints what the script's --jq would: number, mergedAt, labels, title.
gh="$tmp/gh"
cat >"$gh" <<'EOF'
#!/usr/bin/env bash
echo "$*" >>"$GH_LOG"
[ -n "${GH_FAIL:-}" ] && exit 1
printf '%s\t%s\t%s\t%s\n' \
    7  2026-11-30T09:00:00Z ""                     "feat: before the tag, so left out" \
    30 2026-12-02T09:00:00Z ""                     "v2: the engine (#968)" \
    12 2026-12-01T11:00:00Z "bug"                  "store: a lost update" \
    11 2026-12-01T10:00:01Z ""                     "feat(cli): a new flag" \
    15 2026-12-01T12:00:00Z "documentation,bug"    "docs: the glossary" \
    16 2026-12-01T12:00:00Z ""                     "fix!: drop the old flag" \
    17 2026-12-01T12:00:00Z "breaking,enhancement" "Cutover: the rewrite becomes saddle" \
    18 2026-12-01T12:00:00Z "dependencies"         "bump the go-dependencies group" \
    19 2026-12-01T12:00:00Z ""                     "perf: fewer queries 🤖 Generated with [Claude Code](https://claude.com)" \
    20 2026-12-01T12:00:00Z ""                     "Plain title Co-Authored-By: Claude <x@y>"
EOF
chmod +x "$gh"
export CHANGELOG_GH="$gh" CHANGELOG_FILE="$tmp/CHANGELOG.md" GH_LOG="$tmp/gh.log"

want='## v0.2.0 (2026-12-05)

### Breaking changes

- drop the old flag (#16)
- Cutover: the rewrite becomes saddle (#17)

### Features

- a new flag (#11)

### Fixes

- a lost update (#12)

### Performance

- fewer queries (#19)

### Documentation

- the glossary (#15)

### Build and CI

- bump the go-dependencies group (#18)

### Other changes

- Plain title (#20)
- the engine (#968) (#30)'

out="$(bash "$script" --version v0.2.0 --date 2026-12-05 2>&1)"; rc=$?
[ $rc -eq 0 ] && [ "$out" = "$want" ] && [ ! -e "$CHANGELOG_FILE" ] \
    && ok prints-grouped-section || fail prints-grouped-section "rc=$rc
$out"
grep -q -- "--state merged --base main" "$GH_LOG" && ok asks-gh-for-merged-prs || fail asks-gh-for-merged-prs "$(cat "$GH_LOG")"
grep -qi "claude\|co-authored" <<<"$out" && fail no-attribution "$out" || ok no-attribution

# --write into a changelog that has an older section: newest first, the old one untouched.
printf '# Changelog\n\nIntro.\n\n## v0.1.0 (2026-12-01)\n\n### Fixes\n\n- old (#1)\n' >"$CHANGELOG_FILE"
out="$(bash "$script" --version v0.2.0 --date 2026-12-05 --write 2>&1)"; rc=$?
[ $rc -eq 0 ] && grep -q "Added v0.2.0 (9 PRs)" <<<"$out" \
    && [ "$(grep -n '^## ' "$CHANGELOG_FILE" | tr '\n' ' ')" = "5:## v0.2.0 (2026-12-05) 37:## v0.1.0 (2026-12-01) " ] \
    && [ "$(tail -5 "$CHANGELOG_FILE")" = "$(printf '## v0.1.0 (2026-12-01)\n\n### Fixes\n\n- old (#1)')" ] \
    && [ "$(head -3 "$CHANGELOG_FILE")" = "$(printf '# Changelog\n\nIntro.')" ] \
    && ok write-inserts-newest-first || fail write-inserts-newest-first "rc=$rc $out
$(grep -n '^## ' "$CHANGELOG_FILE")"

before="$(cat "$CHANGELOG_FILE")"
out="$(bash "$script" --version v0.2.0 --write 2>&1)"; rc=$?
[ $rc -ne 0 ] && grep -q "already has a section for v0.2.0" <<<"$out" && [ "$(cat "$CHANGELOG_FILE")" = "$before" ] \
    && ok write-refuses-a-second-section || fail write-refuses-a-second-section "rc=$rc $out"

out="$(bash "$script" --extract v0.1.0 2>&1)"; rc=$?
[ $rc -eq 0 ] && [ "$out" = "$(printf '### Fixes\n\n- old (#1)')" ] && ok extract || fail extract "rc=$rc $out"
out="$(bash "$script" --extract v9.9.9 2>&1)"; rc=$?
[ $rc -ne 0 ] && grep -q "no section for v9.9.9" <<<"$out" && ok extract-missing || fail extract-missing "rc=$rc $out"

# With no file, --write starts one with the header.
rm -f "$CHANGELOG_FILE"
out="$(bash "$script" --version v0.2.0 --date 2026-12-05 --write 2>&1)"; rc=$?
[ $rc -eq 0 ] && [ "$(head -1 "$CHANGELOG_FILE")" = "# Changelog" ] && grep -q "^## v0.2.0 (2026-12-05)$" "$CHANGELOG_FILE" \
    && ok write-starts-a-file || fail write-starts-a-file "rc=$rc $out"

# --since names another tag; with no tag at all every merged PR is listed.
out="$(bash "$script" --version v0.2.0 --since v0.1.0 --date 2026-12-05 2>&1)"
[ "$out" = "$want" ] && ok since-names-the-tag || fail since-names-the-tag "$out"
git tag -d v0.1.0 >/dev/null
out="$(bash "$script" --version v0.2.0 --date 2026-12-05 2>&1)"
grep -q "before the tag, so left out (#7)" <<<"$out" && ok no-tag-lists-everything || fail no-tag-lists-everything "$out"

out="$(bash "$script" --version 0.2.0 2>&1)"; rc=$?
[ $rc -ne 0 ] && grep -q "must be a tag like v0.2.0" <<<"$out" && ok bad-version || fail bad-version "rc=$rc $out"
out="$(GH_FAIL=1 bash "$script" --version v0.2.0 2>&1)"; rc=$?
[ $rc -ne 0 ] && grep -q "gh pr list failed" <<<"$out" && ok gh-failure-is-an-error || fail gh-failure-is-an-error "rc=$rc $out"

exit $((fails > 0))
