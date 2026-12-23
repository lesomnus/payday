package pdcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"golang.org/x/mod/modfile"
)

// stage is a copy of an app that a generation can be run in, so that
// [Gen.Check] has something to compare the app with and never writes to it.
//
// # What is copied, and what is not
//
// What a generation writes or takes away ([Layout.outputs]), and the schema it
// reads: buf's two files and the `.proto` files of the modules buf.yaml names.
// That is a few megabytes in a large app, and it is a **copy of the outputs**
// rather than an empty directory because a generation removes as well as
// writes, and what it removes is half of what a check answers.
//
// Everything else stays where it is. Ent is a Go program that imports the
// generated schema, which imports the messages, which may import anything the
// app has, so it needs the app's module around it -- and a copy of that is a
// copy of whatever else the app keeps there. The go command is told instead,
// with `-overlay`, that the app's other files are in the stage as well. A
// symlink for each is the other way to say it, and a package that embeds a
// file refuses one.
//
// The generators do not run in it. They are tools of the app's module, so
// they are run from there ([goTool]), where they were built already; run from
// the stage, whatever of them is not in the module cache would be built again
// for every check.
type stage struct {
	// app is the layout this is a stage of.
	app Layout

	// tree is the copy, and top the directory it is a copy of: the outer one
	// of the buf workspace and the Go module.
	tree string
	top  string

	// env is what makes the go command, run in the copy, build the app.
	env []string
}

// app is the app itself: what this is a stage of, or this.
//
// It is where whatever a generation **runs** is found -- the module whose
// tools the generators are, and the page's node_modules -- while everything it
// reads and writes is under [Layout.Root] and [Layout.Work].
func (l Layout) app() Layout {
	if l.stage != nil {
		return l.stage.app
	}

	return l
}

// staged copies the app into a directory of its own, `outputs` being what it
// has of [Layout.outputs], and answers with its layout there and with what
// removes it.
func staged(ctx context.Context, l Layout, outputs map[string][]byte) (_ Layout, _ func(), err error) {
	tmp, err := os.MkdirTemp("", "pd-check-")
	if err != nil {
		return Layout{}, nil, err
	}

	made := tmp
	done := func() { os.RemoveAll(made) }
	defer func() {
		if err != nil {
			done()
		}
	}()

	// The go command names a directory by what it resolves to, and the
	// overlay has to name it the same way.
	if tmp, err = filepath.EvalSymlinks(tmp); err != nil {
		return Layout{}, nil, err
	}

	_, mod, err := findUp(l.Root, "go.mod")
	if err != nil {
		return Layout{}, nil, err
	}

	// Both are at the app or above it, so one of them holds the other.
	s := &stage{app: l, tree: filepath.Join(tmp, "tree"), top: mod}
	if len(l.Work) < len(mod) {
		s.top = l.Work
	}

	to := l
	to.stage = s
	to.Root = s.at(l.Root)
	to.Work = s.at(l.Work)

	for name, b := range outputs {
		if err := put(filepath.Join(to.Root, filepath.FromSlash(name)), b); err != nil {
			return Layout{}, nil, err
		}
	}
	if err := s.schema(); err != nil {
		return Layout{}, nil, err
	}
	if err := s.module(ctx, tmp, mod, outputs); err != nil {
		return Layout{}, nil, err
	}

	return to, done, nil
}

// at is where `p`, a path under what this is a stage of, is in the stage.
func (s *stage) at(p string) string {
	v, err := filepath.Rel(s.top, p)
	if err != nil {
		// Both are absolute, and `p` is at or below `top`.
		return p
	}

	return filepath.Join(s.tree, v)
}

// schema copies what buf reads: buf.yaml, and the `.proto` files of every
// module it names. buf.lock is an output, since a generation may write it.
func (s *stage) schema() error {
	at := filepath.Join(s.app.Work, "buf.yaml")
	b, err := os.ReadFile(at)
	if err != nil {
		return err
	}
	if err := put(s.at(at), b); err != nil {
		return err
	}

	var conf struct {
		Modules []struct {
			Path string `yaml:"path"`
		} `yaml:"modules"`
	}
	if err := yaml.Unmarshal(b, &conf); err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}

	// The app's own first and whatever buf.yaml says of it: the overlays are
	// excluded there, and the merge reads them.
	dirs := []string{s.app.Path(DirProto)}
	if len(conf.Modules) == 0 {
		// One module, which is where buf.yaml is.
		dirs = append(dirs, s.app.Work)
	}
	for _, v := range conf.Modules {
		dirs = append(dirs, filepath.Join(s.app.Work, filepath.FromSlash(v.Path)))
	}

	for _, d := range dirs {
		if err := copyProtos(d, s.at(d)); err != nil {
			return err
		}
	}

	return nil
}

