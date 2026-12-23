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
	"slices"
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
			if dir == "internal/testutil" {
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
	// What cannot panic.
	except := map[string]string{
		"internal/config go func(": "asks the system about a directory, with stat and statfs",
		"internal/sftpd g.shut":    "wakes a write that waits",
		"internal/server ln.Close": "closes the listener",
	}
	seen, goroutines := map[string]bool{}, 0
	for _, s := range sources(t) {
		for _, f := range s.files {
			ast.Inspect(f, func(n ast.Node) bool {
				var run ast.Expr
				switch n := n.(type) {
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
				text := s.text(n)
				for key := range except {
					if dir, what, _ := strings.Cut(key, " "); dir == s.dir && strings.Contains(text, what) {
						seen[key] = true
						return true
					}
				}
				t.Errorf("%s: a panic in this goroutine ends the server; let it defer obs.Metrics.Contain:\n%s", s.at(n), text)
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

// contained reports whether the function run defers Contain, or what
// recovers for the methods of a session, or does nothing but call such a
// function or wait.
func (s *source) contained(run ast.Expr, depth int) bool {
	if depth > 3 {
		return false
	}
	body := s.body(run)
	if body == nil {
		return false
	}
	trivial := true
	for _, st := range body.List {
		switch st := st.(type) {
		case *ast.DeferStmt:
			if sel, ok := st.Call.Fun.(*ast.SelectorExpr); ok && slices.Contains([]string{"Contain", "guard", "end"}, sel.Sel.Name) {
				return true
			}
		case *ast.ExprStmt:
			call, ok := st.X.(*ast.CallExpr)
			if !ok {
				return false
			}
			text := s.text(call)
			if !strings.HasPrefix(text, "close(") && !strings.HasSuffix(text, ".Wait()") && !s.contained(call.Fun, depth+1) {
				trivial = false
			}
		default:
			trivial = false
		}
	}
	return trivial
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
