package pdcli_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// genApp is internal/apptest, copied whole -- committed generated tree and all
// -- into a workspace of its own, where a real generation can run without
// touching this checkout.
//
// Three files written around the copy are what let it run offline. payday's
// own proto module is copied in beside it, because `payday.proto` comes from
// the sibling module of this checkout's buf workspace and a temporary tree has
// no workspace to find it in. The committed buf.lock keeps the rest of the
// graph off the network: `orm` and `patch` resolve from buf's cache by the
// pinned commits. And a go.work naming this checkout is how `go tool` finds
// the generators and ent -- they are tools of payday's module and of the
// app's, and a workspace makes every module's tools runnable from anywhere
// under it.
func genApp(t *testing.T) pdcli.Layout {
	t.Helper()
	if testing.Short() {
		t.Skip("runs a real generation")
	}

	x := require.New(t)

	payday, err := filepath.Abs(filepath.Join("..", ".."))
	x.NoError(err)

	root := t.TempDir()
	app := filepath.Join(root, "app")

	// The app as committed, which a clean generation reproduces byte for byte.
	// `ts/` stays behind: [pdcli.Gen.Run] does not touch it, and it holds a
	// node_modules.
	x.NoError(copyDir(filepath.Join(payday, "internal", "apptest"), app, "ts"))
	x.NoError(copyDir(filepath.Join(payday, "proto"), filepath.Join(root, "payday-proto")))

	// The app's go.mod replaces payday with the checkout two directories up,
	// and the SpiceDB adapter its tests import with the module beside that,
	// which is true of internal/apptest and of nothing here: so each is said
	// where it is. Every replace by a relative path, read from the go.mod,
	// rather than the two named: one named here and added there later is a
	// go.mod that names a directory under the temporary one, and every
	// generation below failing on a missing go.mod.
	read := exec.Command("go", "mod", "edit", "-json")
	read.Dir = app
	out, err := read.Output()
	x.NoError(err)
	var mod struct {
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	x.NoError(json.Unmarshal(out, &mod))
	for _, r := range mod.Replace {
		if r.New.Version != "" || filepath.IsAbs(r.New.Path) {
			continue
		}
		edit := exec.Command("go", "mod", "edit", "-replace", r.Old.Path+"="+filepath.Join(payday, "internal", "apptest", r.New.Path))
		edit.Dir = app
		out, err := edit.CombinedOutput()
		x.NoError(err, "%s", out)
	}

	// This checkout's own go directive, so the temporary workspace never
	// claims less than the modules it uses.
	b, err := os.ReadFile(filepath.Join(payday, "go.work"))
	x.NoError(err)
	goLine := regexp.MustCompile(`(?m)^go .*$`).Find(b)
	x.NotNil(goLine)

	b, err = os.ReadFile(filepath.Join(payday, "buf.lock"))
	x.NoError(err)

	for name, v := range map[string][]byte{
		"buf.yaml": []byte(`version: v2
modules:
  - path: ./payday-proto
    name: buf.build/payday/payday
  - path: ./app/proto
    excludes:
      - app/proto/ext
deps:
  - buf.build/orm/orm
  - buf.build/patch/patch
`),
		"buf.lock": b,
		"go.work":  []byte(string(goLine) + "\n\nuse (\n\t./app\n\t" + payday + "\n)\n"),
	} {
		x.NoError(os.WriteFile(filepath.Join(root, name), v, 0o644))
	}

	l, err := pdcli.Discover(app)
	x.NoError(err)

	return l
}

// copyDir lays src under dst, leaving behind whatever skip names at the top.
func copyDir(src string, dst string, skip ...string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}

		out := filepath.Join(dst, rel)
		if d.IsDir() {
			if slices.Contains(skip, rel) {
				return fs.SkipDir
			}

			return os.MkdirAll(out, 0o755)
		}

		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}

		return os.WriteFile(out, b, 0o644)
	})
}

