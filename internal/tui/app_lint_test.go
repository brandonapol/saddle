package tui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/brandonapol/saddle/internal/guard"
)

// The lint for rule 7 of docs/ARCHITECTURE.md: the UI does no I/O in its
// update loop, and never calls git, the forge or an agent CLI at all.

const (
	modPath   = "github.com/brandonapol/saddle"
	storePath = modPath + "/internal/store"
)

// bannedImports may not be imported anywhere under internal/tui.
var bannedImports = []string{"os/exec", modPath + "/internal/forge", modPath + "/internal/git", modPath + "/internal/driver"}

// bannedInLoop are packages nothing reachable from the update loop may use.
var bannedInLoop = []string{"os", "os/exec", "io/ioutil", "database/sql", "net", "net/http", "syscall"}

// tuiDirs lists every directory under dir that holds non-test Go files.
func tuiDirs(t *testing.T, dir string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") && !slices.Contains(dirs, filepath.Dir(path)) {
			dirs = append(dirs, filepath.Dir(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// loader type-checks this module's packages from source. Anything outside
// the module is an empty stand-in: the lint follows only calls it can see
// the body of, and names the store and the banned packages by path.
type loader struct {
	fset  *token.FileSet
	root  string // the module root
	pkgs  map[string]*types.Package
	files map[string][]*ast.File
	info  *types.Info
}

func newLoader(t *testing.T) *loader {
	t.Helper()
	root, err := guard.ModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	return &loader{fset: token.NewFileSet(), root: root, pkgs: map[string]*types.Package{}, files: map[string][]*ast.File{},
		info: &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}}
}

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

func (l *loader) Import(path string) (*types.Package, error) {
	if p, ok := l.pkgs[path]; ok {
		return p, nil
	}
	if !strings.HasPrefix(path, modPath+"/") {
		name := filepath.Base(path)
		if majorVersion.MatchString(name) {
			name = filepath.Base(filepath.Dir(path))
		}
		l.pkgs[path] = types.NewPackage(path, name)
		l.pkgs[path].MarkComplete()
		return l.pkgs[path], nil
	}
	dir := filepath.Join(l.root, strings.TrimPrefix(path, modPath+"/"))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, e := range entries {
		if name := e.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			f, err := parser.ParseFile(l.fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			files = append(files, f)
		}
	}
	// Errors are expected, because the stand-in packages are empty. What the
	// lint needs, which of this module's functions each body names, resolves.
	conf := types.Config{Importer: l, Error: func(error) {}}
	pkg, _ := conf.Check(path, l.fset, files, l.info)
	l.pkgs[path], l.files[path] = pkg, files
	return pkg, nil
}

// importPath is the import path of a directory inside the module.
func (l *loader) importPath(t *testing.T, dir string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(l.root, abs)
	if err != nil {
		t.Fatal(err)
	}
	return modPath + "/" + filepath.ToSlash(rel)
}

// receiver is the named type a method is declared on, or nil.
func receiver(f *types.Func) *types.TypeName {
	recv := f.Signature().Recv()
	if recv == nil {
		return nil
	}
	typ := recv.Type()
	if p, ok := typ.(*types.Pointer); ok {
		typ = p.Elem()
	}
	if n, ok := typ.(*types.Named); ok {
		return n.Obj()
	}
	return nil
}

// callsStore reports whether f is a way into the database: a function of
// the store package, a method of its Store or Tx, or a method of an
// interface named Source, which is how the TUI holds the store.
func callsStore(f *types.Func) bool {
	if f.Pkg() == nil {
		return false
	}
	recv := receiver(f)
	if recv == nil {
		return f.Pkg().Path() == storePath && f.Signature().Recv() == nil
	}
	if recv.Pkg() != nil && recv.Pkg().Path() == storePath {
		return recv.Name() == "Store" || recv.Name() == "Tx"
	}
	return recv.Name() == "Source" && types.IsInterface(recv.Type())
}

// loopFindings follows every function reachable from the Update, View and
// Init methods of model in the package at dirs[0], through the packages in
// dirs, and returns what they do that the update loop may not, with the
// names of the functions it reached. A call through an interface reaches
// every method of that name in dirs.
func loopFindings(t *testing.T, model string, dirs []string) (findings, reached []string) {
	t.Helper()
	l := newLoader(t)
	decls := map[*types.Func]*ast.FuncDecl{}
	methods := map[string][]*types.Func{}
	var queue []*types.Func
	for i, dir := range dirs {
		path := l.importPath(t, dir)
		if _, err := l.Import(path); err != nil {
			t.Fatal(err)
		}
		for _, file := range l.files[path] {
			for _, d := range file.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				f, ok := l.info.Defs[fd.Name].(*types.Func)
				if !ok {
					continue
				}
				decls[f] = fd
				if recv := receiver(f); recv != nil {
					methods[f.Name()] = append(methods[f.Name()], f)
					if i == 0 && recv.Name() == model && slices.Contains([]string{"Update", "View", "Init"}, f.Name()) {
						queue = append(queue, f)
					}
				}
			}
		}
	}
	if len(queue) != 3 {
		t.Fatalf("found %d of %s's Update, View and Init in %s", len(queue), model, dirs[0])
	}
	seen := map[*types.Func]bool{}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if seen[f] {
			continue
		}
		seen[f] = true
		reached = append(reached, f.FullName())
		report := func(n ast.Node, what string) {
			pos := l.fset.Position(n.Pos())
			findings = append(findings, fmt.Sprintf("%s:%d: %s uses %s", filepath.Base(pos.Filename), pos.Line, f.Name(), what))
		}
		ast.Inspect(decls[f].Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Sleep" {
				if x, ok := sel.X.(*ast.Ident); ok {
					if p, ok := l.info.Uses[x].(*types.PkgName); ok && p.Imported().Path() == "time" {
						report(n, "time.Sleep")
					}
				}
			}
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			switch obj := l.info.Uses[id].(type) {
			case *types.PkgName:
				if slices.Contains(bannedInLoop, obj.Imported().Path()) {
					report(n, "package "+obj.Imported().Path())
				}
			case *types.Func:
				obj = obj.Origin()
				switch recv := receiver(obj); {
				case callsStore(obj):
					report(n, "the store: "+obj.FullName())
				case decls[obj] != nil:
					queue = append(queue, obj)
				case recv != nil && types.IsInterface(recv.Type()):
					queue = append(queue, methods[obj.Name()]...)
				}
			}
			return true
		})
	}
	return findings, reached
}

