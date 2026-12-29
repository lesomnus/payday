package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// app writes the smallest tree [pdcli.Discover] will take, and answers with it.
func app(t *testing.T, module string) string {
	t.Helper()
	x := require.New(t)

	root := t.TempDir()
	x.NoError(os.MkdirAll(filepath.Join(root, "proto", "app"), 0o755))
	x.NoError(os.WriteFile(filepath.Join(root, "go.mod"),
		[]byte("module "+module+"\n\ngo 1.25\n"), 0o644))
	x.NoError(os.WriteFile(filepath.Join(root, "buf.yaml"),
		[]byte("version: v2\nmodules:\n  - path: ./proto\n    excludes:\n      - proto/ext\ndeps:\n  - buf.build/payday/payday:dev\n  - buf.build/orm/orm\n  - buf.build/patch/patch\n"), 0o644))

	return root
}

// entity writes one of an app's own .proto files, with `go_package` in it.
func entity(t *testing.T, root string, name string, pkg string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(root, "proto", "app", name),
		[]byte("edition = \"2023\";\n\npackage app;\n\noption go_package = \""+pkg+"\";\n"), 0o644))
}

// TestTheMessagePackageIsReadAndNotDecided.
//
// Where the generated messages land is already written down -- it is the
// `go_package` the app's own entities declare -- so payday reads it rather than
// taking a flag or inventing a convention. An app that wants `ls` at the top of
// its repository to be the app rather than a hundred `.pb.go` changes that one
// line, and the ent runtime and the servers stay where they were: they are
// named relative to the module root, and the namers climb out with `../`.
func TestTheMessagePackageIsReadAndNotDecided(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/thing/api")

	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("github.com/acme/thing/api", l.Pkg)
	x.Equal("api", l.PkgDir())
	x.Equal("../", l.Up())

	for _, v := range pdcli.Templates(l, root) {
		if !strings.Contains(v, "orm-ent") {
			continue
		}

		x.Contains(v, "schema.namer=../internal/ent/schema/")
		x.Contains(v, "server.namer=../server/bare/")
	}
}

// TestTheModuleRootIsTheDefault, which is what `pd new` writes and what nearly
// every app keeps -- and then nothing climbs anywhere.
func TestTheModuleRootIsTheDefault(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/thing")

	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("github.com/acme/thing", l.Pkg)
	x.Equal(".", l.PkgDir())
	x.Equal("", l.Up())
}

// TestTheDirectoryAndTheNameMayDiffer, which is the `path;name` form.
//
// It is the only way to say "files in `api/`, written `thingpb.Thing`", and
// kept whole it would be a directory called `api;thingpb`. Nothing would look
// in it: protoc reads the option itself so the generation still works, and the
// one thing that would stop is `pd gen --check` watching the messages -- which
// is the failure that does not announce itself.
func TestTheDirectoryAndTheNameMayDiffer(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/thing/api;thingpb")

	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("github.com/acme/thing/api", l.Pkg)
	x.Equal("thingpb", l.PkgName)
	x.Equal("api", l.PkgDir())
	x.Equal("../", l.Up())

	// And the copied entities say the whole of it, since two files in one
	// directory declaring two Go packages is a build failure and the copies are
	// the ones that would be wrong.
	x.Equal("github.com/acme/thing/api;thingpb", l.GoPackage())
}

// TestTwoPackagesAreRefused, which is the one that would otherwise be found as
// a wall that is not there.
//
// Everything generated has to be one Go package, because an ent schema cannot
// have an edge to one in another package and the wall between tenants **is** an
// edge. Two `go_package` is two sets of schemas, and the entity behind the wall
// simply has no edge to the tenant.
func TestTwoPackagesAreRefused(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/thing/api")
	entity(t, root, "other.proto", "github.com/acme/thing/other")

	_, err := pdcli.Discover(root)
	x.Error(err)
	x.ErrorContains(err, "two go_package")
	x.ErrorContains(err, "wall that is not there")

	// And it says both of them, since the whole question is which one is wrong.
	x.ErrorContains(err, "proto/app/thing.proto")
	x.ErrorContains(err, "proto/app/other.proto")
}

