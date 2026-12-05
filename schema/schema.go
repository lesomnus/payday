// Package schema holds payday's own entities and what they are allowed to
// become in an app.
//
// The `.proto` files beside this are sources an app generates from rather than
// a module it imports; see README.md. What this package adds is the ability to
// check what an app did to them, which needs the originals to compare against
// -- so they are embedded here, and the check reads the same bytes that were
// copied.
package schema

import (
	"context"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/bufbuild/protocompile"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/protobuf-orm/protobuf-orm/ormpb"

	"github.com/lesomnus/payday/pdpb"
)

//go:embed payday/*.proto past/*.proto notify/*.proto entitle/*.proto search/*.proto
var files embed.FS

// FS is payday's entities as they ship, for whatever copies them: those every
// app has in `payday/`, and those an app has only when it declares them in
// `past/`, `notify/`, `entitle/` and `search/`.
func FS() fs.FS { return files }

// The directories of [FS], by what is in them.
const (
	// DirOwn is the entities every app has, which `pd gen` copies in whole on
	// every run.
	DirOwn = "payday"

	// DirPast is the two an app has only when it declares a past -- `option
	// (payday.app) = {past: {event: 17, fact: 16}}` -- at the domains it chose
	// (payday#151). Their own `domain:` is zero, which is no domain at all, and
	// `pd gen` writes the app's number in its place.
	DirPast = "past"

	// DirNotify holds the records and app-local notification contract copied
	// only into an app that enables App.notify.
	DirNotify = "notify"

	// DirEntitle is the one table an app has only when it declares
	// entitlements -- `option (payday.app) = {entitlements: {domain: 43}}` --
	// at the domain it chose (payday#185): a tenant's copy of what it is
	// entitled to. Its `domain:` is zero until `pd gen` writes the app's.
	DirEntitle = "entitle"

	// DirSearch is the one table an app has only when it declares a search
	// queue -- `option (payday.app) = {search: {queue: 44}}` -- at the domain
	// it chose (payday#379): a row for each write whose search document is
	// stale. Its `domain:` is zero until `pd gen` writes the app's.
	DirSearch = "search"
)

// Field is what payday declared at one number.
type Field struct {
	Name string
	Kind protoreflect.Kind

	// Message is the full name of the message this field holds, empty for a
	// scalar. It is compared as well because a number can keep its name and
	// change what it points at.
	Message string

	// Cardinality is whether it is a list: `repeated string alias = 4` is the
	// name and the kind of `string alias = 4`, and no longer one value.
	Cardinality protoreflect.Cardinality

	// JSONName is what the field is called on the wire as JSON, which a
	// `[json_name = ...]` beside a redeclaration changes for every reader of
	// it.
	JSONName string

	// Options is everything else said beside the field -- `(orm.field)`,
	// `(orm.edge)`, `(payday.field)`, `features.` -- as [OptionsOf] writes it,
	// which two fields that say the same thing write alike.
	//
	// It is compared as well because the merge takes an overlay's field whole,
	// options and all, and says nothing: a number that keeps its name and its
	// type and says other things beside them is another field. Without
	// `(orm.field) = {disabled: true}` it is a column payday left out, and
	// with it a column payday reads is gone; without `(payday.field) =
	// {personal: true}` what a holder is called goes onto the trail as a value.
	Options string
}

// Options is what payday declared about one of its entities besides its
// fields: the two options on the message, as they ship.
type Options struct {
	Entity  *pdpb.Entity
	Message *ormpb.MessageOptions
}

var (
	once     sync.Once
	owned    map[pdpb.Own]map[int32]Field
	options  map[pdpb.Own]Options
	opted    map[pdpb.Own]bool
	features map[pdpb.Own]string
	fail     error
)

// Owned answers with the fields payday declared, by the marker each entity
// carries and then by number.
//
// The numbers are the whole of payday's half of the contract. An app adds its
// own outside them; what it must not do is redeclare one of these, and
// [CheckOverlay] is what makes that something other than a promise.
// Keyed on [pdpb.Own] and not on the full name, so that an app may put these
// entities in its own proto package. The name was the thing that made the
// package payday's rather than the app's; the marker travels with the message.
func Owned() (map[pdpb.Own]map[int32]Field, error) {
	once.Do(load)
	return owned, fail
}

// OwnedOptions answers with the options payday declared on its entities, by
// the marker each carries.
//
// They are payday's half of the contract as much as the numbers are: whether
// rows are behind the wall is `(payday.entity)`, and so is how they are erased.
// The merge keeps payday's value for anything both sides set, so what an
// overlay can still do is set what payday left unset -- and [CheckOverlay]
// holds that against these.
func OwnedOptions() (map[pdpb.Own]Options, error) {
	once.Do(load)
	return options, fail
}

// Opted answers with the markers of payday's entities that an app has only
// when it declares their feature -- its past, notifications, entitlements or
// search queue -- and [Owned] answers about these as it does about every other.
//
// Read off the directory they ship in rather than written out, the way
// [Owned] is read off what ships: an entity is optional because it is in
// [DirPast], [DirNotify], [DirEntitle] or [DirSearch], so one added there is
// optional by having been added.
func Opted() (map[pdpb.Own]bool, error) {
	once.Do(load)
	return opted, fail
}

// Features identifies the optional feature each marker belongs to, by the
// directory that supplies it. Required entities do not appear in this map.
func Features() (map[pdpb.Own]string, error) {
	once.Do(load)
	return features, fail
}

func load() {
	owned, options, features, fail = read()
	opted = make(map[pdpb.Own]bool, len(features))
	for own := range features {
		opted[own] = true
	}
}

