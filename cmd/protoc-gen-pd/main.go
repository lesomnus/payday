// protoc-gen-pd writes what a payday schema declared into the code that
// enforces it.
//
// It reads the `(payday.entity)` option beside what `orm` already says, and
// emits one file holding the domain of each entity, the minter that stamps
// identifiers with it, and the wall that narrows every read to the tenants a
// caller may see.
//
// It also **refuses to generate** a schema that left any of those unsaid. That
// is the half worth having: an entity with no domain hands out identifiers that
// say nothing, and an entity that never said whether it is behind the wall sits
// outside it while everything goes on compiling.
//
//	plugins:
//	  - local: [go, tool, github.com/lesomnus/payday/cmd/protoc-gen-pd]
//	    out: .
//	    opt:
//	      - module=github.com/acme/app
//	      - ent=internal/ent
//	      - bare=server/bare
//	      - out=server/pd
//	    strategy: all
//
// `strategy: all` is not optional. The default runs a plugin once per
// directory, and an entity whose tenant is declared in another one is then not
// a generation target when its own file is read.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/graph/gogen"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/gofeaturespb"
	"google.golang.org/protobuf/types/pluginpb"

	"github.com/lesomnus/payday/internal/pdgen"
)

type opts struct {
	// Ent and Bare are where the other generators were told to put the ent
	// runtime and the generated servers, relative to the module root.
	Ent  string
	Bare string

	// Out is where this plugin's own file goes.
	Out  string
	Name string

	// Stage says which pass this is. A List is an RPC, so it has to be in the
	// contract before the messages and the servers are generated from it --
	// which means this plugin runs twice: once beside protoc-gen-orm-service
	// writing proto, and once with the rest writing Go.
	Stage string

	// Payday is the payday this generation was run from, as a version, and it
	// is written into the one Go file this plugin owns.
	//
	// It is handed over rather than read here: this runs as a plugin under
	// `buf`, in whatever directory buf chose, and the question is about the
	// **app's** module graph. `pdcli.PaydayVersion` asks it where it can be
	// answered.
	Payday string
}

func main() {
	o := opts{
		Ent:    "internal/ent",
		Bare:   "server/bare",
		Out:    "server/pd",
		Name:   "pd.g.go",
		Payday: "(devel)",
	}

	var fs flag.FlagSet
	fs.StringVar(&o.Ent, "ent", o.Ent, "directory of the ent runtime, relative to the module root")
	fs.StringVar(&o.Bare, "bare", o.Bare, "directory of the generated servers")
	fs.StringVar(&o.Out, "out", o.Out, "directory this plugin writes into")
	fs.StringVar(&o.Name, "name", o.Name, "name of the file this plugin writes")
	fs.StringVar(&o.Stage, "stage", "go", "which pass: `proto` writes the List into the contract, `ts` the domain table, the store's declarations and the event registry, `go` everything else")
	fs.StringVar(&o.Payday, "version", o.Payday, "the payday this generation is from, stamped into the generated package")

	// An ent package is imported under a name of payday's, which its path
	// carries until the import is written; see [pdgen.Paths.EntPkg].
	//
	// And the messages are taken to be generated with the opaque API, which
	// is what `pd gen` tells protoc-gen-go: the accessors this plugin writes
	// are asked of protogen ([pdgen.Accessors]), and what it answers depends
	// on the API, which is protoc-gen-go's option and not this plugin's to
	// know. `default_api_level` and `apilevelM<file>`, given to this plugin as
	// they are to protoc-gen-go, say otherwise, and so does a file's own
	// `features.(pb.go).api_level`.
	protogen.Options{
		ParamFunc:         fs.Set,
		ImportRewriteFunc: pdgen.RewriteImport,
		DefaultAPILevel:   gofeaturespb.GoFeatures_API_OPAQUE,
	}.Run(func(p *protogen.Plugin) error {
		return run(context.Background(), p, o)
	})
}