// TestAnEditedCopyIsCaughtByCheck.
//
// Everything under `proto/<pkg>/payday/` is rewritten on every generation, and
// the README written beside the copies says an edit lasts until the next one.
// [pdcli.Gen.Check] is that next one: it runs the same generation the real one
// does and answers with what moved, so an edited copy has to come back as "out
// of date" -- CI proves the exit-0 case on a clean tree, and nothing else
// exercises this half of the contract.
func TestAnEditedCopyIsCaughtByCheck(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	at := filepath.Join(l.Root, l.DirPd(), "holder.proto")
	b, err := os.ReadFile(at)
	x.NoError(err)

	const edit = "// A hand edit, which the README beside this file says will not last.\n"
	x.NoError(os.WriteFile(at, append(b, edit...), 0o644))

	vs, err := pdcli.Gen{Layout: l}.Check(t.Context())
	x.NoError(err)
	x.Contains(vs, pdcli.Changed{
		Path: filepath.ToSlash(filepath.Join(l.DirPd(), "holder.proto")),
		How:  pdcli.Stale,
	})

	// Check **writes** -- a tree that was out of step is in step afterwards --
	// so the edit is not restored, it is overwritten: the file is what the
	// generation says again, and the report is the only trace the edit leaves.
	b, err = os.ReadFile(at)
	x.NoError(err)
	x.NotContains(string(b), edit)
}

