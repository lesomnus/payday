package pdcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/lesomnus/payday/version"
)

// paydayModule is the buf module that carries payday's options, which an app
// names in its buf.yaml by a label -- `dev`, in what `pd new` writes.
const paydayModule = "buf.build/payday/payday"

// pins moves the app's buf.lock, on `pd upgrade --payday`, to the buf modules
// the payday `go get` fetched was built against: each module that payday's own
// buf.lock names is pinned to the commit it names there, and payday's options
// to the newest commit of the label the app's buf.yaml gives them, which
// follows main (`.github/workflows/bsr.yaml`). Every other pin stays where it
// was. That payday's lock is what it was built against is held by
// TestPaydaysBufLockIsTheProtosItsGoModRequires: each commit it pins carries
// the files of the Go module its go.mod requires (payday#518).
//
// # Why an upgrade moves them at all
//
// `pd gen` writes buf.lock only when nothing has, because a pin is the app's to
// move ([run.deps]). But the generators a payday runs are written against the
// options it was built with -- `orm`'s `apply`, payday's own `search:` -- and an
// app that moves payday has decided to move those. Left alone, the app's pin
// of `buf.build/orm/orm` was older than the `apply` the new generators write,
// and the first generation after the move failed on a file the app had not
// touched (payday#390). And `buf dep update`, the obvious fix, moves every pin
// to its label's newest, which may be ahead of what this payday was built
// against just as the old pin was behind it.
//
// # How, and why it is buf's lock and not an edited one
//
// buf 1.72's `dep update` has no way to name a commit for one module: it
// resolves what buf.yaml says. So it is given a buf.yaml that says it -- the
// app's deps, each module payday pins written `name:commit` -- in a directory
// of its own, beside one file that imports nothing, and the buf.lock it writes
// there is the one the app gets, byte for byte. Every digest in it is buf's,
// for the commit it fetched, and a direct pin wins over what another module
// depends on, as buf resolves them. Rewriting the entries of the app's lock in
// place would have been a lock buf never wrote, and a digest copied from
// payday's lock checked by nothing until the next fetch. And run in the app's
// own directory, `dep update` compiles the app's schema against what it
// resolved before it writes the lock, and fails leaving the lock as it was --
// on a schema whose copies of payday's entities are still the old payday's,
// and that may say what only the new one's options have.
//
// It reads payday's buf.lock off the module `go get` fetched (`go list -m`): a
// file at the module's root, which is in the module's zip and in a local
// checkout a `replace` names alike. A payday with none, or an app that has
// pinned nothing yet, is left alone and said: the generation after this pins an
// app that has nothing, and one whose pins are behind fails saying so
// ([whyStale]).
func (u Upgrade) pins(ctx context.Context, dir string) error {
	lock := filepath.Join(u.Layout.Work, "buf.lock")
	b, err := os.ReadFile(lock)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var app bufLock
	if err == nil {
		if err := yaml.Unmarshal(b, &app); err != nil {
			return fmt.Errorf("%s: %w", lock, err)
		}
	}
	if len(app.Deps) == 0 {
		u.say("pd: %s pins nothing yet, and the generation pins it", u.rel(lock))
		return nil
	}
	if app.Version != "v2" {
		u.say("pd: %s is a %s lock, and only a v2 one is moved: its pins are as they were", u.rel(lock), app.Version)
		return nil
	}

	if u.DryRun {
		u.say("pd: %s moved to the pins of the payday `go get` fetches, and %s to its label's newest -- which a dry run does not ask buf", u.rel(lock), paydayModule)
		return nil
	}

	at, err := u.output(ctx, dir, "go", "list", "-m", "-f", "{{.Dir}}", version.Module)
	if err != nil {
		return err
	}
	at = strings.TrimSpace(at)
	if at == "" {
		u.say("pd: go list names no directory for payday, so %s is as it was", u.rel(lock))
		return nil
	}
	b, err = os.ReadFile(filepath.Join(at, "buf.lock"))
	if os.IsNotExist(err) {
		u.say("pd: the payday `go get` fetched has no buf.lock, so %s is as it was", u.rel(lock))
		return nil
	}
	if err != nil {
		return err
	}
	var payday bufLock
	if err := yaml.Unmarshal(b, &payday); err != nil {
		return fmt.Errorf("payday's buf.lock: %w", err)
	}

	yml := filepath.Join(u.Layout.Work, "buf.yaml")
	b, err = os.ReadFile(yml)
	if err != nil {
		return err
	}
	var conf struct {
		Version string   `yaml:"version"`
		Deps    []string `yaml:"deps"`
	}
	if err := yaml.Unmarshal(b, &conf); err != nil {
		return fmt.Errorf("%s: %w", yml, err)
	}
	if conf.Version != "v2" {
		u.say("pd: %s is a %s configuration, and only a v2 one is moved: %s is as it was", u.rel(yml), conf.Version, u.rel(lock))
		return nil
	}

	deps := pinned(conf.Deps, payday, app)
	name, err := Buf(ctx)
	if err != nil {
		return err
	}
	got, err := depUpdate(ctx, name, deps)
	if err != nil {
		return fmt.Errorf("%w; %s is as it was", err, u.rel(lock))
	}

	var now bufLock
	if err := yaml.Unmarshal(got, &now); err != nil {
		return fmt.Errorf("the buf.lock buf wrote: %w", err)
	}
	if err := os.WriteFile(lock, got, 0o644); err != nil {
		return err
	}

	moved := false
	for _, v := range now.Deps {
		was := app.commit(v.Name)
		if was == v.Commit {
			continue
		}
		if was == "" {
			was = "nothing"
		}
		moved = true
		u.say("pd: %s: %s %s -> %s", u.rel(lock), v.Name, was, v.Commit)
	}
	for _, v := range app.Deps {
		if now.commit(v.Name) == "" {
			moved = true
			u.say("pd: %s: %s %s -> nothing", u.rel(lock), v.Name, v.Commit)
		}
	}
	if !moved {
		u.say("pd: %s has the pins of the payday `go get` fetched already", u.rel(lock))
	}

	return nil
}

