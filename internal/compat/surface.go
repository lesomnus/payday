package compat

import (
	"bufio"
	"fmt"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Module is payday's import path.
const Module = "github.com/lesomnus/payday"

// Generated says whether the Go file at `p` is generated code, by the line
// every generator writes first.
func Generated(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()

	line, _ := bufio.NewReader(f).ReadString('\n')
	return IsGenerated(line)
}

// IsGenerated says whether `line`, the first of a Go file, marks it generated.
func IsGenerated(line string) bool {
	return strings.HasPrefix(line, "// Code generated ") && strings.Contains(line, "DO NOT EDIT")
}

// Imported is the payday packages the generated Go under `app` imports: the
// runtime that code relies on. `app` is the reference app, `internal/apptest`.
//
// The page's half is not read: it is TypeScript, held to the page package by
// its own floors.
func Imported(app string) ([]string, error) {
	seen := map[string]bool{}
	err := filepath.WalkDir(app, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "ts", "testdata":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || !Generated(p) {
			return nil
		}

		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, v := range f.Imports {
			path, _ := strconv.Unquote(v.Path.Value)
			if !strings.HasPrefix(path, Module+"/") || strings.HasPrefix(path, Module+"/internal/") {
				continue
			}
			seen[path] = true
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	vs := make([]string, 0, len(seen))
	for v := range seen {
		vs = append(vs, v)
	}
	slices.Sort(vs)

	return vs, nil
}

// Surface is the exported API of `pkgs`, loaded from the module at `dir`, as
// one line for each thing generated code could use: a constant with its value,
// a variable, a function, a type, each exported field of a struct, each
// method of an interface, and each method of a type, with its signature.
//
// Lines are sorted, so that a change is a line added or a line gone: an added
// line is something earlier generated code cannot use, and a line gone is
// something it may.
func Surface(dir string, pkgs []string) (string, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedTypes,
		Dir:  dir,
	}
	ps, err := packages.Load(cfg, pkgs...)
	if err != nil {
		return "", err
	}

	var lines []string
	for _, p := range ps {
		if len(p.Errors) > 0 {
			return "", fmt.Errorf("%s: %v", p.PkgPath, p.Errors[0])
		}
		lines = append(lines, surface(p.Types)...)
	}
	slices.Sort(lines)

	return strings.Join(lines, "\n") + "\n", nil
}

func surface(pkg *types.Package) []string {
	q := func(p *types.Package) string {
		if p == pkg {
			return ""
		}
		return p.Path()
	}
	str := func(t types.Type) string { return types.TypeString(t, q) }
	at := pkg.Path() + ": "

	var vs []string
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		o := scope.Lookup(name)
		if !o.Exported() {
			continue
		}

		// The numbers themselves are not something generated code relies on
		// but the answer to whether it does: raising one is what the guard
		// asks for, not something it asks about.
		if pkg.Path() == Module+"/version" && (name == "Contract" || name == "Schema") {
			continue
		}

		switch o := o.(type) {
		case *types.Const:
			vs = append(vs, at+"const "+name+" "+str(o.Type())+" = "+o.Val().ExactString())

		case *types.Var:
			vs = append(vs, at+"var "+name+" "+str(o.Type()))

		case *types.Func:
			vs = append(vs, at+"func "+name+strings.TrimPrefix(str(o.Type()), "func"))

		case *types.TypeName:
			if o.IsAlias() {
				vs = append(vs, at+"type "+name+" = "+str(types.Unalias(o.Type())))
				continue
			}

			named, ok := o.Type().(*types.Named)
			if !ok {
				continue
			}
			head := at + "type " + name + typeParams(named.TypeParams(), str)

			switch u := named.Underlying().(type) {
			case *types.Struct:
				vs = append(vs, head+" struct")
				for i := range u.NumFields() {
					f := u.Field(i)
					if !f.Exported() {
						continue
					}
					kind := "field"
					if f.Embedded() {
						kind = "embedded"
					}
					vs = append(vs, head+" struct, "+kind+" "+f.Name()+" "+str(f.Type()))
				}

			case *types.Interface:
				vs = append(vs, head+" interface")
				for i := range u.NumExplicitMethods() {
					m := u.ExplicitMethod(i)
					if !m.Exported() {
						continue
					}
					vs = append(vs, head+" interface, method "+m.Name()+strings.TrimPrefix(str(m.Type()), "func"))
				}
				for i := range u.NumEmbeddeds() {
					vs = append(vs, head+" interface, embedded "+str(u.EmbeddedType(i)))
				}

			default:
				vs = append(vs, head+" "+str(u))
			}

			for i := range named.NumMethods() {
				m := named.Method(i)
				if !m.Exported() {
					continue
				}
				sig := m.Type().(*types.Signature)
				recv := name
				if _, ptr := sig.Recv().Type().(*types.Pointer); ptr {
					recv = "*" + name
				}
				vs = append(vs, at+"method ("+recv+") "+m.Name()+strings.TrimPrefix(str(m.Type()), "func"))
			}
		}
	}

	return vs
}

func typeParams(ps *types.TypeParamList, str func(types.Type) string) string {
	if ps.Len() == 0 {
		return ""
	}

	var vs []string
	for i := range ps.Len() {
		p := ps.At(i)
		vs = append(vs, p.Obj().Name()+" "+str(p.Constraint()))
	}

	return "[" + strings.Join(vs, ", ") + "]"
}