// TestAnOverlayAddsAnIndexToPaydaysEntity.
//
// An overlay's `option (orm.message)` was dropped whole: payday's entity
// declares the same option, and the merge kept payday's. So an app could add
// a field to Holder and not the index that makes it a key -- "who is this
// subject in this tenant" is unique per tenant, which `unique: true` on the
// field cannot say. The merge now appends the overlay's indexes to payday's,
// and keeps payday's word on a value both set, which is what "adding, never
// overriding" means for an option.
func TestAnOverlayAddsAnIndexToPaydaysEntity(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	at := filepath.Join(l.Path(pdcli.DirExt), "payday", "holder.ext.proto")
	b, err := os.ReadFile(at)
	x.NoError(err)

	const option = `message Holder {
  option (orm.message) = {
    rpc: {get: {}}
    indexes: [
      {name: "idp", refs: [{name: "idp_subject", number: 8}, {name: "tenant", number: 2}], unique: true}
    ]
  };
`
	const idp = `{name: "idp", refs: [{name: "idp_subject", number: 8}, {name: "tenant", number: 2}], unique: true},`

	// Into the option the overlay declares already, when it declares one: a
	// message says an option once, and a second would be a schema nothing
	// compiles. The reference app's holder declares one, for the index its
	// accounts are resolved by (payday#184).
	src := string(b)
	x.Contains(src, "message Holder {\n")
	if i := strings.Index(src, "  option (orm.message) = {\n"); i >= 0 {
		head, rest := src[:i], src[i:]
		// And into its `rpc` when it says one: the reference app's asks for
		// an Apply there.
		if strings.Contains(rest, "    rpc: {") {
			rest = strings.Replace(rest, "    rpc: {", "    rpc: {get: {}, ", 1)
		} else {
			rest = strings.Replace(rest, "  option (orm.message) = {\n", "  option (orm.message) = {\n    rpc: {get: {}}\n", 1)
		}
		x.Contains(rest, "    indexes: [\n")
		rest = strings.Replace(rest, "    indexes: [\n", "    indexes: [\n      "+idp+"\n", 1)
		src = head + rest
	} else {
		src = strings.Replace(src, "message Holder {\n", option, 1)
	}
	x.NoError(os.WriteFile(at, []byte(src), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	b, err = os.ReadFile(filepath.Join(l.Root, l.DirPd(), "holder.proto"))
	x.NoError(err)
	merged := string(b)
	x.Contains(merged, `name: "slug"`, "payday's index went")
	x.Contains(merged, `name: "idp"`, "the overlay's index was dropped")
	// A verb both sides name is named once: the overlay says payday's `get` again,
	// which adds nothing, and the merged option still has each of payday's four.
	for _, verb := range []string{"add: {}", "get: {}", "patch: {}", "erase: {}"} {
		x.Equal(1, strings.Count(merged, verb), "%s is not in the merged option once", verb)
	}

	b, err = os.ReadFile(filepath.Join(l.Path(pdcli.DirEnt), "schema", "holder.go"))
	x.NoError(err)
	x.Contains(string(b), `index.Fields("idp_subject", "tenant_id")`, "the merged proto has the index and the ent schema does not")

	t.Run("and one that adds to payday's declaration is refused", func(t *testing.T) {
		x := require.New(t)

		// Merged like the index is, since payday's Holder declares this option
		// too -- and what it adds is what payday left unset on purpose.
		const tenancy = `message Holder {
  option (payday.entity) = {tenanted: {via: "tenant"}};
`
		b, err := os.ReadFile(at)
		x.NoError(err)
		// Into the option the overlay declares already, when it declares one:
		// the reference app's says its Holder's page there.
		src := string(b)
		if strings.Contains(src, "  option (payday.entity) = {\n") {
			src = strings.Replace(src, "  option (payday.entity) = {\n", "  option (payday.entity) = {\n    tenanted: {via: \"tenant\"}\n", 1)
		} else {
			src = strings.Replace(src, "message Holder {\n", tenancy, 1)
		}
		x.NoError(os.WriteFile(at, []byte(src), 0o644))

		err = pdcli.Gen{Layout: l}.Run(t.Context())
		x.Error(err, "an overlay wrote payday's tenancy quietly")
		x.Contains(err.Error(), "(payday.entity) tenanted is not payday's")
	})
}

// TestAnOverlayOfPaydaysEntitySaysWhatItSays: a value an overlay of payday's
// entity says where payday's says another is what the copy says, and then
// what generation allows or refuses by its path.
//
// The merge keeps the base's word for a scalar both sides set, so `list: {max:
// 500}` on payday's Holder was a copy that still said `max: 100` and a server
// that capped a page at a hundred, with nothing printed. The
// reference app says a page of forty and a cap of a hundred and twenty on its
// Holder, and that is what the copy and the server say; a domain said on it is
// refused, where it was merged away.
func TestAnOverlayOfPaydaysEntitySaysWhatItSays(t *testing.T) {
	x := require.New(t)

	l := genApp(t)
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	b, err := os.ReadFile(filepath.Join(l.Root, l.DirPd(), "holder.proto"))
	x.NoError(err)
	x.Contains(string(b), "      size: 40\n      max: 120\n", "the overlay's page is not the copy's")
	x.Contains(string(b), `{name: "labels"}`, "payday's rest of the list went")

	b, err = os.ReadFile(l.Path(pdcli.DirPd_, "pd.g.go"))
	x.NoError(err)
	x.Regexp(`HolderPageSize\s+= 40\n`, string(b))
	x.Regexp(`HolderPageLimit = 120\n`, string(b))
	x.Regexp(`TenantPageLimit = 100\n`, string(b), "and Tenant's is payday's, which it did not say")

	at := filepath.Join(l.Path(pdcli.DirExt), "payday", "holder.ext.proto")
	b, err = os.ReadFile(at)
	x.NoError(err)
	const page = "    list: {size: 40, max: 120}\n"
	x.Contains(string(b), page)
	x.NoError(os.WriteFile(at, []byte(strings.Replace(string(b), page, page+"    domain: 99\n", 1)), 0o644))

	err = pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err, "an overlay renumbered payday's Holder quietly")
	x.Contains(err.Error(), "(payday.entity) domain is not payday's")
}

// TestAnOverlayOfPaydaysEntityKeepsWhatItReserves.
//
// protobuf-merge keeps the base's `reserved` in a message both sides declare
// and drops the overlay's, so a number an app took out of Holder was merged
// into the copy without it and nothing stopped it being spent again -- where
// the same line in a message only a service overlay declares reached the
// contract. The copy says what the overlay reserves now, and the generation
// compiling it is the proof that it is said in a way protoc takes.
func TestAnOverlayOfPaydaysEntityKeepsWhatItReserves(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	at := filepath.Join(l.Path(pdcli.DirExt), "payday", "holder.ext.proto")
	b, err := os.ReadFile(at)
	x.NoError(err)
	src := string(b)
	x.Contains(src, "message Holder {\n")
	src = strings.Replace(src, "message Holder {\n", `message Holder {
  // A string once, at 16; a number does not change its type.
  reserved 16, 30 to 32;
  reserved nickname;

`, 1)
	x.NoError(os.WriteFile(at, []byte(src), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	b, err = os.ReadFile(filepath.Join(l.Root, l.DirPd(), "holder.proto"))
	x.NoError(err)
	merged := string(b)
	x.Contains(merged, "  // A string once, at 16; a number does not change its type.\n  reserved 16, 30 to 32;\n")
	x.Contains(merged, "  reserved nickname;\n")

	// And a second generation over the copy says them once still.
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	b, err = os.ReadFile(filepath.Join(l.Root, l.DirPd(), "holder.proto"))
	x.NoError(err)
	x.Equal(merged, string(b))
}

// TestAnOverlayNothingMergesIsRefused.
//
// The merge walks the **contracts** and looks up an overlay beside each one, so
// an overlay whose name matches no contract is never visited: it generates
// cleanly, merges nothing, and the first sign is a method that is not there.
// A typo in a filename is the likeliest cause, and it is the one mistake in
// this directory with no symptom until much later.
//
// `doctor` already says this about **entity** overlays, in almost these words.
// This is the same sentence for the other kind, and it is said at generation
// rather than at doctor because that is where it costs nothing to hear.
func TestAnOverlayNothingMergesIsRefused(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// Beside a real one, so what is being tested is the name and not the
	// directory: `robot_svc.ext.proto` is merged and this is not.
	at := filepath.Join(l.Path(pdcli.DirExt), "app", "robto_svc.ext.proto")

	b, err := os.ReadFile(filepath.Join(l.Path(pdcli.DirExt), "app", "robot_svc.ext.proto"))
	x.NoError(err)
	x.NoError(os.WriteFile(at, b, 0o644))

	err = pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err, "an overlay that reaches nothing generated quietly")
	x.Contains(err.Error(), "robto_svc.ext.proto")
	x.Contains(err.Error(), "never merged")

	t.Run("and the one beside it still is", func(t *testing.T) {
		x := require.New(t)

		x.NoError(os.Remove(at))
		x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	})
}

// TestAnOverlayThatRedeclaresAGeneratedRpcIsRefused.
//
// `protobuf-merge` matches rpcs by name and emits the **overlay's** request,
// response and body, so a redeclaration wins -- and it wins in the direction
// that matters, since the generated one is the one with the wall, the trail and
// the narrowing behind it. Its `Strict` mode does not help: the conflict kinds
// it reports cover fields and editions, and there is none for an rpc at all.
//
// An app's own file said the opposite in a comment, for months: *generation
// refuses one that redeclares something payday generated.* It did not. This is
// what makes that sentence true.
func TestAnOverlayThatRedeclaresAGeneratedRpcIsRefused(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	at := filepath.Join(l.Path(pdcli.DirExt), "app", "robot_svc.ext.proto")
	b, err := os.ReadFile(at)
	x.NoError(err)

	// `Get` is the generator's, and the most valuable one to quietly replace:
	// it is the read every narrowing hangs off.
	const shadow = "\n\nservice RobotService {\n  rpc Get(RobotGetRequest) returns (Robot);\n}\n"
	x.NoError(os.WriteFile(at, append(b, shadow...), 0o644))

	err = pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err, "an overlay replaced a generated rpc quietly")
	x.Contains(err.Error(), "rpc Get")
	x.Contains(err.Error(), "An overlay **adds**")

	t.Run("and one that only adds is fine", func(t *testing.T) {
		x := require.New(t)

		x.NoError(os.WriteFile(at, b, 0o644))
		x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	})
}

// TestAServiceOverlayThatSaysAGeneratedFieldAgainIsRefused, at `pd gen`, as
// the app's author reads it.
//
// `protobuf-merge` takes a field an overlay says again whole -- its type, its
// presence, its options -- and keeps nothing of the generated one, and it and
// `pd gen` exited 0 and said nothing: with the overlay below, the merged
// contract's `hours` had lost the `features.field_presence = IMPLICIT` the
// generator gave it, which the overlay never mentioned (payday#316).
func TestAServiceOverlayThatSaysAGeneratedFieldAgainIsRefused(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// The test app has no overlay of its Machine's contract, so this is the
	// whole of one, as an app's author would start it.
	at := filepath.Join(l.Path(pdcli.DirExt), "app", "machine_svc.ext.proto")
	const head = "edition = \"2023\";\n\npackage app;\n\noption go_package = \"github.com/lesomnus/payday/internal/apptest\";\n\n"
	x.NoError(os.WriteFile(at, []byte(head+`message MachineAddRequest {
  string note = 900;
  int64 hours = 9 [deprecated = true];
}
`), 0o644))

	err := pdcli.Gen{Layout: l}.Run(t.Context())
	x.Error(err, "an overlay replaced a generated field quietly")
	x.ErrorContains(err, `machine_svc.ext.proto: message MachineAddRequest says field 9 again, which the contract's message already has.

    the contract's: int64 hours = 9 [features.field_presence = IMPLICIT];
    the overlay's:  int64 hours = 9 [deprecated = true];

The merge would take the overlay's field whole`)
	x.ErrorContains(err, "Add what is wanted at a number MachineAddRequest leaves empty")

	t.Run("and one that only adds is fine", func(t *testing.T) {
		x := require.New(t)

		x.NoError(os.WriteFile(at, []byte(head+"message MachineAddRequest {\n  string note = 900;\n}\n"), 0o644))
		x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

		b, err := os.ReadFile(filepath.Join(l.Root, pdcli.DirProto, "app", "machine_svc.g.proto"))
		x.NoError(err)
		x.Contains(string(b), "string note = 900;")
	})

	// payday's half is merged before the app's, so its List is the
	// contract's to the app as much as the generator's Add is.
	t.Run("and a field of payday's half, a List's request", func(t *testing.T) {
		x := require.New(t)

		ext := filepath.Join(l.Path(pdcli.DirExt), "app", "robot_svc.ext.proto")
		b, err := os.ReadFile(ext)
		x.NoError(err)
		x.NoError(os.WriteFile(ext, append(b, "\nmessage RobotListRequest {\n  int64 size = 2;\n}\n"...), 0o644))

		err = pdcli.Gen{Layout: l}.Run(t.Context())
		x.Error(err)
		x.ErrorContains(err, "robot_svc.ext.proto: message RobotListRequest says field 2 again, which the contract's message already has.\n\n"+
			"    the contract's: int32 size = 2 [features.field_presence = IMPLICIT];")
	})
}

// TestAGenerationRunsOnWhatTheLastOneWrote.
//
// A contract the last generation wrote is an input to this one if it is left
// where buf reads, so each is removed first -- and the removal once reached
// one directory down, which is where an app's own contracts are and not where
// payday's are. Theirs are beside the copies, a directory further. This app's
// holder has an edge to its robot, so the holder's contract imports the
// robot's: the removal took the robot's away and left the holder's importing
// it, and every generation after the first failed on a file nobody could find.
func TestAGenerationRunsOnWhatTheLastOneWrote(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	b, err := os.ReadFile(filepath.Join(l.Root, l.DirPd(), "holder_svc.g.proto"))
	x.NoError(err)
	x.Contains(string(b), `import "app/robot_svc.g.proto";`,
		"the case this is about: one of payday's contracts importing one of the app's")

	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()), "and again, on what that one wrote")
}