// TestAPackageOutsideTheModuleIsRefused. `pd gen` lays the generated tree over
// the app, so a `go_package` that is not in this module names a directory
// nobody imports -- and the tree is written there all the same.
func TestAPackageOutsideTheModuleIsRefused(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/other/api")

	_, err := pdcli.Discover(root)
	x.Error(err)
	x.ErrorContains(err, "not in this module")
}

// TestOverlaysAreKeptFromBuf is the one line of `buf.yaml` that is payday's
// shape rather than the app's choice.
//
// The overlays live under `proto/` now, which is where buf looks. An overlay is
// not a file that compiles -- it names messages that exist only after the merge
// -- so a module that does not exclude them is one where `pd gen` fails on its
// first step with an error about a type nobody declared.
func TestOverlaysAreKeptFromBuf(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.MkdirAll(filepath.Join(root, pdcli.DirExt, "app"), 0o755))
	x.NoError(os.WriteFile(filepath.Join(root, "buf.yaml"),
		[]byte("version: v2\nmodules:\n  - path: ./proto\ndeps:\n  - buf.build/payday/payday:dev\n  - buf.build/orm/orm\n"), 0o644))

	l, err := pdcli.Discover(root)
	x.NoError(err)

	var said string
	for _, v := range pdcli.Doctor(t.Context(), l) {
		said += v.String() + "\n"
	}
	x.Contains(said, "does not exclude proto/ext")
	x.Contains(said, "excludes:")
}

// TestOverlaysAreOnlyMentionedWhenThereAreSome, since an app with none has
// nothing to exclude and should not be told to write a line about it.
func TestOverlaysAreOnlyMentionedWhenThereAreSome(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.WriteFile(filepath.Join(root, "buf.yaml"),
		[]byte("version: v2\nmodules:\n  - path: ./proto\ndeps:\n  - buf.build/payday/payday:dev\n  - buf.build/orm/orm\n"), 0o644))

	l, err := pdcli.Discover(root)
	x.NoError(err)

	var said string
	for _, v := range pdcli.Doctor(t.Context(), l) {
		said += v.String() + "\n"
	}
	x.NotContains(said, "exclude")
}

// TestTheGeneratedMarkerStaysInTheSchema is what [pdcli.DirProto] promises.
//
// A contract is `robot_svc.g.proto`, and every generator downstream names its
// output after the file it read -- so without taking it back off, the app root
// holds `robot_svc.g_grpc.pb.go` and `ts/gen` holds a `robot_svc.g_pb.ts` that
// somebody has to type in an import. The marker says "generated from something
// you wrote", which is as true of those as of the contract, so carried along it
// says nothing and is only in the way.
//
// It is checked against the app rather than by calling the function, because
// what is claimed is about the tree that is committed.
func TestTheGeneratedMarkerStaysInTheSchema(t *testing.T) {
	x := require.New(t)

	root := filepath.Join("..", "apptest")
	proto := filepath.Join(root, pdcli.DirProto)

	x.NoError(filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			// Another app (`second`), a module of its own: its schema is
			// below its own directory, not this one's.
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil && p != root {
				return filepath.SkipDir
			}

			return nil
		}
		if strings.HasPrefix(p, proto) {
			return nil
		}

		x.NotContains(d.Name(), "_svc.g", "%s: the `.g` of a contract left the schema", p)

		return nil
	}))

	// And that the marker is there to begin with, so this does not pass by
	// there being nothing to find.
	vs, err := filepath.Glob(filepath.Join(proto, "*", "*_svc.g.proto"))
	x.NoError(err)
	x.NotEmpty(vs)
}

func TestTheLayoutIsReadAndNotGuessed(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("github.com/acme/thing", l.Module)
	x.Equal(root, l.Root)
	x.Equal(root, l.Work)
}

