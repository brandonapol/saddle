#!/usr/bin/env bash
# Write a version's section of CHANGELOG.md from the pull requests merged
# since the last tag (docs/VERSIONING.md, "Tagging a version").
#
#   changelog.sh --version vX.Y.Z [--write] [--since TAG] [--base main] [--date YYYY-MM-DD]
#   changelog.sh --extract vX.Y.Z
#
# It lists the PRs merged into --base after --since was made (default: the
# newest v* tag; every merged PR when there is none) with gh, puts each under
# a heading by its labels, else by the prefix of its title, and prints the
# section. --write adds it to CHANGELOG.md at the top of the repo, newest
# first, and refuses a version that already has one. --extract prints a
# version's section without its heading.
#
# A prefix such as "fix(store):" or "v2:" is taken off each entry. AI
# co-author and "Generated with" text never gets in.
#
# Overrides (used by tests): CHANGELOG_FILE (the file to read and write),
# CHANGELOG_GH (the gh binary).
set -euo pipefail

die() { echo "changelog: $*" >&2; exit 1; }

version="" since="" base="main" date="" extract="" write=0
while [ $# -gt 0 ]; do
    case "$1" in
        --version) version="${2:-}"; shift 2 ;;
        --since)   since="${2:-}"; shift 2 ;;
        --base)    base="${2:-}"; shift 2 ;;
        --date)    date="${2:-}"; shift 2 ;;
        --extract) extract="${2:-}"; shift 2 ;;
        --write)   write=1; shift ;;
        *) die "unknown argument '$1' (usage: changelog.sh --version vX.Y.Z [--write] | --extract vX.Y.Z)" ;;
    esac
done

top="$(git rev-parse --show-toplevel 2>/dev/null)" || die "not inside a git checkout"
file="${CHANGELOG_FILE:-$top/CHANGELOG.md}"
gh="${CHANGELOG_GH:-gh}"

# section_of VERSION prints the body of that version's section, or fails.
section_of() {
    [ -f "$file" ] || return 1
    awk -v v="$1" '
        index($0, "## ") == 1 { if (on) exit; on = ($0 == "## " v || index($0, "## " v " ") == 1); if (on) found = 1; next }
        on { lines[++n] = $0 }
        END {
            if (!found) exit 1
            while (n > 0 && lines[n] ~ /^[[:space:]]*$/) n--
            s = 1; while (s <= n && lines[s] ~ /^[[:space:]]*$/) s++
            for (i = s; i <= n; i++) print lines[i]
        }' "$file"
}

if [ -n "$extract" ]; then
    section_of "$extract" || die "$file has no section for $extract (run: make changelog VERSION=${extract#v})"
    exit 0
fi

