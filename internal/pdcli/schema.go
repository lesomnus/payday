package pdcli

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/graph/gogen"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"

	"github.com/lesomnus/payday/internal/pdgen"
)

// Reading the app's own schema, which is what `doctor` said it did and did not.
//
// The sentence was *reads the schema the way the generator does, so that
// everything `pd gen` refuses is refused here too*, and what stood under it
// globbed payday's shipped entity files and checked that overlay **filenames**
// matched. It never opened the app's protos. So an entity `pd gen` refuses
// outright -- a domain already taken, a `watch:` with no `list:`, a tenant path
// through a mutable edge -- got *looks like an app that generates* and exit 0.
//
// That is worse than not checking. Somebody reads the sentence, trusts the exit
// code, and finds out from `pd gen` in CI or from a generated file that will
// not compile.
//
// # Why it costs a buf
//
// Because reading a schema the way the generator does means reading what the
// generator is handed, and that is a `CodeGeneratorRequest` -- descriptors with
// every import resolved and every custom option in its concrete type. Parsing
// the files here would be a second, worse compiler, and the findings it
// invented would be about its own gaps.
//
// So this shells out for a descriptor set and walks the same path the plugin
// does: descriptors, `protogen`, the orm graph, `pdgen.Read`. It is one `buf
// build`, which is the cheapest thing `pd gen` already does on every run.

// doctorEntities reads the app's schema and answers with what `pd gen` would
// refuse, and then with what it would accept and still keep too much of.
//
// One refusal, not many: `pdgen.Read` stops at the first thing it cannot
// accept, so a list of them would be a list of one wearing a plural.
func doctorEntities(ctx context.Context, l Layout) []Finding {
	// An app that has never generated has no `buf.lock`, so its imports do not
	// resolve and there is no schema here to read -- only the same list of
	// unresolved imports for every app in that state.
	//
	// Silent rather than reported, and the reason is what the next thing they
	// type is: `pd gen` writes the lock and fetches. A finding here would be a
	// fatal about a state that fixes itself, on the one run where somebody is
	// least able to tell a real problem from a first-time one.
	if _, err := os.Stat(filepath.Join(l.Work, "buf.lock")); err != nil {
		return nil
	}

	fs, err := describe(ctx, l)
	if err != nil {
		// A schema that does not **compile** is not this check's finding to
		// report: buf says so itself, in its own words, with a line and a
		// column. Repeating it here in worse words would bury the one thing
		// this function knows that buf does not.
		return []Finding{{
			What:  "the schema does not compile, so nothing further can be said about it",
			Fix:   strings.TrimRight(err.Error(), "\n"),
			Fatal: true,
		}}
	}

	generate, err := mine(l, fs)
	if err != nil {
		return []Finding{{What: fmt.Sprintf("cannot read %s/: %s", DirProto, err), Fatal: true}}
	}

	schema, err := read(fs, generate)
	if err != nil {
		return []Finding{{
			What:  "pd gen would refuse this schema: " + err.Error(),
			Fatal: true,
		}}
	}

	// What it accepts and the trail still keeps too much of: a field that may
	// hold a person and that the schema says nothing about. See personal.go.
	// And what it accepts and a check of the rows then does not look at: a
	// kind kept off the trail that holds a secret. See doctor_trail.go.
	// And of an app that keeps a past, what it accepts and the past then gets
	// wrong, and its lock as a generation would hold it. See doctor_past.go.
	// And of an app that declares meters, whether anything reads them, and of
	// a reader, whether it runs. See doctor_meter.go. And of an app that
	// declares entitlements, whether anything keeps the copy and reads it, and
	// of a follower, whether it has a source and runs. See doctor_entitle.go.
	// And of an app whose holders are memberships of accounts, whether each
	// method an account calls as itself says what it reads, and whether a
	// resolver serves a call as one. See doctor_account.go. And of an app
	// with a column of payday's that an earlier build named otherwise, or an
	// entity the schema renamed, whether its migration moves it first. See
	// doctor_rename.go. And of an app that keeps its notifications for so many
	// days, whether anything erases them after. See doctor_notify.go. And of a
	// notification payload, what of it may be free text or about somebody. See
	// doctor_payload.go. And of a list's range, whether an index holds the
	// field it bounds. See doctor_range.go. And of an app that migrates its
	// store, whether the store is marked with the payday that did, and asked
	// before it is served. See doctor_store.go.
	vs := append(doctorPersonal(schema), doctorTrailOff(schema)...)
	vs = append(vs, doctorMeters(l, schema)...)
	vs = append(vs, doctorClosed(l, schema.Closes())...)
	vs = append(vs, doctorEntitlements(l, schema)...)
	vs = append(vs, doctorAccounts(l, schema)...)
	vs = append(vs, doctorRenames(l, pdgen.ColumnRenames(schema))...)
	vs = append(vs, doctorTableRenames(l, pdgen.TableRenames(schema))...)
	vs = append(vs, doctorStore(l, schema)...)
	vs = append(vs, doctorNotify(l, schema)...)
	vs = append(vs, doctorPayloads(schema)...)
	vs = append(vs, doctorRanges(schema)...)

	return append(vs, doctorPast(l, schema)...)
}