// TestAnAppBelowItsModuleCarriesThePath is the case that made this read files
// rather than take a flag.
//
// The generated code declares `go_package`, and everything about whether the
// stack compiles is whether that is the import path the files actually land at.
// A guess is written into every generated file and found out three commands
// later as an import cycle.
func TestAnAppBelowItsModuleCarriesThePath(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	deep := filepath.Join(root, "internal", "sub")
	x.NoError(os.MkdirAll(filepath.Join(deep, "proto"), 0o755))

	l, err := pdcli.Discover(deep)
	x.NoError(err)
	x.Equal("github.com/acme/thing/internal/sub", l.Module)
	x.Equal(deep, l.Root)

	// And buf is run from where the workspace begins, not from the app.
	x.Equal(root, l.Work)
	x.Equal("internal/sub/proto", l.Rel(pdcli.DirProto))
}

func TestSomewhereThatIsNotAnAppIsRefused(t *testing.T) {
	x := require.New(t)

	// No proto/.
	root := t.TempDir()
	x.NoError(os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644))
	_, err := pdcli.Discover(root)
	x.ErrorIs(err, pdcli.ErrNoApp)

	// No go.mod, so no module path, so nothing to write into what is generated.
	bare := t.TempDir()
	x.NoError(os.MkdirAll(filepath.Join(bare, "proto"), 0o755))
	_, err = pdcli.Discover(bare)
	x.ErrorIs(err, pdcli.ErrNoApp)
}

// TestEveryPluginRunsOverEverything is the reason payday writes the templates
// instead of an app keeping them.
//
// buf's default strategy runs a plugin once per directory. An entity whose
// tenant is declared in another one is then not a generation target when its
// own file is read -- so the wall is generated with a hole in it, everything
// compiles, and nothing says a word. It is not a preference and there is no app
// for which the other answer is right, which is exactly what makes it payday's
// to decide rather than the app's to remember.
func TestEveryPluginRunsOverEverything(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	l, err := pdcli.Discover(root)
	x.NoError(err)

	for _, v := range pdcli.Templates(l, root) {
		var tmpl struct {
			Plugins []struct {
				Local    []string `yaml:"local"`
				Opt      []string `yaml:"opt"`
				Strategy string   `yaml:"strategy"`
			} `yaml:"plugins"`
		}
		x.NoError(yaml.Unmarshal([]byte(v), &tmpl))
		x.NotEmpty(tmpl.Plugins)

		for _, p := range tmpl.Plugins {
			name := strings.Join(p.Local, " ")
			x.Equal("all", p.Strategy, "%s runs per directory", name)
		}
	}
}

// TestEverythingLandsInOneGoPackage is the other half of the same rule.
//
// Two packages means two sets of ent schemas and no edge between them, and the
// wall is an edge. It is checked by reading the template rather than by
// generating, because the failure is not a compile error in the general case --
// it is a wall that narrows nothing.
func TestEverythingLandsInOneGoPackage(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	l, err := pdcli.Discover(root)
	x.NoError(err)

	// The pass that writes Go is the one with `module=`; the contracts pass
	// writes .proto and has none.
	var seen int
	for _, v := range pdcli.Templates(l, root) {
		for _, line := range strings.Split(v, "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
			if !strings.HasPrefix(line, "module=") {
				continue
			}

			seen++
			x.Equal("module=github.com/acme/thing", line)
		}
	}
	x.Equal(5, seen, "a plugin that writes Go without a module= would land somewhere else")
}

