package pdcmd

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/protobuf-orm/protobuf-orm/ormpb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lesomnus/payday/internal/pdcolumn"
	"github.com/lesomnus/payday/pdpb"
)

// Pretty is one message, field by field, for a person.
//
// # Why it is the default rather than prototext
//
// prototext is exact and unreadable here, and the reason is payday's own
// schema. Every identifier is a `bytes` field, and prototext prints bytes as an
// escaped string:
//
//	id:  "\x01\xa0\x01\x03ͤ\x8d\xed\xbd\x02\xb4\xbc_\x1e\xa7\x9e"
//
// That is the identifier a person then has to type back, and there is no way to
// get from that line to the uuid it is. Timestamps are the other half: a
// `google.protobuf.Timestamp` prints as a `seconds`/`nanos` pair, and an unset
// one prints as `seconds: -62135596800`, which is year one.
//
// So the default format was the one a person sees most and the one they could
// use least. It is worth being blunt about why that happened: prototext is what
// a protobuf library hands you, and taking it means the format nobody chose is
// the format everybody gets. `kubectl get` has the same shape of problem and
// answered it the same way -- the human format is the one with work in it, and
// the exact serialisations are behind `-o`.
//
// `-o prototext` is still prototext, unchanged. When the question is what is
// actually on the wire, that is the answer, and this is not it.
//
// # What it knows
//
// Only what the schema already says. A `bytes` field named `id` or ending in
// `_id` is an identifier, because that is payday's field-number rule written in
// names; a `Timestamp` is a time. Nothing here is a guess about a particular
// app's entity, which is why it needs nothing declared to be useful.
var Pretty Printer = prettyPrinter(time.UTC)

func prettyPrinter(loc *time.Location) Printer {
	return PrinterFunc(func(w io.Writer, m proto.Message) error {
		rows := Rows(m)
		for i, row := range rows {
			if i > 0 {
				if _, err := fmt.Fprintln(w); err != nil {
					return err
				}
			}
			if err := pretty(w, row, "", loc); err != nil {
				return err
			}
		}

		// What a list did not say: `next` is the only field of a list response that
		// is not a row, and a person paging through needs it.
		if s := nextOf(m); s != "" {
			fmt.Fprintf(w, "\nnext: %s\n", s)
		}

		return nil
	})
}

// nextOf is where the page after a list's answer starts, and empty when there
// is none, or for an answer that is not a page.
func nextOf(m proto.Message) string {
	v := m.ProtoReflect()
	fd := v.Descriptor().Fields().ByName("next")
	if fd == nil || fd.Kind() != protoreflect.StringKind || fd.IsList() {
		return ""
	}

	return v.Get(fd).String()
}

