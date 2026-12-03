package pdgen

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/protobuf-orm/protobuf-orm/graph"
	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// contractDecl is a name a contract declares at its top: a message, an enum or
// a service, which is what two declarations of one name in a package meet as.
var contractDecl = regexp.MustCompile(`(?m)^(?:message|enum|service) (\w+)`)

// formMarker is the name of the probe [contractForms] writes a contract for,
// which no form is made of but the entity's name.
const formMarker = "PdFormProbe"

// probeEntity is an entity of the schema under the probe's name, so that what
// is written for it is written as for any entity.
type probeEntity struct {
	graph.Entity
	name protoreflect.FullName
}

func (p probeEntity) FullName() protoreflect.FullName { return p.name }

// contractForms are the names payday's half of a contract ([Proto]) declares
// for an entity, as forms of its name -- `%sFilter`, `%sListRequest`, ... --
// sorted.
//
// Derived, not listed: [Proto] is written for a probe with every part it
// writes turned on -- a list, a named order and a watch -- and the names it
// declares that are made of the probe's are the forms. A part added to [Proto]
// is a form here without anybody remembering to list it. Every part, whether
// or not the entity has it, so that turning a list or a watch on is never the
// day another entity has to be renamed.
//
// `like` is any entity of the schema; only its name is replaced.
func contractForms(like graph.Entity) []string {
	v := &Entity{
		Entity: probeEntity{like, protoreflect.FullName("probe." + formMarker)},
		List:   &List{Orders: []NamedOrder{{Name: "probe"}}},
		Watch:  true,
	}

	forms := []string{}
	for _, m := range contractDecl.FindAllStringSubmatch(Proto([]*Entity{v}, "probe"), -1) {
		if rest, ok := strings.CutPrefix(m[1], formMarker); ok {
			forms = append(forms, "%s"+rest)
		}
	}
	slices.Sort(forms)

	return slices.Compact(forms)
}

// checkContractNames refuses an entity named as a message, an enum or a
// service payday's half of a contract declares for another entity, or for a
// read resource, all of them at once.
//
// The two are declared in one package, and buf said so in its words after
// every plugin had run, of the files it had just written --
// "`UserFilter` declared multiple times" -- or, of an entity with no list,
// nothing, until a list was given it. The names of an entity's are
// [contractForms]; a read resource's are what [ReadResourceProto] writes of
// it, with its watch on.
func checkContractNames(g *graph.Graph, files []*protogen.File, resources []*ReadResource) error {
	entities := map[protoreflect.FullName]bool{}
	var like graph.Entity
	for _, f := range files {
		if !f.Generate {
			continue
		}
		for _, m := range f.Messages {
			if e, ok := g.Entities[m.Desc.FullName()]; ok {
				entities[m.Desc.FullName()] = true
				if like == nil {
					like = e
				}
			}
		}
	}
	if like == nil {
		return nil
	}

	// What payday writes, by the full name it is declared under, and whose.
	written := map[protoreflect.FullName]protoreflect.FullName{}
	forms := contractForms(like)
	for name := range entities {
		for _, form := range forms {
			written[name.Parent().Append(protoreflect.Name(fmt.Sprintf(form, name.Name())))] = name
		}
	}
	for _, r := range resources {
		file := r.Message.Desc.ParentFile().Path()
		at := slices.IndexFunc(files, func(f *protogen.File) bool { return f.Desc.Path() == file })
		if at < 0 {
			continue
		}
		watched := *r
		watched.Options = proto.CloneOf(r.Options)
		watched.Options.SetWatch(true)
		for _, m := range contractDecl.FindAllStringSubmatch(ReadResourceProto([]*ReadResource{&watched}, files[at], files), -1) {
			written[r.Message.Desc.ParentFile().Package().Append(protoreflect.Name(m[1]))] = r.Message.Desc.FullName()
		}
	}

	var met []protoreflect.FullName
	for name := range entities {
		if of, ok := written[name]; ok && of != name {
			met = append(met, name)
		}
	}
	slices.Sort(met)

	errs := make([]error, len(met))
	for i, name := range met {
		errs[i] = fmt.Errorf("%s: payday writes %s for %s already; name the entity otherwise", name, name.Name(), written[name])
	}

	return errors.Join(errs...)
}