// TestDoctorSaysWhatIsMissingBeforeBufDoes.
func TestDoctorSaysWhatIsMissingBeforeBufDoes(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.WriteFile(filepath.Join(root, "buf.yaml"),
		[]byte("version: v2\nmodules:\n  - path: ./proto\n"), 0o644))

	l, err := pdcli.Discover(root)
	x.NoError(err)

	vs := pdcli.Doctor(t.Context(), l)
	x.NotEmpty(vs)

	var said string
	for _, v := range vs {
		said += v.String() + "\n"
	}

	// The dependency every payday schema imports, missing.
	x.Contains(said, "buf.build/payday/payday")

	// And the generators, which this temporary module has none of. The fix is
	// what to type rather than a description of the problem.
	x.Contains(said, "go get -tool")

	// And buf is **not** among them, which is the difference from every other
	// generator: it is payday that pins the buf a generation runs and payday
	// that fetches it, so there is nothing here for an app to be missing.
	x.NotContains(said, "bufbuild/buf")

	// And the one only `pd gen --ts` runs is asked of an app with a page.
	const ts = "go get -tool github.com/protobuf-orm/protoc-gen-orm-ts"
	x.NotContains(said, ts)

	x.NoError(os.MkdirAll(filepath.Join(root, pdcli.DirTs), 0o755))
	x.NoError(os.WriteFile(filepath.Join(root, pdcli.DirTs, "package.json"), []byte("{}\n"), 0o644))
	said = ""
	for _, v := range pdcli.Doctor(t.Context(), l) {
		said += v.String() + "\n"
	}
	x.Contains(said, ts)
}

// TestATsGenerationSaysWhichToolIsMissing: an app generated before
// protoc-gen-orm-ts was run has a page and no directive for it, and buf's word
// for that is a plugin that failed.
func TestATsGenerationSaysWhichToolIsMissing(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	entity(t, root, "thing.proto", "github.com/acme/thing")
	at := filepath.Join(root, pdcli.DirTs, "node_modules", ".bin", "protoc-gen-es")
	x.NoError(os.MkdirAll(filepath.Dir(at), 0o755))
	x.NoError(os.WriteFile(at, []byte("#!/bin/sh\nexit 1\n"), 0o755))

	l, err := pdcli.Discover(root)
	x.NoError(err)

	err = pdcli.Gen{Layout: l}.Ts(t.Context())
	x.ErrorIs(err, pdcli.ErrNoTsTool)
	x.ErrorContains(err, "go get -tool github.com/protobuf-orm/protoc-gen-orm-ts")
}

// TestAnOverlayForNothingIsFound is the one that would otherwise be silent.
//
// An overlay is merged by name. One named after an entity payday does not have
// is never merged and never mentioned -- the app's extra field simply is not
// there, and the first sign of it is a column that does not exist.
func TestAnOverlayForNothingIsFound(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	dir := filepath.Join(root, pdcli.DirExt, "payday")
	x.NoError(os.MkdirAll(dir, 0o755))
	x.NoError(os.WriteFile(filepath.Join(dir, "holdr.ext.proto"), []byte("edition = \"2023\";\n"), 0o644))

	l, err := pdcli.Discover(root)
	x.NoError(err)

	var said string
	for _, v := range pdcli.Doctor(t.Context(), l) {
		said += v.String() + "\n"
	}
	x.Contains(said, "holdr.ext.proto")
	x.Contains(said, "never merged")

	// And it says what payday does have, since the cause is almost always a
	// typo in the name.
	x.Contains(said, "holder")
}

// TestAnOverlayDoesNotChangeWhatTheFileIs is the one thing an overlay can say
// that is not about what it adds.
//
// The merge unions the file's options, so a `features.field_presence = IMPLICIT`
// copied out of the entity file lands on the **whole contract** -- every field
// of every message in it, including the ones the generator wrote. It was found
// by writing the first hand-written RPC in an app: it took `HasId` off an Add
// request and stopped the build, which is the lucky version. On a field nothing
// calls `Has` on it would change only what "not set" means on the wire.
func TestAnOverlayDoesNotChangeWhatTheFileIs(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.MkdirAll(filepath.Join(root, pdcli.DirExt, "app"), 0o755))

	p := filepath.Join(root, pdcli.DirExt, "app", "thing_svc.ext.proto")
	x.NoError(os.WriteFile(p, []byte(`edition = "2023";

package app;

option features.field_presence = IMPLICIT;

service ThingService {
  rpc Ping(PingRequest) returns (PingRequest);
}

message PingRequest {
  string what = 1;
}
`), 0o644))

	err := pdcli.CheckOverlayFile(p)
	x.Error(err)
	x.ErrorContains(err, "the whole contract")
	x.ErrorContains(err, "Delete the line")
}

