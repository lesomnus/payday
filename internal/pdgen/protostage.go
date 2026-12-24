package pdgen

import (
	"fmt"
	"path"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"github.com/protobuf-orm/protobuf-orm/ormpb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Proto writes the overlay that adds a `List` to the service contract, or the
// empty string for a schema that declared none.
//
// It has to be a proto and it has to be written before anything else runs: a
// `List` is an RPC, and an RPC has to exist in the contract before the messages,
// the stubs and the servers are generated from it. So this is a second pass of
// the same plugin, run beside `protoc-gen-orm-service`, and what it writes is
// merged the same way an app's own hand-written overlay is.
//
// What it does *not* do is invent a filter. Only what the schema declared can
// be filtered by, because the alternative -- a filter per field, generated --
// is a query surface nobody chose: every column becomes something a caller can
// make the database sort and scan by, and which of those are indexed is not
// something the declaration said.
// orderField is the request's `order`, for a list that declares orders a
// request may name; nothing for one that declares none.
func orderField(v *Entity) string {
	if len(v.List.Orders) == 0 {
		return ""
	}

	return fmt.Sprintf(`
  // Which of the orders the schema declares to read in. Unspecified is the one
  // it reads in otherwise.
  %sListOrder order = 5 [features.field_presence = IMPLICIT];
`, v.GoName())
}

// orderEnum is what the request's `order` is of.
//
// Its first value is the order a request gets by naming none, which is
// `list.order`, and the rest are the declared ones, each numbered by its name
// ([NamedOrder.Number]), so a value keeps its number for as long as its order
// keeps its name, whatever is declared, taken out or moved around it.
func orderEnum(v *Entity) string {
	if len(v.List.Orders) == 0 {
		return ""
	}

	e := v.GoName()
	prefix := orderPrefix(v)

	var b strings.Builder
	b.WriteString(fmt.Sprintf(`
// %sListOrder names an order a list of %ss may be read in.
enum %sListOrder {
  // The list's own order, which a request that names none gets.
  %sUNSPECIFIED = 0;

  // The others, each numbered by its name: a number is one order's for good.
`, e, e, e, prefix))
	for _, o := range v.List.Orders {
		b.WriteString(fmt.Sprintf("  %s%s = %d;\n", prefix, strings.ToUpper(o.Name), o.Number()))
	}
	b.WriteString("}\n")

	return b.String()
}

// orderPrefix is what every value of a list's order enum begins with, since an
// enum's values are names in the package and not in the enum.
func orderPrefix(v *Entity) string { return screaming(v.GoName()) + "_LIST_ORDER_" }

// screaming is `StockMovement` as `STOCK_MOVEMENT`.
func screaming(v string) string {
	var b strings.Builder
	rs := []rune(v)
	for i, r := range rs {
		up := r >= 'A' && r <= 'Z'
		if up && i > 0 {
			prevLow := rs[i-1] >= 'a' && rs[i-1] <= 'z' || rs[i-1] >= '0' && rs[i-1] <= '9'
			nextLow := i+1 < len(rs) && rs[i+1] >= 'a' && rs[i+1] <= 'z'
			if prevLow || (nextLow && rs[i-1] >= 'A' && rs[i-1] <= 'Z') {
				b.WriteByte('_')
			}
		}
		b.WriteString(strings.ToUpper(string(r)))
	}

	return b.String()
}

func Proto(vs []*Entity, pkg string) string {
	var b strings.Builder
	needsORM := false
	needsTime := false
	n := 0

	for _, v := range vs {
		if v.List == nil {
			continue
		}

		n++
		e := v.GoName()

		b.WriteString(fmt.Sprintf("\nservice %sService {\n", e))
		b.WriteString(fmt.Sprintf("  // List reads %ss a page at a time.\n", e))
		b.WriteString(fmt.Sprintf("  rpc List(%sListRequest) returns (%sListResponse);\n", e, e))
		if v.Watch {
			b.WriteString(fmt.Sprintf(`
  // Watch the %ss this caller may see, as they are now and as they change.
  //
  // What arrives is **state and never a delta**: an item is the whole of a row
  // as this caller's Get reads it when the item is sent, and a client replaces
  // what it held of that row. An item is sent when a write touches a row the
  // stream is about, so a row erased, or taken out of this caller's sight by a
  // write, arrives with no value. A row that leaves this caller's sight with no
  // write to it -- what they may see changed, not the row -- is not said, and a
  // client goes on holding it for as long as the stream is open.
  //
  // A stream that cannot keep up is ended, and is not let skip. One that ended
  // has missed changes, and asking again is how it is put right, since the new
  // one begins with everything that matches then; a row that stopped matching in
  // between is in no message of either.
  //
  // An open stream can miss one too: a change that was never announced, as when
  // the server that wrote it stopped first. Whether that can happen is the
  // deployment's to say (payday's docs/watch-routing.md, "What an open stream is
  // promised").
  //
  // It begins with everything that matches right now, so a client does not have
  // to List first and race the subscription: a message for each page of the List,
  // and none where nothing matches. A row may arrive twice -- once there and once
  // as a change that happened while it was being read -- and that is harmless,
  // since each is the whole row.
  rpc Watch(%sWatchRequest) returns (stream %sWatchResponse);
`, e, e, e))
		}
		b.WriteString("}\n")

		b.WriteString(fmt.Sprintf(`
message %sListRequest {
  // Bounded because the work is: each filter is a predicate in the same query,
  // so this is what says how much of the database one request may read.
  repeated %sFilter filters = 1;

  // How many to answer with. Nothing said is what the schema declared, and more
  // than the cap is the cap -- a caller asking for more than there is meant no
  // harm, so it is not an error and it is not the whole table either.
  int32 size = 2 [features.field_presence = IMPLICIT];

  // Where to carry on from: the "next" of the answer before. It names the last
  // row of that page rather than counting rows from the start, so a row added
  // ahead of the page does not shift it and a caller reading through never sees
  // one twice or misses one.
  string after = 3 [features.field_presence = IMPLICIT];

  // Read the order the other way round, every column of it at once -- newest
  // first where it is oldest first -- which the index the order walks walks
  // from the other end. A cursor is of the way it was read, so the next page
  // carries on that way, and one of the other way is refused.
  bool reverse = 4 [features.field_presence = IMPLICIT];
%s
  // Which fields of each row to answer with, and which edges filled and how
  // deep, as a Get's select says it. Unset is what a list answers without
  // one. Each row is read as a Get of it with this select would read it, each
  // edge through what the caller may see of its entity; a list costs one
  // read for the rows and one for each edge selected, at any depth, however
  // many rows the page holds.
  //
  // Field 6 in every entity: 5 is the order's, declared or not.
  %sSelect select = 6;
}
%s
message %sListResponse {
  repeated %s items = 1;

  // What to ask for next, and empty when this was the last of them.
  //
  // Empty means there is no more *for now*: a list is read as it is, and one
  // that has grown since answers a fresh call. It is not empty merely because
  // the page came back short -- a page is short when the last row of it was the
  // last row there was, which is a thing the server can only know by having
  // looked.
  string next = 2 [features.field_presence = IMPLICIT];
}
`, e, e, orderField(v), e, orderEnum(v), e, e))

		if v.Watch {
			b.WriteString(fmt.Sprintf(`
message %sWatchRequest {
  // Which rows to watch, each named by its filter's ref. A filter that names
  // no row is refused, though List takes it: what a stream is about is the
  // rows its filters name, resolved once when it opens, and not what a List
  // of the same filters would answer later. It begins with that List's answer
  // now.
  //
  // Required, and bounded as a List's filters are. A watch with no filters
  // would be the whole table, forever, which is the one shape that has no cap
  // at all.
  repeated %sFilter filters = 1;

  // Skip what is there now and send only what changes from here. A row erased
  // before this stream sent it is then not said.
  //
  // Off by default, and the default is the safe one: a client that does not
  // know the current state and did not ask for it holds something wrong until
  // the next write happens to correct it.
  bool skip_snapshot = 2 [features.field_presence = IMPLICIT];
}

message %sWatchResponse {
  // What changed, or -- as the stream begins -- a page of what matches.
  repeated %sWatchItem items = 1;
}

message %sWatchItem {
  // Which row. Always said, since one that is gone still has to be named.
  bytes id = 1;

  // The row as it is now, and **absent when it is no longer one this caller may
  // see** as a write to it left it: erased, or out of this caller's sight.
  //
  // Absence is the whole of how a removal is said. There is no flag for it, and
  // there is deliberately no way to tell those two apart -- a stream that
  // distinguished "erased" from "no longer yours" would be telling a caller
  // about rows that stopped being theirs, which is the thing the wall is for.
  //
  // It is only ever said about a row this stream has already carried. One that
  // never matched is not news. And only of a row a write touched: a row that
  // left this caller's sight because what they may see changed is not said.
  %s value = 2;

  // The RPC that changed it, by the name gRPC knows it by. It is what the
  // caller of *that* RPC asked for and not the write it became, so an RPC
  // written by hand is here under its own name.
  //
  // Empty for what a stream begins with, which is not something anybody asked
  // for -- it is what is already there.
  string action = 3 [features.field_presence = IMPLICIT];
}
`, e, e, e, e, e, e))
		}

		b.WriteString(fmt.Sprintf("\n// %sFilter is one thing a list of %ss is asked for: the rows\n", e, e))
		b.WriteString("// that all it says is true of. A field compared for equality has the number\n")
		b.WriteString("// of the entity's own field, `ref` that of the key, and the two that bound a\n")
		b.WriteString("// field numbered n are 1000 + 2n and 1001 + 2n.\n")
		b.WriteString(fmt.Sprintf("message %sFilter {\n", e))
		for _, by := range v.List.By {
			if by.Ref {
				b.WriteString(fmt.Sprintf("  %sRef ref = %d;\n", e, by.Number))
				continue
			}
			if by.Edge != "" {
				// The target's ref rather than its identifier, so that a caller
				// names it the way they name it everywhere else.
				b.WriteString(fmt.Sprintf("  %sRef %s = %d;\n", inPkg(by.Target, pkg), by.Edge, by.Number))
				continue
			}
			if by.Map {
				// Every pair has to be present and equal, which is what a
				// caller wants nine times in ten. A selector grammar --
				// `k in (...)`, `!k` -- is a language, and a language in a
				// generator is where "an Rpc somebody wrote" is the better
				// answer.
				b.WriteString(fmt.Sprintf("  map<string, string> %s = %d;\n", by.Field, by.Number))
				continue
			}

			// The filter carries the same semantic value as the entity field.
			// Copy only a declared type: storage policy belongs to the row, and
			// losing TYPE_UUID makes a field such as object look like plain bytes.
			option := ""
			if f, ok := field(v.Entity, by.Field); ok {
				opts, _ := proto.GetExtension(f.Descriptor().Options(), ormpb.E_Field).(*ormpb.FieldOptions)
				if opts.GetType() != ormpb.Type_TYPE_UNSPECIFIED {
					option = fmt.Sprintf(" [(orm.field) = {type: %s}]", opts.GetType())
					needsORM = true
				}
			}
			b.WriteString(fmt.Sprintf("  %s %s = %d%s;\n", protoTypeOf(by.Type), by.Field, by.Number, option))
		}
		for _, r := range v.List.Range {
			// Numbered from the entity field's number, in a block `by` does
			// not reach; see [Range].
			t := protoTypeOf(r.Type)
			if r.Type == ormpb.Type_TYPE_TIME {
				t = "google.protobuf.Timestamp"
				needsTime = true
			}
			b.WriteString(fmt.Sprintf("\n  // %s in [from, until): from is in the interval and until is not.\n", r.Field))
			b.WriteString(fmt.Sprintf("  // Either alone bounds one side; a row with no %s is in none.\n", r.Field))
			b.WriteString(fmt.Sprintf("  %s %s = %d;\n", t, r.FromName(), r.FromNumber()))
			b.WriteString(fmt.Sprintf("  %s %s = %d;\n", t, r.UntilName(), r.UntilNumber()))
		}
		b.WriteString("}\n")
	}
	if n == 0 {
		return ""
	}

	imports := ""
	if needsTime {
		imports += "\nimport \"google/protobuf/timestamp.proto\";"
	}
	if needsORM {
		imports += "\nimport \"orm.proto\";"
	}
	if imports != "" {
		imports += "\n"
	}
	return fmt.Sprintf(`// Code generated by protoc-gen-pd. DO NOT EDIT.
//
// The List of each entity that declared one. It is an overlay: it is merged
// onto the contract protoc-gen-orm-service generates, the same way an app's own
// hand-written additions are.

edition = "2023";

package %s;
%s%s`, pkg, imports, b.String())
}

// inPkg is how a target entity is named from inside `pkg`.
//
// Short when it is the same package, because that is what every generated file
// has always said and a full name would be churn in every app at once. Full
// when it is not -- an app may hold entities in more than one package, and a
// filter that names `RobotRef` while the robot is in another one is a file that
// does not compile.
//
// The comparison is on the package rather than on a prefix: `acme.fleet` is
// not a prefix of `acme.telemetry` but `acme` is a prefix of both, and a
// prefix test would shorten a name that has to stay long.
func inPkg(fullname string, pkg string) string {
	i := strings.LastIndex(fullname, ".")
	if i < 0 || fullname[:i] != pkg {
		return fullname
	}

	return fullname[i+1:]
}

// protoTypeOf is how a field is written in a filter.
//
// A filter compares for equality, or bounds an integer ([Range]; a time is a
// Timestamp, written where the range is), so what matters is only that the
// wire type matches the column. Anything the schema can declare that is not
// here is refused when the declaration is read, not here.
func protoTypeOf(t ormpb.Type) string {
	switch t {
	case ormpb.Type_TYPE_UUID, ormpb.Type_TYPE_BYTES:
		return "bytes"
	case ormpb.Type_TYPE_STRING:
		return "string"
	case ormpb.Type_TYPE_BOOL:
		return "bool"
	case ormpb.Type_TYPE_INT32:
		return "int32"
	case ormpb.Type_TYPE_INT64:
		return "int64"
	case ormpb.Type_TYPE_UINT32:
		return "uint32"
	case ormpb.Type_TYPE_UINT64:
		return "uint64"
	}

	return ""
}

// Ts is the domain table, as TypeScript.
//
// It is generated for the same reason the Go one is, and the reason is sharper
// here: a domain byte is what says an identifier names a Robot rather than a
// Tenant, and the two halves of an app that disagree about it produce an
// identifier that reads as the wrong kind of thing on one side and the right
// kind on the other -- with nothing failing. Writing the table twice is exactly
// the drift `pdid` was made to prevent, so it is written once and emitted
// twice.
//
// Nothing else about an entity comes across. The messages are protobuf-es's and
// the client is a runtime function of a descriptor; what payday adds here is
// the one fact protobuf does not carry.
func Ts(s *Schema) string {
	b := &strings.Builder{}

	b.WriteString(`// Code generated by protoc-gen-pd. DO NOT EDIT.

/**
 * The domains this app's identifiers carry, and their names.
 *
 * It is the same table the Go half has, from the same declaration. Importing
 * this registers them, which is what makes ` + "`pdid.domainName`" + ` and a slug's
 * ` + "`#word`" + ` mean anything on this side.
 *
 * @module
 */

import { pdid } from '@lesomnus/payday'

`)

	for _, v := range s.Sorted() {
		fmt.Fprintf(b, "/** The domain identifiers of %s carry. */\n", v.FullName())
		fmt.Fprintf(b, "export const %sDomain = %d\n\n", v.GoName(), v.Domain)
	}

	b.WriteString("// Registered as this module is loaded, which is why importing it is the\n")
	b.WriteString("// whole of what an app does with it.\n")
	for _, v := range s.Sorted() {
		fmt.Fprintf(b, "pdid.register(%q, %sDomain, %q)\n", v.FullName(), v.GoName(), v.Name)
	}
	// What an earlier build called them, as [EmitDomains] registers them: a slug
	// written then is read by the server, so it is read here.
	for _, v := range s.Sorted() {
		for _, f := range v.Formerly {
			fmt.Fprintf(b, "pdid.formerly(%q, %sDomain, %q)\n", f.FullName, v.GoName(), f.Name)
		}
	}

	return b.String()
}

// TsEntities is the declaration the local store is implemented against: one
// object per entity, and no behaviour at all.
//
// This is §10.5's whole prescription in one function. The generator this
// replaces emitted the **bodies** of `get`, `_hydrate`, `_dehydrate` and
// `_compare` per entity, which is why it was 350 lines of string-building for
// an app with four tables -- and why what came out was unreadable. Everything
// those bodies did can be done once, at run time, by reading the protobuf-es
// descriptor and the object below.
//
// So the rule is the same one the Go layers are held to: **generate the
// declaration, implement the behaviour once, in a source somebody can read.**
// What is here is only what protobuf does not already carry.
// TsSource is where an entity's generated TypeScript landed.
type TsSource struct {
	// Msg is the module holding the message schema.
	Msg string

	// Svc is the module holding the service, and empty for an entity that is
	// stored and not served.
	Svc string
}

func TsEntities(s *Schema, at func(*Entity) TsSource) string {
	b := &strings.Builder{}

	b.WriteString(`// Code generated by protoc-gen-pd. DO NOT EDIT.

/**
 * What the local store is built from: one declaration per entity.
 *
 * Nothing here is behaviour. The store reads these together with the
 * protobuf-es descriptors -- which carry every field's name, number and type at
 * run time -- and implements reading, writing, normalizing and reconciling
 * once, for every entity there is.
 *
 * @module
 */

import type { EntityDesc } from '@lesomnus/payday/store'

`)

	// The imports, one per file that holds an entity, and deduplicated: several
	// entities share a file often enough for it to be the normal case. The
	// services are the same again and are a second group: they are in other
	// files, which is the whole reason the declaration has to carry them.
	src := map[*Entity]TsSource{}
	for _, v := range s.Sorted() {
		src[v] = at(v)
	}

	group := func(pick func(TsSource) string, suffix string) {
		seen := map[string][]string{}
		order := []string{}
		for _, v := range s.Sorted() {
			p := pick(src[v])
			if p == "" {
				continue
			}
			if _, ok := seen[p]; !ok {
				order = append(order, p)
			}

			seen[p] = append(seen[p], v.GoName())
		}
		for _, p := range order {
			fmt.Fprintf(b, "import { %s%s } from '%s'\n",
				strings.Join(seen[p], suffix+", "), suffix, p)
		}
	}

	group(func(v TsSource) string { return v.Msg }, "Schema")
	group(func(v TsSource) string { return v.Svc }, "Service")

	b.WriteString("\n")
	for _, v := range s.Sorted() {
		fmt.Fprintf(b, "/** %s, as the store holds it. */\n", v.FullName())
		fmt.Fprintf(b, "export const %s = {\n", v.GoName())
		fmt.Fprintf(b, "\ttypeName: %q,\n", v.FullName())
		fmt.Fprintf(b, "\tschema: %sSchema,\n", v.GoName())
		fmt.Fprintf(b, "\tdomain: %d,\n", v.Domain)

		// The version field, by the name protobuf-es gives it. It is what makes
		// a stale answer lose to a fresh one, and generation refuses a `watch:`
		// without one -- so this is empty only for an entity nothing watches.
		if v.HasVersionField() {
			fmt.Fprintf(b, "\tversion: %q,\n", tsProperty(v, string(v.GetVersionField().Name())))
		}

		// The edges, which are what makes this a normalized store rather than a
		// pile of documents: a row arrives with its neighbours nested, and the
		// store takes them apart and keeps one copy of each.
		refs := []string{}
		for e := range v.Edges() {
			if e.IsList() {
				continue
			}

			refs = append(refs, fmt.Sprintf("{ field: %q, to: %q }",
				tsProperty(v, string(e.Name())), e.Target().FullName()))
		}
		if len(refs) > 0 {
			fmt.Fprintf(b, "\trefs: [%s],\n", strings.Join(refs, ", "))
		}

		// Which fields hold an identifier, which is the one thing about a
		// `bytes` column that the other side cannot work out. A descriptor
		// says `bytes`; the schema says `uuid`; and every sixteen bytes can
		// be read as a uuid -- so a panel guessing from the value prints an
		// OpenTelemetry trace as somebody's row about one time in sixty-four.
		// The field a **person** names this row by, for anything that has a
		// reference and wants to show something other than sixteen bytes. It
		// is the same `alias` the wall's slugs are made of; see `Entity.Alias`
		// for why it is found rather than declared.
		if v.Alias {
			fmt.Fprintf(b, "\talias: %q,\n", "alias")
		}

		// The field the row is named by, which nothing on the other side can
		// work out either: a field called `id` is a convention, and reading a
		// name is how a panel starts being wrong quietly.
		if k := v.Key(); k != nil {
			fmt.Fprintf(b, "\tkey: %q,\n", tsProperty(v, string(k.Name())))
		}

		ids := []string{}
		for p := range v.Props() {
			f, ok := p.(graph.Field)
			if !ok {
				continue
			}

			if f.Type() != ormpb.Type_TYPE_UUID {
				continue
			}

			ids = append(ids, fmt.Sprintf("%q", tsProperty(v, string(f.Name()))))
		}
		if len(ids) > 0 {
			fmt.Fprintf(b, "\tids: [%s],\n", strings.Join(ids, ", "))
		}

		// The fields written and never answered with. Nothing this side reads
		// ever holds one, since the server never sends it; what can is a
		// request, and a write waiting for a connection is a request kept on
		// disk -- so this is what keeps a secret from waiting there in the
		// clear. See `Queries.send`.
		if len(v.Secrets) > 0 {
			ss := make([]string, len(v.Secrets))
			for i, n := range v.Secrets {
				ss[i] = fmt.Sprintf("%q", tsProperty(v, n))
			}
			fmt.Fprintf(b, "\tsecrets: [%s],\n", strings.Join(ss, ", "))
		}

		// The service, which is what turns this declaration into a call. Which
		// RPCs it has is not written out: the service says that by having them.
		if p := src[v].Svc; p != "" {
			fmt.Fprintf(b, "\tservice: %sService,\n", v.GoName())
		}

		b.WriteString("} as const satisfies EntityDesc\n\n")
	}

	b.WriteString("/** Every entity of this app, which is what a store is opened over. */\n")
	b.WriteString("export const entities = [")
	for i, v := range s.Sorted() {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(v.GoName())
	}
	b.WriteString("] as const\n")

	return b.String()
}

// tsProperty is the property protobuf-es names the field `name` of `v`'s
// message by: [lowerCamel], and `$` after the four names a JavaScript object
// has of its own -- `constructor`, `toString`, `toJSON`, `valueOf` -- as
// protobuf-es's `safeObjectProperty` writes them. A member of a oneof is not
// a property of the message but of the oneof's value, and keeps its name.
//
// Without the `$`, a field named `constructor` was declared here by a name
// the message does not have: a string, so nothing failed to build, and the
// store took no edge so named apart from its row and `Queries.send` found no
// secret so named in a request it kept on disk.
func tsProperty(v *Entity, name string) string {
	out := lowerCamel(name)
	if fd := v.Descriptor().Fields().ByName(protoreflect.Name(name)); fd != nil {
		if o := fd.ContainingOneof(); o != nil && !o.IsSynthetic() {
			return out
		}
	}
	switch out {
	case "constructor", "toString", "toJSON", "valueOf":
		return out + "$"
	}

	return out
}

// goNameOf is the Go half of a message's full name.
//
// Two entities of one app with the same message name in different packages
// would collide here, and nothing stops that yet -- it is the same collision an
// app would get from naming two Go types alike, arriving from a place that
// looks like it should have prevented it.
func goNameOf(fullname string) string {
	i := strings.LastIndex(fullname, ".")
	if i < 0 {
		return fullname
	}

	return fullname[i+1:]
}

// lowerCamel is a proto field name as protobuf-es writes it in TypeScript,
// before the escape [tsProperty] adds.
func lowerCamel(v string) string {
	out := &strings.Builder{}
	up := false
	for i, c := range v {
		switch {
		case c == '_':
			up = true
		case up:
			out.WriteRune(upper(c))
			up = false
		default:
			_ = i
			out.WriteRune(c)
		}
	}

	return out.String()
}

func upper(c rune) rune {
	if c >= 'a' && c <= 'z' {
		return c - 'a' + 'A'
	}

	return c
}

// TsImport is the module a `.proto` was generated into, relative to the root of
// the generated tree -- protoc-gen-es keeps the directory and renames the file.
//
// The name is cut at the **first** dot rather than at the `.proto` suffix,
// because that is what protoc-gen-es does: `robot_svc.g.proto` is
// `robot_svc_pb.ts`, and the `.g` survives only in the symbol it exports
// (`file_app_robot_svc_g`). Trimming the suffix instead agrees with it on every
// name that has one dot, which is every file this was used for until the
// service contracts -- which are `.g.proto`, always.
//
// It is a rule mirrored rather than chosen, so it is written here once and the
// test beside it is what says the two still agree.
func TsImport(p string) string {
	base := path.Base(p)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}

	return "./" + path.Join(path.Dir(p), base+"_pb.js")
}