// TestAModuleInsideTheAppIsNotSwept.
//
// A generation sweeps away the generated Go it did not write, wherever it is,
// because the messages are the one thing that lands wherever `go_package`
// says. The sweep did not stop at a go.mod. levyan keeps its API in a module
// of its own at `api/`, so that an app can import it without levyan's payday
// in its graph, and `pd gen` deleted that module's `.pb.go`: files another
// generator wrote, in a module this generation does not write into.
//
// And `pd gen --check` deleted them too, and said the tree was in step. It
// compared only what it hashed, which was the places a generation writes and
// not every place the sweep removes from (payday#189). So a check that took a
// file anywhere else passed.
func TestAModuleInsideTheAppIsNotSwept(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// Laid out as levyan's is: the module at `api/`, and what its own
	// generation wrote two directories below that.
	api := map[string]string{
		"api/go.mod": "module example.com/api\n\ngo 1.25.0\n",
		"api/levyan/v1/price_book.pb.go": "// Code generated by protoc-gen-go. DO NOT EDIT.\n\n" +
			"package levyanv1\n",
		"api/levyan/v1/price_book_grpc.pb.go": "// Code generated by protoc-gen-go-grpc. DO NOT EDIT.\n\n" +
			"package levyanv1\n",
	}
	for name, v := range api {
		at := filepath.Join(l.Root, name)
		x.NoError(os.MkdirAll(filepath.Dir(at), 0o755))
		x.NoError(os.WriteFile(at, []byte(v), 0o644))
	}

	kept := func(x *require.Assertions, by string) {
		for name, v := range api {
			b, err := os.ReadFile(filepath.Join(l.Root, name))
			x.NoError(err, "%s took %s, which is another module's", by, name)
			x.Equal(v, string(b), "%s rewrote %s, which is another module's", by, name)
		}
	}

	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	kept(x, "pd gen")

	// In step, since `pd gen` has just written it: and nothing of the other
	// module is said to be missing from it.
	vs, err := pdcli.Gen{Layout: l}.Check(t.Context())
	x.NoError(err)
	x.Empty(vs)
	kept(x, "pd gen --check")

	t.Run("and what the generation takes, the check says it took", func(t *testing.T) {
		x := require.New(t)

		// The app's own module, and generated Go this generation does not
		// write: the messages where `go_package` used to put them. The sweep
		// is for exactly this, and takes it.
		b, err := os.ReadFile(filepath.Join(l.Root, "robot.pb.go"))
		x.NoError(err)
		moved := filepath.Join(l.Root, "old", "robot.pb.go")
		x.NoError(os.MkdirAll(filepath.Dir(moved), 0o755))
		x.NoError(os.WriteFile(moved, b, 0o644))

		// And a contract below the directories the check looked in, of an
		// entity that is no longer there. Contracts are removed at every depth
		// before they are written again.
		stray := filepath.Join(l.Root, pdcli.DirProto, "app", "fleet", "drone_svc.g.proto")
		x.NoError(os.MkdirAll(filepath.Dir(stray), 0o755))
		x.NoError(os.WriteFile(stray, []byte("edition = \"2023\";\n\npackage app.fleet;\n"), 0o644))

		vs, err := pdcli.Gen{Layout: l}.Check(t.Context())
		x.NoError(err)
		x.Equal([]pdcli.Changed{
			{Path: "old/robot.pb.go", How: pdcli.Orphan},
			{Path: "proto/app/fleet/drone_svc.g.proto", How: pdcli.Orphan},
		}, vs)

		for _, p := range []string{moved, stray} {
			_, err := os.Stat(p)
			x.ErrorIs(err, fs.ErrNotExist, "%s is still there", p)
		}
		kept(x, "pd gen --check")
	})
}