// TestAnOverlayMaySayItInsideAMessage, which is about that message and is the
// app's to say.
func TestAnOverlayMaySayItInsideAMessage(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.MkdirAll(filepath.Join(root, pdcli.DirExt, "app"), 0o755))

	p := filepath.Join(root, pdcli.DirExt, "app", "thing_svc.ext.proto")
	x.NoError(os.WriteFile(p, []byte(`edition = "2023";

package app;

message PingRequest {
  option features.field_presence = IMPLICIT;

  string what = 1;
}
`), 0o644))

	x.NoError(pdcli.CheckOverlayFile(p))
}

// TestAnEntityOverlayDoesNotChangeWhatTheFileIs is the same refusal on the
// other merge.
//
// An entity overlay -- `proto/ext/payday/holder.ext.proto` -- is merged onto
// the copy of payday's entity the same way a contract overlay is merged onto
// the contract, so a file-level `features.` in one lands on the whole copied
// entity: every field of every message payday put there. The line is even
// easier to carry into this overlay than into a contract's, because the entity
// file it is written against begins with one -- copying the head of
// `holder.proto` to get started brings it along, and the merge would take it
// without a word.
func TestAnEntityOverlayDoesNotChangeWhatTheFileIs(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// The overlay apptest ships, with the one line an overlay must not say.
	x.NoError(os.WriteFile(l.Path(pdcli.DirExt, "payday", "holder.ext.proto"), []byte(`option features.field_presence = IMPLICIT;

message Holder {
  string idp_subject = 8;
}
`), 0o644))

	err := pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err)
	x.ErrorContains(err, "holder.ext.proto")
	x.ErrorContains(err, "features.")
	x.ErrorContains(err, "Delete the line")
}

// TestALayerThatCannotBeBoundIsFound is the one that waits for a transaction.
//
// `enttx.Rebind` asks for the binder at run time -- `any(s).(Binder[S])` -- so a
// layer with no `WithDriver` is not a compile error anywhere. It is
// `ErrNotBindable` the first time somebody opens a transaction, which is a
// multi-write RPC, and which is not the day the layer was written.
//
// Embedding `Overlay` does not give it. `Overlay` embeds the generated `Server`
// interface and `WithDriver` is deliberately not one of its methods: a promoted
// one would rebind the layer **underneath** this one and answer with a stack
// this layer is not in. So it has to be written once per layer, and forgetting
// it looks exactly like remembering it.
//
// There was going to be a `pd layer add` for this. A generator only helps the
// layer it wrote, and the third layer in an app is written by copying the
// second; a check finds both.
func TestALayerThatCannotBeBoundIsFound(t *testing.T) {
	x := require.New(t)

	root := app(t, "github.com/acme/thing")
	x.NoError(os.MkdirAll(filepath.Join(root, "server", "core"), 0o755))

	write := func(name string, body string) {
		x.NoError(os.WriteFile(filepath.Join(root, "server", "core", name), []byte(body), 0o644))
	}

	// Two layers in one package: one bound, one not. Which is the shape that
	// makes this worth checking -- the bound one beside it is what the unbound
	// one was copied from.
	write("core.go", `package core

import "github.com/acme/thing/api"

type Core struct {
	api.Overlay
}

func (s Core) WithDriver(drv dialect.Driver) (api.Server, error) { return s, nil }

type Catalogue struct {
	api.Overlay
}
`)

	var said string
	for _, v := range pdcli.Doctor(t.Context(), must(pdcli.Discover(root))) {
		said += v.String() + "\n"
	}

	x.Contains(said, "Catalogue is a layer with no WithDriver")
	x.NotContains(said, "Core is a layer", "the one that has it was reported anyway")

	// The fix is what to type, and it reads the way the file around it does:
	// the layer said `api.Overlay`, so the server is `api.Server`.
	x.Contains(said, "var _ enttx.Binder[api.Server] = Catalogue{}")

	// And it has to be `enttx.Rebind` rather than `s.Next().WithDriver(drv)`,
	// which does not compile: `Next()` answers the generated `Server`, and
	// `WithDriver` is deliberately not one of its methods -- a promoted one
	// would rebind the layer underneath this one. A fix that does not build is
	// worse than no fix, since it is read as the shape that was wanted.
	x.Contains(said, "enttx.Rebind(s.Next(), drv)")
	x.NotContains(said, "s.Next().WithDriver")

	// A test file is not an app's layer, and neither is a struct embedding
	// something else.
	write("other.go", `package core

import "github.com/acme/thing/api"

type NotALayer struct {
	api.Server
}
`)
	write("core_test.go", `package core

import "github.com/acme/thing/api"

type Stub struct {
	api.Overlay
}
`)

	said = ""
	for _, v := range pdcli.Doctor(t.Context(), must(pdcli.Discover(root))) {
		said += v.String() + "\n"
	}
	x.NotContains(said, "NotALayer")
	x.NotContains(said, "Stub")
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}

	return v
}