// module makes the stage the app's Go module: its go.mod and go.sum, the
// workspace it is in, and an overlay for the files that were not copied.
func (s *stage) module(ctx context.Context, tmp string, mod string, outputs map[string][]byte) error {
	b, err := os.ReadFile(filepath.Join(mod, "go.mod"))
	if err != nil {
		return err
	}
	f, err := modfile.Parse(filepath.Join(mod, "go.mod"), b, nil)
	if err != nil {
		return err
	}

	// A directory is named relative to the file that names it, and that has
	// moved.
	for _, r := range slices.Clone(f.Replace) {
		if p, ok := moved(mod, r.New.Path, r.New.Version); ok {
			if err := f.AddReplace(r.Old.Path, r.Old.Version, p, ""); err != nil {
				return err
			}
		}
	}
	if b, err = f.Format(); err != nil {
		return err
	}
	if err := put(filepath.Join(s.at(mod), "go.mod"), b); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(mod, "go.sum"), filepath.Join(s.at(mod), "go.sum")); err != nil {
		return err
	}

	// Asked rather than looked for: both may be said by `go env -w` or the
	// environment, and GOWORK=off is an answer.
	cmd := exec.CommandContext(ctx, "go", "env", "-json", "GOWORK", "GOFLAGS")
	cmd.Dir = s.app.Root
	b, err = cmd.Output()
	if err != nil {
		return fmt.Errorf("go env: %w", err)
	}
	var env struct{ GOWORK, GOFLAGS string }
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("go env: %w", err)
	}

	work := "off"
	if env.GOWORK != "" && env.GOWORK != "off" {
		work = filepath.Join(tmp, "go.work")
		if err := s.workspace(env.GOWORK, work, mod); err != nil {
			return err
		}
	}

	overlay := filepath.Join(tmp, "overlay.json")
	if err := s.overlay(overlay, mod, outputs); err != nil {
		return err
	}

	// Quoted, which GOFLAGS reads as the shell would: a temporary directory
	// may have a space in it.
	s.env = []string{
		"GOWORK=" + work,
		"GOFLAGS=" + strings.TrimSpace(env.GOFLAGS+" '-overlay="+overlay+"'"),
	}

	return nil
}

// workspace writes the go.work at `from` to `to`, naming the same modules --
// and the stage, for the app's own at `mod`.
func (s *stage) workspace(from string, to string, mod string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	f, err := modfile.ParseWork(from, b, nil)
	if err != nil {
		return err
	}

	dir := filepath.Dir(from)
	for _, u := range slices.Clone(f.Use) {
		p := u.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, filepath.FromSlash(p))
		}
		if sameDir(p, mod) {
			p = s.at(mod)
		}
		if p == u.Path {
			continue
		}
		if err := f.DropUse(u.Path); err != nil {
			return err
		}
		if err := f.AddUse(p, u.ModulePath); err != nil {
			return err
		}
	}
	for _, r := range slices.Clone(f.Replace) {
		if p, ok := moved(dir, r.New.Path, r.New.Version); ok {
			if err := f.AddReplace(r.Old.Path, r.Old.Version, p, ""); err != nil {
				return err
			}
		}
	}
	f.Cleanup()

	if err := put(to, modfile.Format(f.Syntax)); err != nil {
		return err
	}

	return copyFile(from+".sum", to+".sum")
}

