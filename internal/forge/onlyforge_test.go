package forge

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runsGH reports the lines of a Go file that name a forge's CLI, gh or glab,
// if the file can start a process at all. Naming it is enough: an argv built in one
// place and run in another is still gh outside the forge.
func runsGH(path string) ([]int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	execs := false
	for _, imp := range file.Imports {
		execs = execs || imp.Path.Value == `"os/exec"`
	}
	var lines []int
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && execs && lit.Kind == token.STRING && slices.Contains([]string{`"gh"`, "`gh`", `"glab"`, "`glab`"}, lit.Value) {
			lines = append(lines, fset.Position(lit.Pos()).Line)
		}
		return true
	})
	return lines, nil
}

func TestTheGuardCatchesGHRunDirectly(t *testing.T) {
	lines, err := runsGH("testdata/direct/bad.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0] != 7 || lines[1] != 9 {
		t.Errorf("flagged lines %v of testdata/direct/bad.go, want [7 9]", lines)
	}
}

// ADR 0001: the forge is the only package that runs gh or glab. Everything else in
// v2, tests included, goes through forge.Forge.
func TestOnlyTheForgeRunsGH(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	own, _ := filepath.Abs("github.go")
	seen := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") && path != root) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || path == own {
			return nil
		}
		seen++
		lines, err := runsGH(path)
		for _, line := range lines {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s:%d names gh or glab where it can run one. Only internal/forge/github.go may; call forge.Forge instead.", rel, line)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen < 10 {
		t.Fatalf("walked %d Go files under %s; the walk is broken", seen, root)
	}
}