// pkgFile writes one .proto of a named package, optionally claiming to be the
// app's own.
func pkgFile(t *testing.T, root, pkg, name string, own bool) {
	t.Helper()

	dir := filepath.Join(root, "proto", pkg)
	require.NoError(t, os.MkdirAll(dir, 0o755))

	s := "edition = \"2023\";\n\npackage " + pkg + ";\n\noption go_package = \"example.com/app\";\n"
	if own {
		s += "option (payday.app) = {};\n"
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644))
}

// TestASecondPackageIsAllowedWhenOneSaysItIsTheApps.
//
// payday copies its own entities into the app's package, so it has to know
// which one that is, and for one package it reads it. The refusal for two was
// the whole of the answer, and it left no way to say what an app might
// reasonably want: a shared word for the thing several services are about --
// `fleet.Robot` -- with everything one service keeps for itself in a package of
// its own.
//
// `option (payday.app)` is that way, and the reason it is on the **file** is
// that the file already declares the package. Nothing else has to agree with
// anything.
func TestASecondPackageIsAllowedWhenOneSaysItIsTheApps(t *testing.T) {
	x := require.New(t)

	root := app(t, "example.com/app")
	pkgFile(t, root, "acme", "widget.proto", true)
	pkgFile(t, root, "fleet", "robot.proto", false)

	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("acme", l.ProtoPkg, "the one that said so, not the one that sorts first")

	// And that is where payday's own entities are copied to.
	x.Equal(filepath.Join("proto", "acme", "payday"), l.DirPd())
}

// TestTwoPackagesAndNeitherSaysWhich is the refusal that was always there, and
// it now says how to answer it rather than only that it cannot be answered.
func TestTwoPackagesAndNeitherSaysWhich(t *testing.T) {
	x := require.New(t)

	root := app(t, "example.com/app")
	pkgFile(t, root, "acme", "widget.proto", false)
	pkgFile(t, root, "fleet", "robot.proto", false)

	_, err := pdcli.Discover(root)
	x.Error(err)
	x.Contains(err.Error(), "option (payday.app)")
	// Both, because which two disagreed is the thing a reader needs.
	x.Contains(err.Error(), "acme")
	x.Contains(err.Error(), "fleet")
}

// TestTwoPackagesBothSayingSo, which is the one thing worse than neither: the
// option exists to settle where the copies go, so two of it is two answers from
// the mechanism meant to give one.
func TestTwoPackagesBothSayingSo(t *testing.T) {
	x := require.New(t)

	root := app(t, "example.com/app")
	pkgFile(t, root, "acme", "widget.proto", true)
	pkgFile(t, root, "fleet", "robot.proto", true)

	_, err := pdcli.Discover(root)
	x.Error(err)
	x.Contains(err.Error(), "two packages say they are this app's")
}

// TestOnePackageSaysNothing -- an app with one package is every app until it is
// not, and it must not have to learn about any of this.
func TestOnePackageSaysNothing(t *testing.T) {
	x := require.New(t)

	root := app(t, "example.com/app")
	pkgFile(t, root, "acme", "widget.proto", false)

	l, err := pdcli.Discover(root)
	x.NoError(err)
	x.Equal("acme", l.ProtoPkg)
}