// overlay writes the go command's `-overlay`: each file of the module at `mod`
// that is not in the stage, and where it is.
//
// Not the outputs, whatever the stage has of them by now. One a generation
// took away has to be gone, and an overlay would bring it back.
func (s *stage) overlay(at string, mod string, outputs map[string][]byte) error {
	mine := map[string]bool{
		filepath.Join(mod, "go.mod"): true,
		filepath.Join(mod, "go.sum"): true,
	}
	for name := range outputs {
		mine[s.app.Path(filepath.FromSlash(name))] = true
	}

	var v struct{ Replace map[string]string }
	v.Replace = map[string]string{}

	err := filepath.WalkDir(mod, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if p == mod {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" {
				return fs.SkipDir
			}
			if ok, err := isModule(p); err != nil {
				return err
			} else if ok {
				return fs.SkipDir
			}

			return nil
		case mine[p] || strings.HasSuffix(p, ".proto"):
			return nil
		case !d.Type().IsRegular():
			// A link to a file is a file to the go command, and a link to a
			// directory is one it does not go into.
			if v, err := os.Stat(p); err != nil || !v.Mode().IsRegular() {
				return nil
			}
		}

		v.Replace[s.at(p)] = p

		return nil
	})
	if err != nil {
		return err
	}

	b, err := json.Marshal(v)
	if err != nil {
		return err
	}

	return put(at, b)
}

// sameDir is whether two paths name one directory, however each is spelled: the
// go command answers GOWORK as the working directory resolves, and the layout
// is as it was typed.
func sameDir(a string, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)

	return err == nil && os.SameFile(x, y)
}

// moved is a `replace`'s target as an absolute path, when it is a directory
// named relative to `dir`.
func moved(dir string, target string, version string) (string, bool) {
	if version != "" || filepath.IsAbs(target) {
		return "", false
	}

	return filepath.Join(dir, filepath.FromSlash(target)), true
}

// named is `err` with the stage's directory in what it says taken for the
// app's: somebody reads the path to open the file, and by then the stage is
// gone.
func (s *stage) named(err error) error {
	v := strings.ReplaceAll(err.Error(), s.tree, s.top)
	if v == err.Error() {
		return err
	}

	return &restated{error: err, said: v}
}

type restated struct {
	error
	said string
}

func (e *restated) Error() string { return e.said }
func (e *restated) Unwrap() error { return e.error }

// goTool is the beginning of the command that runs one of the app's tools, as
// a buf template lists it. buf runs a plugin where buf was run, and in a stage
// that is not where the app's tools are.
func goTool(l Layout) string {
	if l.stage == nil {
		return "go, tool"
	}

	return fmt.Sprintf("go, -C, %s, tool", yamlPath(l.app().Work))
}

// copyProtos copies every `.proto` file under `src` to `dst`, but one that is
// there already. `via` is the directories a link was followed out of.
//
// It follows a link to a directory, because buf does.
func copyProtos(src string, dst string, via ...string) error {
	real, err := filepath.EvalSymlinks(src)
	if errors.Is(err, fs.ErrNotExist) {
		// Named in buf.yaml and not there, which is buf's to refuse.
		return nil
	} else if err != nil {
		return err
	}
	if slices.Contains(via, real) {
		return nil
	}
	via = append(slices.Clone(via), real)

	return filepath.WalkDir(real, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(real, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)

		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return fs.SkipDir
			}

			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if v, err := os.Stat(p); err == nil && v.IsDir() {
				return copyProtos(p, to, via...)
			}
		}
		if !strings.HasSuffix(p, ".proto") {
			return nil
		}
		if _, err := os.Lstat(to); err == nil {
			return nil
		}

		return copyFile(p, to)
	})
}

// copyFile copies a file, and nothing when there is none.
func copyFile(from string, to string) error {
	b, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	return put(to, b)
}

// put writes a file and the directories above it.
func put(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}

	return os.WriteFile(p, b, 0o644)
}

// diff is what moved between two readings of [Layout.outputs].
func diff(before, after map[string][]byte) []Changed {
	var vs []Changed
	for p, b := range after {
		switch was, ok := before[p]; {
		case !ok:
			vs = append(vs, Changed{Path: p, How: Added})
		case !bytes.Equal(was, b):
			vs = append(vs, Changed{Path: p, How: Stale})
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			vs = append(vs, Changed{Path: p, How: Orphan})
		}
	}

	slices.SortFunc(vs, func(a, b Changed) int { return strings.Compare(a.Path, b.Path) })

	return vs
}
