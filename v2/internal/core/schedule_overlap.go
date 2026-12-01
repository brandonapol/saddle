package core

import (
	"path"
	"slices"
	"strings"
)

func hasMeta(g string) bool { return strings.ContainsAny(g, "*?[{") }

// cleanGlob puts a Touches entry in slash form with no ./ and no trailing /.
// The whole repo (".") is "**".
func cleanGlob(g string) string {
	g = strings.TrimSuffix(strings.TrimSpace(strings.ReplaceAll(g, "\\", "/")), "/")
	if g != "" && !hasMeta(g) {
		g = path.Clean(g)
	}
	if g = strings.TrimPrefix(g, "./"); g == "." {
		return "**"
	}
	return g
}

// literalDir is the directory part of a glob before its first wildcard.
func literalDir(g string) string {
	if i := strings.IndexAny(g, "*?[{"); i >= 0 {
		return strings.TrimSuffix(path.Dir(g[:i]+"x"), ".")
	}
	return g
}

func under(a, b string) bool { return b == "" || a == b || strings.HasPrefix(a, b+"/") }

// Overlap reports whether two Touches entries could name a common path. An
// entry is a glob ("pkg/billing/**", "docs/*.md") or a plain path, which also
// covers everything under it. It may say yes for two globs that share no
// path, never no for two that do.
func Overlap(a, b string) bool {
	a, b = cleanGlob(a), cleanGlob(b)
	if a == "" || b == "" {
		return false
	}
	if strings.Contains(a+b, "{") { // alternatives can span segments: compare what comes before them
		pa, pb := literalDir(a), literalDir(b)
		return under(pa, pb) || under(pb, pa)
	}
	return overlapSegs(globSegs(a), globSegs(b))
}

// TouchesOverlap reports whether any entry of a overlaps any entry of b. A
// task with no Touches overlaps nothing.
func TouchesOverlap(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if Overlap(x, y) {
				return true
			}
		}
	}
	return false
}

func globSegs(g string) []string {
	if !hasMeta(g) {
		g += "/**"
	}
	return strings.Split(g, "/")
}

func overlapSegs(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 { // what is left of the other must need nothing more
		return !slices.ContainsFunc(slices.Concat(a, b), func(s string) bool { return s != "**" })
	}
	if a[0] == "**" || b[0] == "**" {
		if a[0] != "**" {
			a, b = b, a
		}
		return overlapSegs(a[1:], b) || overlapSegs(a, b[1:])
	}
	return segOverlap(a[0], b[0]) && overlapSegs(a[1:], b[1:])
}

// segOverlap reports whether two path segments could match a common name.
// Two segments with wildcards overlap when what comes before and after
// their wildcards is compatible.
func segOverlap(a, b string) bool {
	if hasMeta(a) && hasMeta(b) {
		pa, sa := a[:strings.IndexAny(a, "*?[")], a[strings.LastIndexAny(a, "*?[]")+1:]
		pb, sb := b[:strings.IndexAny(b, "*?[")], b[strings.LastIndexAny(b, "*?[]")+1:]
		return (strings.HasPrefix(pa, pb) || strings.HasPrefix(pb, pa)) &&
			(strings.HasSuffix(sa, sb) || strings.HasSuffix(sb, sa))
	}
	if hasMeta(a) {
		a, b = b, a
	}
	ok, _ := path.Match(b, a)
	return ok || a == b
}
