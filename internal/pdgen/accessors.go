package pdgen

import (
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Accessors is what protoc-gen-go called the accessors of every message among
// a generation's files: the entities, and the requests, filters and
// references protoc-gen-orm-service and this plugin wrote for them.
//
// # Why it is asked and not derived
//
// An accessor was written as `Get`, `Set` or `Has` and the field's name in
// CamelCase ([camel]). protoc-gen-go does not always say that: with the opaque
// API a field named `build` is `GetBuild_` and `HasBuild_`, since `Build` is
// its builder's own method, and with the hybrid API a field whose accessor
// would be another field's name has an underscore inside it. A filter on
// `build` then called `f.GetBuild()`, which does not exist, in a file the app
// cannot edit, and nothing said the name of the field was why. The ORM
// generators found the same and ask protogen now (protoc-gen-orm-ent#21,
// protoc-gen-orm-go 80c9bae); so does this.
//
// protogen answers by the API the messages are generated with, which is
// protoc-gen-go's option and not one this plugin is told of by the schema: it
// is opaque unless the plugin is given `default_api_level` or `apilevelM…`, as
// `pd gen` gives protoc-gen-go -- see `cmd/protoc-gen-pd`.
//
// # When the message is not there
//
// A message that is not among the files, or a field missing from one, is
// answered with the derived name, which is what was written before. `pd gen`
// writes every contract in a pass of its own before the one that writes Go,
// so it does not happen there; it does where a library caller or a test hands
// [Read] the schema alone. A name derived for a contract that is there is the
// bug this exists for, so it is never the answer for one.
type Accessors struct {
	ms map[protoreflect.FullName]*protogen.Message
}

// NewAccessors reads every message of `files`, nested ones included.
func NewAccessors(files []*protogen.File) *Accessors {
	a := &Accessors{ms: map[protoreflect.FullName]*protogen.Message{}}

	var walk func([]*protogen.Message)
	walk = func(ms []*protogen.Message) {
		for _, m := range ms {
			a.ms[m.Desc.FullName()] = m
			walk(m.Messages)
		}
	}
	for _, f := range files {
		walk(f.Messages)
	}

	return a
}

// Get, Has and Set are the accessors protoc-gen-go wrote for the field `name`
// of `msg`.
func (a *Accessors) Get(msg protoreflect.FullName, name string) string {
	return a.method(msg, name, "Get")
}
func (a *Accessors) Has(msg protoreflect.FullName, name string) string {
	return a.method(msg, name, "Has")
}
func (a *Accessors) Set(msg protoreflect.FullName, name string) string {
	return a.method(msg, name, "Set")
}

func (a *Accessors) method(msg protoreflect.FullName, name string, method string) string {
	if f := a.field(msg, name); f != nil {
		if v, _ := f.MethodName(method); v != "" {
			return v
		}
		// The open API writes getters and nothing else, and payday's code
		// needs all three; what is derived does not compile either, and
		// says which accessor it reached for.
	}

	return method + camel(name)
}

func (a *Accessors) field(msg protoreflect.FullName, name string) *protogen.Field {
	m, ok := a.ms[msg]
	if !ok {
		return nil
	}
	for _, f := range m.Fields {
		if string(f.Desc.Name()) == name {
			return f
		}
	}

	return nil
}

// contract is the full name of this entity's message `suffix` -- `AddRequest`,
// `Filter` -- which protoc-gen-orm-service and this plugin declare beside the
// entity, named after it; the entity's own for "".
func (v *Entity) contract(suffix string) protoreflect.FullName {
	n := v.FullName()
	if suffix == "" {
		return n
	}

	return n.Parent().Append(protoreflect.Name(string(n.Name()) + suffix))
}

// get, has and set are the accessors of the field `name` of this entity's
// message `suffix` ([Entity.contract]).
func (v *Entity) get(suffix string, name string) string { return v.method(suffix, name, "Get") }
func (v *Entity) has(suffix string, name string) string { return v.method(suffix, name, "Has") }
func (v *Entity) set(suffix string, name string) string { return v.method(suffix, name, "Set") }

func (v *Entity) method(suffix string, name string, method string) string {
	if v.accessors == nil {
		// An entity [Read] did not make, which has no files to ask.
		return method + camel(name)
	}

	return v.accessors.method(v.contract(suffix), name, method)
}