// importFindings lists banned imports in the non-test files of dirs.
func importFindings(t *testing.T, dirs []string) (findings []string) {
	t.Helper()
	fset := token.NewFileSet()
	for _, dir := range dirs {
		pkgs, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range pkgs {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				if p, _ := strconv.Unquote(imp.Path.Value); slices.Contains(bannedImports, p) {
					findings = append(findings, fmt.Sprintf("%s imports %s", filepath.Base(path), p))
				}
			}
		}
	}
	return findings
}

// TestTUIImportsNoProcessForgeGitOrDriver: the TUI never calls git, the
// forge or an agent CLI.
func TestTUIImportsNoProcessForgeGitOrDriver(t *testing.T) {
	for _, f := range importFindings(t, tuiDirs(t, ".")) {
		t.Errorf("%s: the TUI reads the database and attempt logs, nothing else (ARCHITECTURE.md rule 7)", f)
	}
}

// TestUpdateLoopDoesNoIO: nothing reachable from Model's Update, View or
// Init, through every pane in every package under internal/tui, touches
// the store, a file, a process or the network.
func TestUpdateLoopDoesNoIO(t *testing.T) {
	findings, reached := loopFindings(t, "Model", tuiDirs(t, "."))
	for _, f := range findings {
		t.Errorf("%s: the update loop does no I/O; read in the reader goroutine and write by returning an Action", f)
	}
	// The walk must really have gone through the panes and into render.
	for _, want := range []string{"TaskPane).Update", "LogPane).Render", "Reader).Follow", "render.List).View", "render.Log).Append", "Model).queue",
		"views.Screen).Update", "views.Screen).Render", "views.Screen).sync", "views.Screen).needs", "views.Screen).drawLog", "views.chat).lines"} {
		if !slices.ContainsFunc(reached, func(name string) bool { return strings.HasSuffix(name, want) }) {
			t.Errorf("the walk from Update never reached %s, so it proves nothing about it; reached %d functions", want, len(reached))
		}
	}
	for _, name := range reached {
		if strings.HasSuffix(name, ".Run") || strings.HasSuffix(name, ".writeLoop") || strings.HasSuffix(name, ".poll") {
			t.Errorf("the update loop reaches %s, which is a goroutine that does I/O", name)
		}
	}
}

// TestConfigEditorDoesNoIO: `saddle config`'s editor reads and writes
// nothing from its update loop; its Save runs in a Cmd.
func TestConfigEditorDoesNoIO(t *testing.T) {
	dirs := append([]string{"configedit"}, slices.DeleteFunc(tuiDirs(t, "."), func(d string) bool { return d == "configedit" })...)
	findings, reached := loopFindings(t, "Model", dirs)
	for _, f := range findings {
		t.Errorf("%s: the editor's update loop does no I/O; save in a Cmd", f)
	}
	for _, want := range []string{"configedit.Model).key", "configedit.Model).typed", "configedit.Model).apply", "tui.Theme).Paint"} {
		if !slices.ContainsFunc(reached, func(name string) bool { return strings.HasSuffix(name, want) }) {
			t.Errorf("the walk never reached %s; reached %q", want, reached)
		}
	}
}

func TestLintCatchesABadLoop(t *testing.T) {
	dirs := []string{"testdata/badloop"}
	if got := importFindings(t, dirs); len(got) != 2 {
		t.Errorf("import findings %q; want os/exec and internal/git", got)
	}
	got, _ := loopFindings(t, "Model", dirs)
	src, err := os.ReadFile("testdata/badloop/bad.go")
	if err != nil {
		t.Fatal(err)
	}
	// Every line marked "caught" must be reported, and no other line.
	want := map[string]bool{}
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "// caught") {
			want[fmt.Sprintf("bad.go:%d:", i+1)] = true
		}
	}
	if len(want) != 7 {
		t.Fatalf("the fixture marks %d lines; want 7", len(want))
	}
	for _, f := range got {
		line := strings.Join(strings.SplitN(f, ":", 3)[:2], ":") + ":"
		if !want[line] {
			t.Errorf("reported a line that is not marked caught: %s", f)
		}
	}
	for line := range want {
		if !slices.ContainsFunc(got, func(f string) bool { return strings.HasPrefix(f, line) }) {
			t.Errorf("%s is marked caught, but was not reported; findings:\n%s", line, strings.Join(got, "\n"))
		}
	}
}