// bufLock is a v2 buf.lock, as much of it as is read here.
type bufLock struct {
	Version string `yaml:"version"`
	Deps    []struct {
		Name   string `yaml:"name"`
		Commit string `yaml:"commit"`
		Digest string `yaml:"digest"`
	} `yaml:"deps"`
}

func (l bufLock) commit(name string) string {
	for _, v := range l.Deps {
		if v.Name == name {
			return v.Commit
		}
	}

	return ""
}

// pinned is the deps a buf.yaml gives `buf dep update` for the lock [pins]
// writes: the app's own, each module payday's lock names pinned to payday's
// commit, payday's options as the app names them, and anything else at the
// commit the app's lock has now -- an upgrade of payday is no reason to move
// a module payday does not use.
//
// A module payday pins and the app reaches only through another one -- in its
// lock and not in its buf.yaml -- is pinned as well, or it would be whatever
// commit the module that needs it was pushed with. One the app does not reach
// at all is left out: it would be a pin of a module the app has no use for.
func pinned(deps []string, payday bufLock, app bufLock) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, d := range deps {
		name := moduleOf(d)
		seen[name] = true
		switch {
		case payday.commit(name) != "":
			out = append(out, name+":"+payday.commit(name))
		case name == paydayModule:
			out = append(out, d)
		case app.commit(name) != "":
			out = append(out, name+":"+app.commit(name))
		default:
			out = append(out, d)
		}
	}
	for _, v := range payday.Deps {
		if !seen[v.Name] && app.commit(v.Name) != "" {
			out = append(out, v.Name+":"+v.Commit)
		}
	}

	return out
}

// moduleOf is the module a dep of buf.yaml names, without the label or commit
// it may give after it: `registry/owner/module[:ref]`. The reference is what
// follows a colon in the last part, since a registry may be named with a port.
func moduleOf(dep string) string {
	at := strings.LastIndex(dep, "/") + 1
	if i := strings.Index(dep[at:], ":"); i >= 0 {
		return dep[:at+i]
	}

	return dep
}

// depUpdate is the buf.lock `buf dep update` writes for those deps, in a
// directory of its own: a module of one file that imports nothing, so that
// nothing of the app is compiled.
func depUpdate(ctx context.Context, buf string, deps []string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "pd-pins-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	conf, err := yaml.Marshal(map[string]any{"version": "v2", "deps": deps})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "buf.yaml"), conf, 0o644); err != nil {
		return nil, err
	}
	// buf refuses a module with no file in it.
	if err := os.WriteFile(filepath.Join(dir, "pins.proto"), []byte("syntax = \"proto3\";\n\npackage pdpins;\n"), 0o644); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, buf, "dep", "update")
	cmd.Dir = dir
	// What it says is a warning for every dep, since the one file imports
	// none of them: said only when it failed.
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("buf dep update, with %s: %w\n%s", strings.Join(deps, ", "), err, out.String())
	}

	b, err := os.ReadFile(filepath.Join(dir, "buf.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("buf dep update, with %s, wrote no buf.lock", strings.Join(deps, ", "))
	}

	return b, err
}

// rel is p as the app's layout says it, from the app's root.
func (u Upgrade) rel(p string) string {
	if v, err := filepath.Rel(u.Layout.Root, p); err == nil {
		return v
	}

	return p
}
