// Command contractguard fails a change to what code payday generated relies on
// in payday's runtime that neither raises `version.Contract` nor says, in
// internal/compat/compatible.md, why earlier generated code runs on it as it
// did.
//
//	go run ./internal/compat/cmd/contractguard -base origin/main
//
// Run from the repository root. It compares the tree as it is on disk --
// committed or not, so that it can be run before a commit -- with the commit
// `-base` names: in CI, the main before the change. What it reads:
//
//   - the generated Go of internal/apptest, which is what the generator writes
//     for the reference app (`pd gen --check` keeps it what the generator
//     writes);
//   - internal/compat/testdata/surface.txt, the exported API of each payday
//     package that code imports (`TestTheSurfaceIsRecorded` keeps it what the
//     packages export): a line gone is something taken away or changed; a line
//     added is not asked about, since earlier generated code does not use it;
//   - the versions of protobuf-orm's modules in go.mod, whose runtimes the
//     generated stores import;
//   - version.Contract, and the entries added to compatible.md.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lesomnus/payday/internal/compat"
	"golang.org/x/mod/modfile"
)

func main() {
	base := flag.String("base", "origin/main", "the commit to compare with: the main before the change")
	regen := flag.Bool("regen", false, "where the reference app's schema changed too, generate the base's schema with this generator first, "+
		"so that what is read is the generator's change alone -- it rewrites internal/apptest, so in a checkout of its own")
	raised := flag.Bool("raised", false, "only say, by the exit status, whether version.Contract is raised")
	skips := flag.Bool("skips", false, "only print the tests the entries added to the record name with `skip:`, as a -skip pattern")
	flag.Parse()

	if *raised || *skips {
		c, err := read(*base)
		if err != nil {
			fmt.Fprintln(os.Stderr, "contractguard:", err)
			os.Exit(2)
		}
		if *skips {
			fmt.Print(strings.Join(c.Skips, "|"))
			return
		}
		if c.After != c.Before+1 {
			os.Exit(1)
		}
		return
	}

	if *regen {
		if err := regenerate(*base); err != nil {
			fmt.Fprintln(os.Stderr, "contractguard:", err)
			os.Exit(2)
		}
	}

	c, err := read(*base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "contractguard:", err)
		os.Exit(2)
	}

	if err := compat.Judge(c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	switch {
	case c.Empty():
		fmt.Println("contractguard: nothing generated code relies on changed")
	case c.After == c.Before+1:
		fmt.Printf("contractguard: what generated code relies on changed, and version.Contract is raised to %d\n", c.After)
	default:
		fmt.Printf("contractguard: what generated code relies on changed, and %s says why it keeps contract %d:\n", compat.Record, c.After)
		for _, v := range c.Recorded {
			fmt.Println("    " + v)
		}
	}
}

func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}

	return string(out), nil
}

// at is the file `p` at `base`, and empty where it was not.
func at(base, p string) string {
	v, err := git("show", base+":"+p)
	if err != nil {
		return ""
	}

	return v
}

func lines(s string) []string {
	var vs []string
	for _, v := range strings.Split(s, "\n") {
		if v = strings.TrimSpace(v); v != "" {
			vs = append(vs, v)
		}
	}

	return vs
}