func read() (map[pdpb.Own]map[int32]Field, map[pdpb.Own]Options, map[pdpb.Own]string, error) {
	// Compiled as one, since the past imports the tenant -- `payday/tenant.proto`,
	// which resolves out of the same files.
	names := []string{}
	for _, d := range []string{DirOwn, DirPast, DirNotify, DirEntitle, DirSearch} {
		es, err := files.ReadDir(d)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, e := range es {
			names = append(names, path.Join(d, e.Name()))
		}
	}

	c := protocompile.Compiler{
		Resolver: protocompile.CompositeResolver{
			&protocompile.SourceResolver{
				Accessor: func(p string) (io.ReadCloser, error) { return files.Open(p) },
			},
			protocompile.ResolverFunc(func(p string) (protocompile.SearchResult, error) {
				fd, err := protoregistry.GlobalFiles.FindFileByPath(p)
				if err != nil {
					return protocompile.SearchResult{}, err
				}
				return protocompile.SearchResult{Desc: fd}, nil
			}),
		},
	}

	fds, err := c.Compile(context.Background(), names...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read payday's own entities: %w", err)
	}

	vs := map[pdpb.Own]map[int32]Field{}
	declared := map[pdpb.Own]Options{}
	optional := map[pdpb.Own]string{}
	for _, fd := range fds {
		// The compiler resolves `payday.proto` out of the global registry and
		// makes a *dynamicpb.Message of an option written against it, which
		// `proto.GetExtension` panics on when handed the concrete type. A
		// round-trip through the wire form brings it back as the linked one.
		own, err := ownOf(fd)
		if err != nil {
			return nil, nil, nil, err
		}

		ms := fd.Messages()
		for i := range ms.Len() {
			m := ms.Get(i)
			fs := map[int32]Field{}
			for j := range m.Fields().Len() {
				f := m.Fields().Get(j)
				v := Field{Name: string(f.Name()), Kind: f.Kind()}
				if f.Kind() == protoreflect.MessageKind || f.Kind() == protoreflect.GroupKind {
					v.Message = Relative(string(f.Message().FullName()), string(fd.Package()))
				}
				v.Cardinality, v.JSONName = f.Cardinality(), f.JSONName()
				if v.Options, err = OptionsOf(f); err != nil {
					return nil, nil, nil, fmt.Errorf("read %s: %w", f.FullName(), err)
				}
				fs[int32(f.Number())] = v
			}

			d, ok := own[string(m.Name())]
			if !ok {
				// A message payday ships that is not one of its entities.
				continue
			}

			vs[d.own] = fs
			declared[d.own] = d.opts
			if feature := path.Dir(fd.Path()); feature != DirOwn {
				optional[d.own] = feature
			}
		}
	}

	return vs, declared, optional, nil
}

// decl is one entity's marker and its options, read off the wire form.
type decl struct {
	own  pdpb.Own
	opts Options
}

// ownOf is the marker each top-level message of a file declares, with the
// options beside it, by message name, leaving out the ones that declare none.
//
// It reads the descriptor back through its wire form because the options on the
// compiled one are dynamic; see the note at the call site.
func ownOf(fd protoreflect.FileDescriptor) (map[string]decl, error) {
	b, err := proto.Marshal(protodesc.ToFileDescriptorProto(fd))
	if err != nil {
		return nil, fmt.Errorf("hold %s: %w", fd.Path(), err)
	}

	// The default resolver is the global type registry, which is where the
	// linked extensions are.
	v := &descriptorpb.FileDescriptorProto{}
	if err := proto.Unmarshal(b, v); err != nil {
		return nil, fmt.Errorf("read %s back: %w", fd.Path(), err)
	}

	vs := map[string]decl{}
	for _, m := range v.GetMessageType() {
		e, _ := proto.GetExtension(m.GetOptions(), pdpb.E_Entity).(*pdpb.Entity)
		if k := e.GetOwn(); k != pdpb.Own_OWN_UNSPECIFIED {
			o, _ := proto.GetExtension(m.GetOptions(), ormpb.E_Message).(*ormpb.MessageOptions)
			vs[m.GetName()] = decl{own: k, opts: Options{Entity: e, Message: o}}
		}
	}

	return vs, nil
}

// OptionsOf is what `f` says beside its name and its type, in a form two fields
// that say the same thing are written alike in: its options read back through
// the wire form, for the reason [ownOf] reads a file that way, and written
// again deterministically. Empty for a field that says nothing.
//
// The same whether `f` was compiled here, with options a compiler made
// dynamic, or handed to a plugin, with the linked ones -- which is what lets
// what payday ships be compared with what an app is about to generate.
func OptionsOf(f protoreflect.FieldDescriptor) (string, error) {
	b, err := proto.Marshal(f.Options())
	if err != nil {
		return "", err
	}

	o := &descriptorpb.FieldOptions{}
	if err := proto.Unmarshal(b, o); err != nil {
		return "", err
	}

	b, err = proto.MarshalOptions{Deterministic: true}.Marshal(o)
	if err != nil {
		return "", err
	}

	return string(b), nil
}

// Relative is a message's name with `pkg` taken off the front, and the whole
// name when it is not in that package.
//
// It is what makes a field's type comparable across a rename. payday's Holder
// points at `payday.Tenant` and an app that put these entities in its own
// package points at `acme.Tenant` -- the same field, and by full name a
// redeclaration of it. A map field is the sharper case, since its entry type is
// synthesized from the message it is in: `payday.Tenant.LabelsEntry` against
// `acme.Tenant.LabelsEntry`.
//
// What is left alone is everything outside the package, `google.protobuf.Timestamp`
// most of all -- those are the same name on both sides and have to stay
// comparable as one.
func Relative(name string, pkg string) string {
	return strings.TrimPrefix(name, pkg+".")
}