[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version must be a tag like v0.2.0, got '$version'"
if [ "$write" = 1 ] && section_of "$version" >/dev/null; then
    die "$file already has a section for $version"
fi

if [ -z "$since" ]; then
    since="$(git describe --tags --abbrev=0 --match 'v[0-9]*' 2>/dev/null || true)"
fi
after=""
if [ -n "$since" ]; then
    # The tag's commit time in UTC, in the form gh prints mergedAt, so the
    # two compare as text.
    after="$(TZ=UTC git log -1 --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd "$since")" || die "no commit for $since"
fi
[ -n "$date" ] || date="$(date -u +%Y-%m-%d)"

prs="$("$gh" pr list --state merged --base "$base" --limit 1000 --json number,title,labels,mergedAt \
    --jq '.[] | [.number, .mergedAt, ([.labels[].name] | join(",")), .title] | @tsv')" || die "gh pr list failed"

section="$(printf '%s\n' "$prs" | awk -F'\t' -v after="$after" -v version="$version" -v date="$date" '
    BEGIN {
        split("Breaking changes|Features|Fixes|Performance|Documentation|Build and CI|Other changes", order, "|")
        label["breaking"] = label["breaking-change"] = "Breaking changes"
        label["enhancement"] = label["feature"] = "Features"
        label["bug"] = label["fix"] = "Fixes"
        label["performance"] = label["perf"] = "Performance"
        label["documentation"] = label["docs"] = "Documentation"
        label["ci"] = label["build"] = label["dependencies"] = "Build and CI"
        type["feat"] = "Features"; type["fix"] = "Fixes"; type["perf"] = "Performance"
        type["docs"] = "Documentation"; type["ci"] = type["build"] = "Build and CI"
    }
    NF < 4 || $2 <= after { next }
    {
        title = $4
        for (i = 5; i <= NF; i++) title = title "\t" $i
        gsub(/\\\\/, "\\", title)
        # Attribution pasted into a title goes, with everything after it.
        low = tolower(title)
        cut = 0
        n = split("🤖|generated with [claude code|generated with claude code|co-authored-by:", marks, "|")
        for (i = 1; i <= n; i++) { p = index(low, marks[i]); if (p > 0 && (cut == 0 || p < cut)) cut = p }
        if (cut > 0) title = substr(title, 1, cut - 1)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", title)

        # A conventional prefix ("fix(hook)!: ") or a package prefix ("store: ").
        kind = ""; bang = 0
        if (match(title, /^[a-z][a-z0-9\/_.-]*(\([^)]*\))?!?:[[:space:]]+/)) {
            prefix = substr(title, 1, RLENGTH)
            title = substr(title, RLENGTH + 1)
            bang = (prefix ~ /!:[[:space:]]+$/)
            kind = prefix; sub(/[(!:].*$/, "", kind)
        }

        sec = ""
        nl = split(tolower($3), labels, ",")
        for (i = 1; i <= nl; i++) if (label[labels[i]] == "Breaking changes") sec = "Breaking changes"
        if (sec == "" && bang) sec = "Breaking changes"
        for (i = 1; sec == "" && i <= nl; i++) if (labels[i] in label) sec = label[labels[i]]
        if (sec == "" && kind in type) sec = type[kind]
        if (sec == "") sec = "Other changes"

        count[sec]++
        num[sec, count[sec]] = $1 + 0
        text[sec, $1 + 0] = title
        total++
    }
    END {
        printf "## %s (%s)\n", version, date
        if (total == 0) printf "\nNo merged pull requests.\n"
        for (o = 1; o <= 7; o++) {
            sec = order[o]
            if (!count[sec]) continue
            printf "\n### %s\n\n", sec
            # In number order: an insertion sort, the lists are short.
            for (i = 2; i <= count[sec]; i++) {
                v = num[sec, i]
                for (j = i - 1; j >= 1 && num[sec, j] > v; j--) num[sec, j + 1] = num[sec, j]
                num[sec, j + 1] = v
            }
            for (i = 1; i <= count[sec]; i++) printf "- %s (#%d)\n", text[sec, num[sec, i]], num[sec, i]
        }
    }')"

if [ "$write" = 0 ]; then
    printf '%s\n' "$section"
    exit 0
fi

header='# Changelog

All notable changes to saddle, newest first. Each section is generated from the
pull requests merged since the previous tag by `make changelog`; see
docs/VERSIONING.md.'

old=""
[ -f "$file" ] && old="$(cat "$file")"
[ -n "${old//[[:space:]]/}" ] || old="$header"
tmp="$(mktemp "$file.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
# The new section goes before the first "## " heading, or at the end.
printf '%s\n' "$old" | SECTION="$section" awk '
    !done && index($0, "## ") == 1 { print ENVIRON["SECTION"]; print ""; done = 1 }
    { print }
    END { if (!done) { print ""; print ENVIRON["SECTION"] } }' >"$tmp"
mv "$tmp" "$file"
trap - EXIT
count="$(printf '%s\n' "$section" | grep -c '^- ' || true)"
echo "Added $version ($count PRs) to $file. Review it, then commit it through a PR."
