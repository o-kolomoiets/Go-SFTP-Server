// SPDX-License-Identifier: Apache-2.0

package faults

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// place is a statement of gosftpd that can be made to panic.
type place struct {
	at   string // file and line
	fn   string // package.Function or package.Type.Method
	stmt string // its first line
}

func (p place) String() string { return p.at + " " + p.fn + ": " + p.stmt }

// instrument copies the packages below internal to dir with a call of fault.P
// in front of every statement. It returns the places, of which number n is
// at n-1, and the file for the go command's -overlay that puts the copies in
// the place of the packages.
func instrument(t *testing.T, dir string) (places []place, overlay string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	internal := filepath.Join(root, "internal")
	replace := map[string]string{}
	err = filepath.WalkDir(internal, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, _ := filepath.Rel(internal, path)
		if d.IsDir() {
			if name == "testutil" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, found, err := withFaults(filepath.ToSlash(name), src, len(places))
		if err != nil || len(found) == 0 {
			return err
		}
		places = append(places, found...)
		// Not .go: the go command would take the copies for a package.
		replace[path] = filepath.Join(dir, strings.ReplaceAll(name, string(filepath.Separator), "_")+".txt")
		return os.WriteFile(replace[path], out, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay = filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return places, overlay
}

// withFaults puts a call of fault.P in front of every statement of the Go
// file src, numbered from first+1, without a change to its lines. A defer
// statement gets none: it cannot fail, and what it defers may be what
// recovers.
func withFaults(name string, src []byte, first int) (out []byte, places []place, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	offset := func(p token.Pos) int { return fset.Position(p).Offset }
	type insertion struct {
		offset int
		text   string
	}
	ins := []insertion{{offset(f.Name.End()), `; import "github.com/o-kolomoiets/go-sftp-server/internal/testutil/fault"`}}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		fn := f.Name.Name + "."
		if fd.Recv != nil {
			recv, _, _ := strings.Cut(types.ExprString(fd.Recv.List[0].Type), "[")
			fn += strings.TrimPrefix(recv, "*") + "."
		}
		fn += fd.Name.Name
		add := func(list []ast.Stmt) {
			for _, st := range list {
				switch st.(type) {
				case *ast.CaseClause, *ast.CommClause, *ast.EmptyStmt, *ast.DeferStmt:
					continue
				}
				line, _, _ := strings.Cut(string(src[offset(st.Pos()):offset(st.End())]), "\n")
				places = append(places, place{fmt.Sprintf("internal/%s:%d", name, fset.Position(st.Pos()).Line), fn, line})
				ins = append(ins, insertion{offset(st.Pos()), fmt.Sprintf("fault.P(%d); ", first+len(places))})
			}
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BlockStmt:
				add(n.List)
			case *ast.CaseClause:
				add(n.Body)
			case *ast.CommClause:
				add(n.Body)
			}
			return true
		})
	}
	slices.SortStableFunc(ins, func(a, b insertion) int { return a.offset - b.offset })
	last := 0
	for _, i := range ins {
		out = append(append(out, src[last:i.offset]...), i.text...)
		last = i.offset
	}
	return append(out, src[last:]...), places, nil
}
