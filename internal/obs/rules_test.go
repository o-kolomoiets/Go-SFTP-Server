// SPDX-License-Identifier: Apache-2.0

package obs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Rules for the whole program (ADR 0016), which would otherwise be seen
// broken only when something panics.

// source is a package of the program, without its tests.
type source struct {
	dir   string
	fset  *token.FileSet
	files []*ast.File
}

func (s *source) at(n ast.Node) string {
	p := s.fset.Position(n.Pos())
	return fmt.Sprintf("%s/%s:%d", s.dir, filepath.Base(p.Filename), p.Line)
}

func (s *source) text(n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, s.fset, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func sources(t *testing.T) []*source {
	t.Helper()
	by := map[string]*source{}
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join("..", "..", top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			dir, _ := filepath.Rel(filepath.Join("..", ".."), filepath.Dir(path))
			dir = filepath.ToSlash(dir)
			if strings.HasPrefix(dir, "internal/testutil") {
				return nil
			}
			s := by[dir]
			if s == nil {
				s = &source{dir: dir, fset: token.NewFileSet()}
				by[dir] = s
			}
			f, err := parser.ParseFile(s.fset, path, nil, parser.SkipObjectResolution)
			s.files = append(s.files, f)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(by) < 10 {
		t.Fatalf("found only %d packages", len(by))
	}
	var all []*source
	for _, s := range by {
		all = append(all, s)
	}
	return all
}

// A lock is released by a deferred call right after it is taken: a panic
// would otherwise leave it locked, and everybody who needs it waiting.
func TestLocksReleasedByDefer(t *testing.T) {
	t.Parallel()
	// What is released otherwise, and how.
	except := map[string]string{
		"internal/hooks r.startMu.RLock()": "started, deferred in the next line but one, releases it",
		"internal/vfs sp.growing.Lock()":   "unlock, called by what checkSpace defers",
	}
	seen, locks := map[string]bool{}, 0
	for _, s := range sources(t) {
		check := func(list []ast.Stmt) {
			for i, st := range list {
				es, ok := st.(*ast.ExprStmt)
				if !ok {
					continue
				}
				lock := s.text(es)
				mu, read := strings.CutSuffix(lock, ".RLock()")
				if !read {
					if mu, ok = strings.CutSuffix(lock, ".Lock()"); !ok {
						continue
					}
				}
				locks++
				want := "defer " + mu + ".Unlock()"
				if read {
					want = "defer " + mu + ".RUnlock()"
				}
				if i+1 < len(list) && s.text(list[i+1]) == want {
					continue
				}
				if key := s.dir + " " + lock; except[key] != "" {
					seen[key] = true
					continue
				}
				t.Errorf("%s: %s is not followed by %s", s.at(st), lock, want)
			}
		}
		for _, f := range s.files {
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BlockStmt:
					check(n.List)
				case *ast.CaseClause:
					check(n.Body)
				case *ast.CommClause:
					check(n.Body)
				}
				return true
			})
		}
	}
	if locks < 50 {
		t.Errorf("found only %d locks", locks)
	}
	for key := range except {
		if !seen[key] {
			t.Errorf("the exception for %s is not needed any more", key)
		}
	}
}

// Every goroutine recovers from its panics: one that does not ends the
// process, and with it every session.
func TestGoroutinesContainPanics(t *testing.T) {
	t.Parallel()
	// What cannot panic, by the function that starts it.
	except := map[string]string{
		"internal/sftpd settle": "wakes what waits for an answer",
		"internal/server Serve": "closes the listener",
	}
	seen, goroutines := map[string]bool{}, 0
	for _, s := range sources(t) {
		for _, f := range s.files {
			in := "" // the function that n is in
			ast.Inspect(f, func(n ast.Node) bool {
				var run ast.Expr
				switch n := n.(type) {
				case *ast.FuncDecl:
					in = s.dir + " " + n.Name.Name
					return true
				case *ast.GoStmt:
					run = n.Call.Fun
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					switch {
					case sel.Sel.Name == "Go" && len(n.Args) == 1:
						run = n.Args[0]
					case sel.Sel.Name == "AfterFunc" && len(n.Args) == 2:
						run = n.Args[1]
					default:
						return true
					}
				default:
					return true
				}
				goroutines++
				if s.contained(run, 0) {
					return true
				}
				if except[in] != "" && !seen[in] { // one of them
					seen[in] = true
					return true
				}
				t.Errorf("%s: a panic in this goroutine ends the server; let it defer obs.Metrics.Contain first:\n%s", s.at(n), s.text(n))
				return true
			})
		}
	}
	if goroutines < 25 {
		t.Errorf("found only %d goroutines", goroutines)
	}
	for key := range except {
		if !seen[key] {
			t.Errorf("the exception for %s is not needed any more", key)
		}
	}
}

// harmless are statements that do not panic, as the program uses them: a
// variable without a value, a function or an error for later, and what tells
// others that a goroutine ends.
var harmless = regexp.MustCompile(`^(` + strings.Join([]string{
	`var [^=]*`,
	`\w+ := (func\(.*\}|errors\.New\("[^"]*"\))`,
	`defer func\(\) \{ \w+ <- [\w{} ]+ \}\(\)`,
	`(defer )?(close\([\w.]+\)|stop\(\)|[\w.]+\.(Wait\(\)|Done\(\)|Add\(-1\)))`,
}, "|") + `)$`)

// recovers are the methods that recover when they are deferred, with the
// number of their arguments: Contain, and what the methods of a session and the
// looks at a disk have for it.
var recovers = map[string]int{"Contain": 3, "guard": 3, "end": 4, "contain": 0}

// contained reports whether no panic gets out of the function run: it defers
// one of recovers before anything that could panic, or does nothing but call
// such functions.
func (s *source) contained(run ast.Expr, depth int) bool {
	body := s.body(run)
	if body == nil || depth > 3 {
		return false
	}
	for _, st := range body.List {
		if harmless.MatchString(s.text(st)) {
			continue
		}
		switch st := st.(type) {
		case *ast.DeferStmt:
			sel, ok := st.Call.Fun.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			args, ok := recovers[sel.Sel.Name]
			return ok && len(st.Call.Args) == args
		case *ast.ExprStmt:
			if call, ok := st.X.(*ast.CallExpr); ok && s.contained(call.Fun, depth+1) {
				continue
			}
		}
		return false
	}
	return true
}

// body finds the function that e names, by its name alone, or is.
func (s *source) body(e ast.Expr) *ast.BlockStmt {
	name := ""
	switch e := e.(type) {
	case *ast.FuncLit:
		return e.Body
	case *ast.Ident:
		name = e.Name
	case *ast.SelectorExpr:
		name = e.Sel.Name
	}
	var body *ast.BlockStmt
	for _, f := range s.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Name.Name == name {
					body = n.Body
				}
			case *ast.AssignStmt:
				if lit, ok := n.Rhs[0].(*ast.FuncLit); ok && s.text(n.Lhs[0]) == name {
					body = lit.Body
				}
			}
			return true
		})
	}
	return body
}