func run(ctx context.Context, p *protogen.Plugin, o opts) error {
	p.SupportedEditionsMinimum = descriptorpb.Edition_EDITION_PROTO2
	p.SupportedEditionsMaximum = descriptorpb.Edition_EDITION_MAX
	p.SupportedFeatures = uint64(0 |
		pluginpb.CodeGeneratorResponse_FEATURE_PROTO3_OPTIONAL |
		pluginpb.CodeGeneratorResponse_FEATURE_SUPPORTS_EDITIONS,
	)

	g := graph.NewGraph()
	if err := gogen.ParseFiles(ctx, g, p.Files); err != nil {
		return fmt.Errorf("read the schema: %w", err)
	}

	s, err := pdgen.Read(g, p.Files)
	if err != nil {
		return err
	}
	if len(s.Entities) == 0 && len(s.Resources) == 0 {
		return nil
	}

	// Here rather than in `pdgen.Read`, because what makes this true is `pd
	// gen` having copied payday's entities in and a library caller has not.
	// See [pdgen.CheckOwn] for what goes missing quietly without it.
	if len(s.Entities) > 0 {
		if err := pdgen.CheckOwn(s); err != nil {
			return err
		}
		if err := pdgen.CheckAppDomains(s); err != nil {
			return err
		}
	}

	// The module root is where the message package lives, and everything else
	// is named relative to it -- the same way the orm generators are told
	// about it.
	src := sourceOf(p, s)
	if src == nil {
		return fmt.Errorf("no file to take the module path from")
	}

	switch o.Stage {
	case "proto":
		return writeProto(p, s, src, o)

	case "ts":
		// One file for the whole schema rather than one per source, because
		// what it holds is a table: an app registers every domain there is or
		// registers none, and splitting it would make importing half of it a
		// thing that compiles.
		out := p.NewGeneratedFile("domains.ts", "")
		out.P(pdgen.Ts(s))

		// Where each entity's messages landed, which only the plugin knows:
		// protoc-gen-es keeps the directory a .proto was in and renames the
		// file, and the store's declarations import from there.
		at := map[protoreflect.FullName]string{}
		svc := map[protoreflect.FullName]string{}
		for _, f := range p.Files {
			if !f.Generate {
				continue
			}
			for _, m := range f.Messages {
				at[m.Desc.FullName()] = f.Desc.Path()
			}

			// And where the services landed, which is another file: the
			// contract is generated beside the schema rather than into it, so
			// nothing reachable from a message descriptor points at it.
			for _, v := range f.Services {
				svc[v.Desc.FullName()] = f.Desc.Path()
			}
		}

		ent := p.NewGeneratedFile("entities.ts", "")
		ent.P(pdgen.TsEntities(s, func(v *pdgen.Entity) pdgen.TsSource {
			// By name, the way the Go half finds it: `RobotService` answers
			// about `Robot`. An entity that is stored and not served has none,
			// and then the declaration carries none.
			p := ""
			if at, ok := svc[v.FullName()+"Service"]; ok {
				p = pdgen.TsImport(at)
			}

			return pdgen.TsSource{Msg: pdgen.TsImport(at[v.FullName()]), Svc: p}
		}))

		// The event messages, as a registry a transport is handed. Written
		// whether or not there is a past, so that a page passes it from the day
		// it is made; see [pdgen.TsEvents].
		ev := p.NewGeneratedFile("events.ts", "")
		ev.P(pdgen.TsEvents(s, pdgen.TsEventSource))

		return nil
	}
	if err := pdgen.ValidateReadResources(s, p.Files); err != nil {
		return err
	}

	// Each Go package of the schema is a client another app may link, and
	// says which payday wrote it -- the only thing `pd doctor` in that app has
	// to go on; see [pdgen.EmitStamp].
	stamped := map[protogen.GoImportPath]bool{}
	for _, f := range p.Files {
		if !f.Generate || stamped[f.GoImportPath] {
			continue
		}
		stamped[f.GoImportPath] = true

		out := p.NewGeneratedFile(path.Join(string(f.GoImportPath), pdgen.StampName), f.GoImportPath)
		pdgen.EmitStamp(out, f.GoPackageName, o.Payday)
	}

	if len(s.Resources) > 0 {
		resources := p.NewGeneratedFile(path.Join(string(src.GoImportPath), "read_resources.g.go"), src.GoImportPath)
		resources.P("// Code generated by protoc-gen-pd. DO NOT EDIT.")
		resources.P("package ", src.GoPackageName)
		pdgen.EmitReadResourceServers(resources, s, src.GoImportPath)
	}
	if len(s.Entities) == 0 {
		return nil
	}

	// Where the messages are, which is not always where the module root is: an
	// app that puts its generated Go in `api/` still wants the ent runtime and
	// the servers beside `go.mod`, and says so with a `../` in the option. So
	// these are joined rather than concatenated -- `<pkg>` + `/../internal/ent`
	// is not a package, and is not an error either.
	root := src.GoImportPath
	paths := pdgen.Paths{
		Ent:  at(root, o.Ent),
		Bare: at(root, o.Bare),
	}

	// The file is named by its full import path: `module=` in the plugin
	// options is what strips the prefix back off, the same way the orm
	// generators are told where the module root is.
	dir := at(root, o.Out)
	out := p.NewGeneratedFile(path.Join(string(dir), o.Name), dir)
	out.P("// Code generated by protoc-gen-pd. DO NOT EDIT.")
	out.P("// payday: ", o.Payday)
	out.P("")
	out.P("// Package ", pkgName(o.Out), " is what the schema said, as code.")
	out.P("//")
	out.P("// Nothing here is a decision. Every line follows from a `(payday.entity)`")
	out.P("// option, and the reason it is generated rather than written is that the")
	out.P("// line nobody writes is the one that matters -- an entity added to the")
	out.P("// schema arrives here with its wall already on it.")
	out.P("package ", pkgName(o.Out))
	out.P("")

	pdgen.EmitPayday(out, o.Payday, dir)
	pdgen.EmitApp(out, s, root)
	pdgen.EmitMoment(out)
	pdgen.EmitDomains(out, s)
	pdgen.EmitEventKinds(out, s)
	pdgen.EmitTableRenames(out, s)
	pdgen.EmitColumnRenames(out, s)
	pdgen.EmitIndexRenames(out)
	pdgen.EmitTables(out, s)
	pdgen.EmitMinter(out, s, paths)
	pdgen.EmitWall(out, s, paths)
	pdgen.EmitGrouped(out, s, paths)
	for _, w := range pdgen.Warnings(s) {
		fmt.Fprintln(os.Stderr, "protoc-gen-pd: "+w)
	}

	pdgen.EmitSink(out, s, paths, root)
	pdgen.EmitGate(out, s, paths, root)
	pdgen.EmitClosed(out, s, root)
	pdgen.EmitAssets(out, s, paths)
	pdgen.EmitAudit(out, s, paths, root)
	pdgen.EmitSecret(out, s, paths, root)
	pdgen.EmitIntercept(out, s, paths, root, p.Files)
	pdgen.EmitWatchRecorder(out, s, paths, root)
	pdgen.EmitOutbox(out, s, paths)
	pdgen.EmitTrail(out, s, paths, root)
	pdgen.EmitPast(out, s, paths, root)
	pdgen.EmitNotify(out, s, paths, root)
	pdgen.EmitMeters(out, s, paths)
	pdgen.EmitEntitlements(out, s, paths, root)
	pdgen.EmitAccounts(out, s, paths, root)
	pdgen.EmitAccess(out, s, paths, root)
	pdgen.EmitCost(out, s, root)
	pdgen.EmitResources(out, s, paths, root)
	pdgen.EmitAdmission(out, s, paths, root)
	pdgen.EmitRelationNames(out, s, paths)
	pdgen.EmitNewRelations(out, s)
	pdgen.EmitSearch(out, s, paths, root)
	pdgen.EmitSearchQueue(out, s, paths, root)

	return nil
}