// describe is the app's schema as descriptors, from buf: the whole workspace,
// or the inputs named.
func describe(ctx context.Context, l Layout, inputs ...string) (*descriptorpb.FileDescriptorSet, error) {
	name, err := Buf(ctx)
	if err != nil {
		return nil, err
	}

	// To a file rather than to a pipe: `buf build -o -` writes an image, and an
	// image is a superset that carries more than a descriptor set does. Named
	// with the extension, because that is how buf decides the format.
	out, err := os.CreateTemp("", "*.binpb")
	if err != nil {
		return nil, err
	}
	out.Close()
	defer os.Remove(out.Name())

	cmd := exec.CommandContext(ctx, name, append(append([]string{"build"}, inputs...), "-o", out.Name())...)
	cmd.Dir = l.Work

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w\n%s%s", err, stderr.String(), whyStale(l.Work, stderr.Bytes()))
	}

	b, err := os.ReadFile(out.Name())
	if err != nil {
		return nil, err
	}

	v := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(b, v); err != nil {
		return nil, err
	}

	return v, nil
}

// mine is which of those files are the app's own.
//
// # Why it walks the disk rather than filtering the set
//
// Because buf names a file relative to the **module** root, which is
// `proto/` -- so the app's `app/holder.proto` and the dependency's
// `payday/entity.proto` are two paths of the same shape and there is nothing in
// either to tell them apart. A prefix rule over the set would have to know
// which top-level names are somebody else's, which is a list that goes stale
// the first time payday publishes a second module.
//
// What is on disk under `proto/` **and** in the image is the app's by
// definition, generated files included -- and those are its own too: an app that
// regenerated into a state `pd gen` would refuse should hear about it here.
func mine(l Layout, fs0 *descriptorpb.FileDescriptorSet) ([]string, error) {
	root := l.Path(DirProto)

	// What buf compiled, which is not everything under `proto/`: an overlay in
	// `ext/` is **merged** into a generated file rather than compiled beside it,
	// so it has no descriptor and naming one as a generation target is an error
	// about a file that is doing exactly what it should.
	built := map[string]bool{}
	for _, f := range fs0.GetFile() {
		built[f.GetName()] = true
	}

	var vs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".proto") {
			return nil
		}

		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}

		if v := filepath.ToSlash(rel); built[v] {
			vs = append(vs, v)
		}

		return nil
	})

	return vs, err
}

// read walks the path the plugin walks: descriptors, protogen, the orm graph,
// and the generator's own reader.
func read(fs *descriptorpb.FileDescriptorSet, generate []string) (*pdgen.Schema, error) {
	if len(generate) == 0 {
		return nil, fmt.Errorf("no schema found under %s/", DirProto)
	}

	p, err := protogen.Options{}.New(&pluginpb.CodeGeneratorRequest{
		FileToGenerate: generate,
		ProtoFile:      fs.GetFile(),
	})
	if err != nil {
		return nil, err
	}

	g := graph.NewGraph()
	if err := gogen.ParseFiles(context.Background(), g, p.Files); err != nil {
		return nil, fmt.Errorf("orm: %w", err)
	}

	return pdgen.Read(g, p.Files)
}
