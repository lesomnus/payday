package pdcli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// Changed is one file a generation was not in step with.
type Changed struct {
	// Path is relative to the app.
	Path string

	// How is what happened to it: written, rewritten, or left behind by an
	// entity that is no longer in the schema.
	How string
}

const (
	Added  = "not generated"
	Stale  = "out of date"
	Orphan = "no longer generated"
)

// Check answers with what a generation would change, and changes nothing.
//
// It runs the same generation the real one does rather than a second
// implementation of it, and that is the only way a check is worth anything: one
// that reimplemented the pipeline would drift from it, and the day it drifted
// is the day it stops catching what it exists to catch.
//
// It runs it in a copy of the app ([staged]) and compares, so the tree is as it
// was whatever happens: out of step still, a second time as the first, with an
// edit nobody committed still in it, and whole when a generation fails half way
// through. What it answers with is taken by comparing files rather than by
// asking git, so it works in a tree that was never a repository.
func (g Gen) Check(ctx context.Context) ([]Changed, error) { return g.check(ctx, false) }

// CheckTs is [Gen.Check] with the TypeScript half as well, which is generated
// from the contracts the first half writes and so in the same stage.
func (g Gen) CheckTs(ctx context.Context) ([]Changed, error) { return g.check(ctx, true) }

func (g Gen) check(ctx context.Context, ts bool) ([]Changed, error) {
	before, err := g.Layout.outputs(ts)
	if err != nil {
		return nil, err
	}

	l, done, err := staged(ctx, g.Layout, before)
	if err != nil {
		return nil, fmt.Errorf("copy the app to generate in: %w", err)
	}
	defer done()

	g.Layout = l
	if err := g.Run(ctx); err != nil {
		return nil, l.stage.named(err)
	}
	if ts {
		if err := g.Ts(ctx); err != nil {
			return nil, l.stage.named(err)
		}
	}

	after, err := l.outputs(ts)
	if err != nil {
		return nil, err
	}

	return diff(before, after), nil
}

// generated is every directory a generation writes whole.
//
// It is written out rather than derived from what the last run produced,
// because a file left behind by an entity that was removed from the schema is
// exactly what a check has to notice -- and it is not in any list the current
// run makes.
func generated(l Layout) []string {
	return []string{
		l.DirPd(),
		DirEnt,
		DirBare,
		DirPd_,
	}
}

// outputs is everything a generation writes or removes, by its path relative to
// the app, and `ts` says whether the TypeScript half is a part of it.
//
// **Or removes.** What a generation takes away is a change to the tree as much
// as what it writes, and a check that read only where it writes passed after
// taking a file from anywhere else: a stale message package, or another
// module's generated Go, which the sweep used to delete as well (payday#189).
// So beside the directories above, it reads the same lists the steps that
// remove read -- [sweepable] and [contractsIn] -- and a file they take is "no
// longer generated" here.
func (l Layout) outputs(ts bool) (map[string][]byte, error) {
	vs := map[string][]byte{}

	put := func(p string, b []byte) error {
		rel, err := filepath.Rel(l.Root, p)
		if err != nil {
			return err
		}

		vs[filepath.ToSlash(rel)] = b

		return nil
	}
	add := func(p string) error {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}

		return put(p, b)
	}

	dirs := generated(l)
	if ts {
		dirs = append(dirs, DirTsGen)
	}
	for _, d := range dirs {
		root := filepath.Join(l.Root, d)
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					// A directory that is not there yet is not a failure: the
					// first generation of an app makes all of them.
					return nil
				}

				return err
			}
			if e.IsDir() {
				return nil
			}

			return add(p)
		})
		if err != nil {
			return nil, err
		}
	}

	// And the generated files that sit beside the app's own rather than in a
	// directory of their own: the messages, where `go_package` puts them.
	for _, pat := range []string{
		filepath.Join(l.PkgDir(), "*.pb.go"),
		filepath.Join(l.PkgDir(), "*.g.go"),
	} {
		ps, err := filepath.Glob(filepath.Join(l.Root, pat))
		if err != nil {
			return nil, err
		}

		slices.Sort(ps)
		for _, p := range ps {
			if err := add(p); err != nil {
				return nil, err
			}
		}
	}

	// Under `proto/` that is exactly the contracts, which is the whole of why
	// they are named `.g.proto` -- at every depth, as they are removed. This
	// was a pattern one directory down, and a schema in `proto/<pkg>/v1/` has
	// its contracts two down.
	if err := contractsIn(l.Root, add); err != nil {
		return nil, err
	}

	// And generated Go anywhere else in the app's module, which is what the
	// sweep takes: in step, all of it is the messages above.
	if err := sweepable(l.Root, put); err != nil {
		return nil, err
	}

	// And the buf dependencies, which a generation pins when nothing has. The
	// lock is beside buf.yaml, which may be above the app.
	if err := add(filepath.Join(l.Work, "buf.lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	return vs, nil
}