// sourceOf answers with a file that holds an entity, which is what the module
// path is read from.
func sourceOf(p *protogen.Plugin, s *pdgen.Schema) *protogen.File {
	want := map[string]bool{}
	for _, v := range s.Entities {
		want[string(v.FullName())] = true
	}
	for _, resource := range s.Resources {
		want[string(resource.Message.Desc.FullName())] = true
	}

	for _, f := range p.Files {
		if !f.Generate {
			continue
		}
		for _, m := range f.Messages {
			if want[string(m.Desc.FullName())] {
				return f
			}
		}
	}

	return nil
}

// writeProto is the first pass: the List of each entity that declared one, as
// an overlay onto the contract.
//
// One file out per file in, and beside it: that is what the merge step pairs
// them by, and it is also what keeps an entity's List where a reader of that
// entity would look for it.
func writeProto(p *protogen.Plugin, s *pdgen.Schema, _ *protogen.File, o opts) error {
	at := map[protoreflect.FullName]*pdgen.Entity{}
	for _, v := range s.Entities {
		at[v.FullName()] = v
	}

	for _, f := range p.Files {
		if !f.Generate {
			continue
		}

		vs := []*pdgen.Entity{}
		resources := []*pdgen.ReadResource{}
		for _, m := range f.Messages {
			if v, ok := at[m.Desc.FullName()]; ok {
				vs = append(vs, v)
			}
		}
		for _, resource := range s.Resources {
			if resource.Message.Desc.ParentFile().Path() == f.Desc.Path() {
				resources = append(resources, resource)
			}
		}
		if body := pdgen.ReadResourceProto(resources, f, p.Files); body != "" {
			out := p.NewGeneratedFile(pdgen.ResourceContractFilename(f), "")
			out.P(body)
		}

		body := pdgen.Proto(vs, string(f.Desc.Package()))
		if body == "" {
			continue
		}

		name := strings.TrimSuffix(path.Base(f.Desc.Path()), ".proto")
		out := p.NewGeneratedFile(path.Join(path.Dir(f.Desc.Path()), name+"_svc.pd.proto"), "")
		out.P(body)
	}

	return nil
}

// at is the import path `rel` names, read from `base`.
func at(base protogen.GoImportPath, rel string) protogen.GoImportPath {
	return protogen.GoImportPath(path.Join(string(base), rel))
}

func pkgName(dir string) string {
	vs := strings.Split(strings.Trim(dir, "/"), "/")
	return vs[len(vs)-1]
}