func read(base string) (compat.Change, error) {
	var c compat.Change

	// Refuse a base that is not there, rather than read every file as new.
	if _, err := git("rev-parse", "--verify", base+"^{commit}"); err != nil {
		return c, err
	}

	// What changed of the app, and what is new and not yet committed.
	changed, err := git("diff", "--name-only", base, "--", compat.App)
	if err != nil {
		return c, err
	}
	untracked, err := git("ls-files", "--others", "--exclude-standard", "--", compat.App)
	if err != nil {
		return c, err
	}
	for _, p := range append(lines(changed), lines(untracked)...) {
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.HasPrefix(p, compat.App+"/ts/") {
			continue
		}
		generated := compat.Generated(p)
		if _, err := os.Stat(p); err != nil {
			// Gone: generated if it was.
			first, _, _ := strings.Cut(at(base, p), "\n")
			generated = compat.IsGenerated(first)
		}
		if generated {
			c.Generated = append(c.Generated, p)
		}
	}

	now, err := os.ReadFile(compat.SurfaceFile)
	if err != nil {
		return c, err
	}
	c.Gone = compat.Gone(at(base, compat.SurfaceFile), string(now))

	if c.Modules, err = modules(base); err != nil {
		return c, err
	}

	src, err := os.ReadFile(compat.VersionFile)
	if err != nil {
		return c, err
	}
	if c.After, err = contract(string(src)); err != nil {
		return c, fmt.Errorf("%s: %w", compat.VersionFile, err)
	}
	// A main from before there was a contract is at 0.
	c.Before, _ = contract(at(base, compat.VersionFile))

	diff, err := git("diff", "--no-color", "-U0", base, "--", compat.Record)
	if err != nil {
		return c, err
	}
	added := []string{}
	for _, v := range strings.Split(diff, "\n") {
		if strings.HasPrefix(v, "+") && !strings.HasPrefix(v, "+++") {
			added = append(added, strings.TrimPrefix(v, "+"))
		}
	}
	if _, err := git("cat-file", "-e", base+":"+compat.Record); err != nil {
		// New since the base, or not committed yet: all of it is added.
		b, _ := os.ReadFile(compat.Record)
		added = strings.Split(string(b), "\n")
	}
	for _, v := range added {
		// An entry is a heading of the second level; see the file.
		if strings.HasPrefix(v, "## ") {
			c.Recorded = append(c.Recorded, v)
		}
		if t, ok := strings.CutPrefix(v, "skip: "); ok {
			c.Skips = append(c.Skips, strings.TrimSpace(t))
		}
	}

	if !regenerated {
		if d, _ := git("diff", "--name-only", base, "--", schema); d != "" {
			c.SchemaChanged = true
		}
	}

	return c, nil
}

// schema is the reference app's own schema.
const schema = compat.App + "/proto"

// regenerated says [regenerate] ran, and the generated code read is what
// this generator writes for the base's schema.
var regenerated bool

// regenerate puts the base's schema of the reference app in place of this
// one, where they differ, and generates it with this generator. What the
// generated code then differs from the base's by is the generator's change,
// and not the schema's.
func regenerate(base string) error {
	d, err := git("diff", "--name-only", base, "--", schema)
	if err != nil {
		return err
	}
	u, err := git("ls-files", "--others", "--exclude-standard", "--", schema)
	if err != nil {
		return err
	}
	if d == "" && u == "" {
		return nil
	}

	if err := os.RemoveAll(schema); err != nil {
		return err
	}
	cmd := exec.Command("sh", "-c", `git archive "$1" "$2" | tar -x`, "sh", base, schema)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the base's schema: %w", err)
	}

	cmd = exec.Command("./scripts/gen-apptest.sh")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("this generator refuses the base's schema of %s: %w", compat.App, err)
	}
	regenerated = true

	return nil
}

// modules are protobuf-orm's modules whose version in go.mod differs from
// the base's.
func modules(base string) ([]string, error) {
	now, err := os.ReadFile("go.mod")
	if err != nil {
		return nil, err
	}

	req := func(name string, b []byte) (map[string]string, error) {
		vs := map[string]string{}
		if len(b) == 0 {
			return vs, nil
		}
		f, err := modfile.ParseLax(name, b, nil)
		if err != nil {
			return nil, err
		}
		for _, r := range f.Require {
			if strings.HasPrefix(r.Mod.Path, "github.com/protobuf-orm/") {
				vs[r.Mod.Path] = r.Mod.Version
			}
		}
		return vs, nil
	}

	a, err := req(filepath.Join(base, "go.mod"), []byte(at(base, "go.mod")))
	if err != nil {
		return nil, err
	}
	b, err := req("go.mod", now)
	if err != nil {
		return nil, err
	}

	var vs []string
	for p, v := range b {
		if a[p] != v {
			vs = append(vs, fmt.Sprintf("%s %s -> %s", p, or(a[p], "(none)"), v))
		}
	}
	for p, v := range a {
		if _, ok := b[p]; !ok {
			vs = append(vs, fmt.Sprintf("%s %s -> (none)", p, v))
		}
	}

	return vs, nil
}

func or(v, w string) string {
	if v == "" {
		return w
	}
	return v
}

// contract is the value of `const Contract` in the Go source `src`.
func contract(src string) (int, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "version.go", src, parser.SkipObjectResolution)
	if err != nil {
		return 0, err
	}
	for _, d := range f.Decls {
		d, ok := d.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			continue
		}
		for _, s := range d.Specs {
			s := s.(*ast.ValueSpec)
			for i, n := range s.Names {
				if n.Name != "Contract" || i >= len(s.Values) {
					continue
				}
				lit, ok := s.Values[i].(*ast.BasicLit)
				if !ok {
					return 0, fmt.Errorf("Contract is not a literal")
				}
				return strconv.Atoi(lit.Value)
			}
		}
	}

	return 0, fmt.Errorf("no Contract")
}