func pretty(w io.Writer, m protoreflect.Message, indent string, loc *time.Location) error {
	if jsonMapped(m.Descriptor()) {
		b, err := humanJSON(m, indent, loc)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s%s\n", indent, b)
		return err
	}
	fs := m.Descriptor().Fields()

	// Widest name first, so the values line up. Over the fields that will
	// actually be printed rather than all of them, or one long name nothing
	// sets pushes every value across the screen.
	width := 0
	shown := make([]protoreflect.FieldDescriptor, 0, fs.Len())
	for i := range fs.Len() {
		fd := fs.Get(i)
		if !m.Has(fd) {
			continue
		}
		if isZeroTime(m, fd) {
			continue
		}

		shown = append(shown, fd)
		if n := displayWidth(string(fd.Name())); n > width {
			width = n
		}
	}

	for _, fd := range shown {
		name := indent + padCells(string(fd.Name()), width+1)
		v := m.Get(fd)

		switch {
		case fd.IsList() && pdcolumn.Secret(fd):
			// How many, and nothing of any of them: what a single secret is
			// printed as says how much of it there is, and a list of them
			// printed element by element is a list of secrets in a terminal's
			// scrollback.
			fmt.Fprintf(w, "%s(%d values)\n", name, v.List().Len())

		case fd.IsList():
			l := v.List()
			fmt.Fprintf(w, "%s(%d)\n", name, l.Len())
			for i := range l.Len() {
				if fd.Kind() == protoreflect.MessageKind {
					if err := pretty(w, l.Get(i).Message(), indent+"  ", loc); err != nil {
						return err
					}
					continue
				}

				fmt.Fprintf(w, "%s  %s\n", indent, element(fd, l.Get(i)))
			}

		case fd.IsMap() && pdcolumn.Secret(fd):
			fmt.Fprintf(w, "%s(%d values)\n", name, v.Map().Len())

		case fd.IsMap():
			fmt.Fprintf(w, "%s\n", name)
			var err error
			v.Map().Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
				if fd.MapValue().Kind() == protoreflect.MessageKind && jsonMapped(fd.MapValue().Message()) {
					var b []byte
					b, err = humanJSON(v.Message(), indent+"  ", loc)
					if err != nil {
						return false
					}
					_, err = fmt.Fprintf(w, "%s  %s: %s\n", indent, k.String(), b)
					return err == nil
				}
				fmt.Fprintf(w, "%s  %s: %s\n", indent, k.String(), element(fd, v))
				return true
			})
			if err != nil {
				return err
			}

		case isTimestamp(fd):
			fmt.Fprintf(w, "%s%s\n", name, timeOf(v, loc))

		case isDuration(fd):
			fmt.Fprintf(w, "%s%s\n", name, durationOf(v))

		case fd.Kind() == protoreflect.EnumKind:
			// The name rather than the number. A schema that bothered to name
			// its values did so for a reader, and `state 3` is not that.
			ed := fd.Enum().Values().ByNumber(v.Enum())
			if ed == nil {
				fmt.Fprintf(w, "%s%d\n", name, v.Enum())
				continue
			}

			fmt.Fprintf(w, "%s%s\n", name, ed.Name())

		case fd.Kind() == protoreflect.MessageKind && jsonMapped(fd.Message()):
			b, err := humanJSON(v.Message(), indent, loc)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "%s%s\n", name, b); err != nil {
				return err
			}

		case fd.Kind() == protoreflect.MessageKind:
			// A nested entity is shown on one line when it can be -- its
			// identifier and its alias are what somebody is looking for, and
			// the rest of it is a `get` of its own.
			if s, ok := oneLine(v.Message()); ok {
				fmt.Fprintf(w, "%s%s\n", name, s)
				continue
			}

			fmt.Fprintf(w, "%s\n", strings.TrimRight(name, " "))
			if err := pretty(w, v.Message(), indent+"  ", loc); err != nil {
				return err
			}

		case fd.Kind() == protoreflect.BytesKind && isId(fd):
			fmt.Fprintf(w, "%s%s\n", name, uuidOf(v.Bytes()))

		case fd.Kind() == protoreflect.BytesKind:
			// Not an identifier, so there is nothing better to say than how
			// much of it there is. Printing the bytes themselves is what makes
			// a `secret` field land in a terminal's scrollback.
			fmt.Fprintf(w, "%s(%d bytes)\n", name, len(v.Bytes()))

		case fd.Kind() == protoreflect.StringKind:
			fmt.Fprintf(w, "%s%s\n", name, v.String())

		default:
			fmt.Fprintf(w, "%s%v\n", name, v.Interface())
		}
	}

	return nil
}

// element is one value of a list or a map of scalars, printed as a single
// field of its kind is: an identifier where the field says it holds them,
// `(n bytes)` for other bytes -- never Go's rendering of a byte slice, which
// is what Value.String gives one -- and anything else as itself.
//
// A list or a map is an identifier only where the field says so, with
// `(orm.field) = {type: TYPE_UUID}`: the rule of names [isId] falls back to
// is about one field, `id` and `<something>_id`, and a plural is not a name
// that says what it holds -- `sites` and `tenants` do, `previous` does not.
func element(fd protoreflect.FieldDescriptor, v protoreflect.Value) string {
	kind := fd.Kind()
	if fd.IsMap() {
		kind = fd.MapValue().Kind()
	}
	if kind != protoreflect.BytesKind {
		return v.String()
	}
	if saysUuid(fd) {
		return uuidOf(v.Bytes())
	}

	return fmt.Sprintf("(%d bytes)", len(v.Bytes()))
}

// saysUuid is whether a field's `(orm.field)` says it holds identifiers.
func saysUuid(fd protoreflect.FieldDescriptor) bool {
	opts, _ := proto.GetExtension(fd.Options(), ormpb.E_Field).(*ormpb.FieldOptions)
	return opts.GetType() == ormpb.Type_TYPE_UUID
}

// oneLine is a nested message worth a line rather than a block: an entity,
// named the way a person names one.
func oneLine(m protoreflect.Message) (string, bool) {
	fs := m.Descriptor().Fields()

	idf := fs.ByName("id")
	if idf == nil || idf.Kind() != protoreflect.BytesKind || !m.Has(idf) {
		return "", false
	}

	s := uuidOf(m.Get(idf).Bytes())
	if af := fs.ByName("alias"); af != nil && af.Kind() == protoreflect.StringKind && m.Has(af) {
		s = fmt.Sprintf("%s (%s)", m.Get(af).String(), s)
	}

	return s, true
}

// isId says a `bytes` field holds a payday identifier.
//
// # Two sources, because there are two kinds of message
//
// An **entity** is annotated. Every identifier it carries says so:
//
//	bytes actor_id = 8 [(orm.field) = {type: TYPE_UUID}];
//	bytes trace_id = 9;
//
// so for an entity the annotation is the whole answer, and its absence is an
// answer too -- `Audit.trace_id` ends in `_id`, is sixteen bytes, and is a trace
// identifier from somewhere else. A rule about names gets that one wrong.
//
// The **generated contract** is not annotated. `TenantRef`, `RobotAddRequest`
// and the rest are written by `pd gen` from the entity, and the `bytes id` on
// them carries no `(orm.field)` at all -- there is no column behind it to
// describe. Requiring the annotation there would mean an identifier in a
// request is never recognised, which is exactly where a person writes one.
//
// So: an annotated field is what it says; a field on an entity with no
// annotation is not an identifier; and a field on anything else falls back to
// payday's own field-number rule, which is written in names -- `id` is the key
// and everything pointing at one is `<something>_id`.
func isId(fd protoreflect.FieldDescriptor) bool {
	if opts, _ := proto.GetExtension(fd.Options(), ormpb.E_Field).(*ormpb.FieldOptions); opts != nil {
		return opts.GetType() == ormpb.Type_TYPE_UUID
	}

	if e, _ := proto.GetExtension(fd.Parent().Options(), pdpb.E_Entity).(*pdpb.Entity); e != nil {
		return false
	}

	n := string(fd.Name())
	return n == "id" || strings.HasSuffix(n, "_id")
}

func isTimestamp(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.MessageKind &&
		fd.Message().FullName() == "google.protobuf.Timestamp"
}

func isDuration(fd protoreflect.FieldDescriptor) bool {
	return fd.Kind() == protoreflect.MessageKind &&
		fd.Message().FullName() == "google.protobuf.Duration"
}

// durationOf is `720h0m0s` rather than a `seconds`/`nanos` pair.
func durationOf(v protoreflect.Value) string {
	d := &durationpb.Duration{}
	b, err := proto.Marshal(v.Message().Interface())
	if err != nil || proto.Unmarshal(b, d) != nil {
		return "-"
	}

	return d.AsDuration().String()
}

// isZeroTime is a timestamp that is set and means nothing.
//
// It happens: a `Select` that asked for a nested entity answers with one whose
// timestamps were never read, and prototext prints those as year one -- three
// lines of `seconds: -62135596800` in the middle of what somebody is reading.
func isZeroTime(m protoreflect.Message, fd protoreflect.FieldDescriptor) bool {
	if !isTimestamp(fd) || fd.IsList() {
		return false
	}

	return asTime(m.Get(fd)).IsZero()
}

func timeOf(v protoreflect.Value, locations ...*time.Location) string {
	t := asTime(v)
	if t.IsZero() {
		return "-"
	}

	loc := time.UTC
	if len(locations) > 0 && locations[0] != nil {
		loc = locations[0]
	}
	return t.In(loc).Format(time.RFC3339)
}

func asTime(v protoreflect.Value) time.Time {
	ts := &timestamppb.Timestamp{}
	b, err := proto.Marshal(v.Message().Interface())
	if err != nil || proto.Unmarshal(b, ts) != nil {
		return time.Time{}
	}

	return ts.AsTime()
}
