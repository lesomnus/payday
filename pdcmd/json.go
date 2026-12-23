package pdcmd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/pdid"
)

// Json is protojson with the identifiers written the way a person writes them.
//
// # Why there are two JSONs
//
// protojson encodes `bytes` as base64, and every payday identifier is a `bytes`
// field, so [ProtoJson] answers:
//
//	"id":  "AaABD/0ejxumAkRCTSq6vQ=="
//
// which is exactly right and nearly useless. It is the identifier, and it is not
// the identifier anybody can paste into the next command or match against a log
// line. A `jq` over a page of those is a page of values that have to be decoded
// before they mean anything.
//
// Rewriting them in place would have been the easy answer and the wrong one:
// what `-o protojson` produces has to be what protojson produces, or a script
// that feeds it back somewhere stops being able to. So this is a second format
// rather than a change to the first, and which one somebody gets is which one
// they asked for.
//
//	-o protojson   "id":  "AaABD/0ejxumAkRCTSq6vQ=="
//	-o json        "id": "01a0010f-fd1e-8f1b-a602-44424d2ababd"
//
// # What it changes and what it does not
//
// Only fields that hold an identifier: one the schema marks `type: TYPE_UUID`,
// and, on a message that is no entity -- a request, a reference -- one named
// `id` or `<something>_id`. Any other `bytes` field stays base64, because base64
// is what it is -- see [isId].
// Everything else is protojson's: the timestamps, the enum names, the
// number-as-string rules for 64-bit fields.
//
// Fields come out in the order the schema declares them rather than
// alphabetically, which is why this walks the descriptor rather than handing a
// decoded map back to the encoder. `id` first and the timestamps last is the
// order the message is written in and the order somebody reads it in.
var Json Printer = PrinterFunc(func(w io.Writer, m proto.Message) error {
	b, err := jsonOf(m.ProtoReflect(), "")
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(w, "%s\n", b)
	return err
})

// jsonOf renders one message, in schema order, with uuids for identifiers.
//
// It marshals with protojson first and re-emits, rather than encoding from
// scratch. protojson holds every rule about how a protobuf becomes JSON --
// 64-bit integers are strings, a `Timestamp` is RFC 3339, an enum is its name,
// a `FieldMask` is a comma-joined path list -- and an encoder written here would
// be a second, worse copy of all of it that drifts on the next well-known type
// somebody uses.
func jsonOf(m protoreflect.Message, indent string) ([]byte, error) {
	raw, err := protojson.Marshal(m.Interface())
	if err != nil {
		return nil, err
	}

	// These JSON shapes are values in their own right. Their object keys are
	// not protobuf fields: Struct's "fields" and Any's "type_url" are absent.
	// Scalars and arrays must also work when they are the root response.
	if jsonMapped(m.Descriptor()) {
		b := &bytes.Buffer{}
		if err := json.Indent(b, raw, indent, "  "); err != nil {
			return nil, err
		}
		return b.Bytes(), nil
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if fd := emptyItems(m); fd != nil {
		// A list with nothing in it is still a list; see [emptyItems].
		decoded[fd.JSONName()] = []any{}
	}

	b := &bytes.Buffer{}
	if err := emit(b, decoded, m.Descriptor(), indent); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

// emit writes `v` as a Json object, taking its key order from `d`.
func emit(b *bytes.Buffer, v map[string]any, d protoreflect.MessageDescriptor, indent string) error {
	inner := indent + "  "

	fs := d.Fields()
	first := true

	b.WriteString("{")
	for i := range fs.Len() {
		fd := fs.Get(i)

		// protojson writes the JSON name; the proto name is accepted as well,
		// so both are looked for. A field that is not in the map was not set.
		x, ok := v[fd.JSONName()]
		if !ok {
			x, ok = v[string(fd.Name())]
			if !ok {
				continue
			}
		}

		if !first {
			b.WriteString(",")
		}
		first = false

		fmt.Fprintf(b, "\n%s%q: ", inner, fd.JSONName())
		if err := emitValue(b, x, fd, inner); err != nil {
			return err
		}
	}

	if first {
		b.WriteString("}")
		return nil
	}

	fmt.Fprintf(b, "\n%s}", indent)
	return nil
}

func emitValue(b *bytes.Buffer, x any, fd protoreflect.FieldDescriptor, indent string) error {
	switch v := x.(type) {
	case []any:
		if len(v) == 0 {
			b.WriteString("[]")
			return nil
		}

		inner := indent + "  "
		b.WriteString("[")
		for i, e := range v {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(b, "\n%s", inner)
			if err := emitOne(b, e, fd, inner); err != nil {
				return err
			}
		}
		fmt.Fprintf(b, "\n%s]", indent)

		return nil

	default:
		return emitOne(b, x, fd, indent)
	}
}

func emitOne(b *bytes.Buffer, x any, fd protoreflect.FieldDescriptor, indent string) error {
	// A map is a message field too -- of its entry type, whose fields are `key`
	// and `value` -- but protojson writes it keyed by the map's own keys, so
	// walking it as the entry would find neither and print `{}`.
	if m, ok := x.(map[string]any); ok && fd.IsMap() {
		return emitMap(b, m, fd.MapValue(), indent)
	}

	if fd.Kind() == protoreflect.MessageKind && jsonMapped(fd.Message()) {
		out, err := json.MarshalIndent(x, indent, "  ")
		if err != nil {
			return err
		}
		b.Write(out)
		return nil
	}

	// A nested message, and only when it really came out as an object: a
	// well-known type is a message to the descriptor and a string to protojson,
	// and recursing into one with its descriptor would look for fields in a
	// string.
	if m, ok := x.(map[string]any); ok && fd.Kind() == protoreflect.MessageKind {
		return emit(b, m, fd.Message(), indent)
	}

	// The one substitution this format exists for.
	if s, ok := x.(string); ok && fd.Kind() == protoreflect.BytesKind && isId(fd) {
		if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
			if id, err := pdid.From(raw); err == nil {
				fmt.Fprintf(b, "%q", id.String())
				return nil
			}
		}
	}

	out, err := json.Marshal(x)
	if err != nil {
		return err
	}

	b.Write(out)
	return nil
}

// emitMap writes a map field, each value as the schema declares it, in the
// order protojson wrote the keys: sorted.
func emitMap(b *bytes.Buffer, v map[string]any, fd protoreflect.FieldDescriptor, indent string) error {
	if len(v) == 0 {
		b.WriteString("{}")
		return nil
	}

	keys := slices.Sorted(maps.Keys(v))
	inner := indent + "  "

	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(b, "\n%s%q: ", inner, k)
		if err := emitOne(b, v[k], fd, inner); err != nil {
			return err
		}
	}
	fmt.Fprintf(b, "\n%s}", indent)

	return nil
}

// unmarshalJson reads a request, accepting an identifier written either way.
//
// # Why this is not a second parser
//
// protojson reads `bytes` as base64, so the uuid a person just read out of
// `-o json` -- or off a screen, or out of a log -- cannot be typed back into a
// request. That is the round trip broken in the middle: this app prints an
// identifier one way and refuses to be told it that way.
//
// So the JSON is walked before protojson sees it, and a string standing where
// an identifier goes ([isId]) is re-encoded as base64. Only there: nothing else
// in the document is touched, and any other `bytes` field still means base64.
//
// # Why protojson cannot be left to work it out
//
// It does not refuse a uuid, which was the surprise. protojson accepts URL-safe
// base64 as well as standard, and `-` is in that alphabet, so
// `01a0010f-fd1e-8f1b-a602-44424d2ababd` decodes -- to 27 bytes of nothing. What
// comes back is `id: invalid Uuid (got 27 bytes)` from the server, which is a
// true statement about a value nobody wrote.
//
// So the substitution has to happen before protojson sees the document, which
// is what this does.
//
// # It does not guess
//
// The test is [pdid.Parse], so a string is converted only when it is exactly a
// uuid. Base64 of sixteen bytes is 24 characters ending in `==` and is not one,
// so nothing a caller meant as base64 is reinterpreted -- the ambiguity runs
// one way only, and that way is the one protojson gets wrong.
//
// That is why the lenient reading is the default. `--in protojson` turns it off
// for a caller that wants what protojson accepts and nothing more; it is a
// stricter contract rather than a different one.
func unmarshalJson(b []byte, m proto.Message, strict bool) error {
	if strict {
		return protojson.Unmarshal(b, m)
	}

	v, err := decodeJSON(b)
	if err != nil {
		return err
	}

	v, err = toWire(v, m.ProtoReflect().Descriptor(), nil)
	if err != nil {
		return err
	}

	out, err := json.Marshal(v)
	if err != nil {
		return err
	}

	return protojson.Unmarshal(out, m)
}

// toWire expands reference shorthand and encodes UUID strings as base64, and
// opens the file a `"@path"` names where a `payday.Asset` is expected, into
// `files`; see [Files]. With no `files` such a string is left as it is, for
// protojson to refuse.
func toWire(x any, d protoreflect.MessageDescriptor, files *named) (any, error) {
	if d == nil || jsonMapped(d) {
		return x, nil
	}
	if d.FullName() == assetName && files != nil {
		// A string where the schema has a message is otherwise nothing
		// protojson takes, so `@` here can mean nothing else.
		if text, ok := x.(string); ok && strings.HasPrefix(text, "@") {
			return files.add(text)
		}
	}
	if reference(d) {
		if text, ok := x.(string); ok {
			ref, err := RefParser{}.Parse(text)
			if err != nil {
				return nil, err
			}
			if err := ref.Expect(referenceDomain(d)); err != nil {
				return nil, err
			}
			m := dynamicpb.NewMessage(d)
			if err := ref.Fill(m); err != nil {
				return nil, err
			}
			raw, err := protojson.Marshal(m)
			if err != nil {
				return nil, err
			}
			return decodeJSON(raw)
		}
	}
	obj, ok := x.(map[string]any)
	if !ok {
		return x, nil
	}
	fs := d.Fields()
	for k, v := range obj {
		fd := fs.ByJSONName(k)
		if fd == nil {
			fd = fs.ByName(protoreflect.Name(k))
		}
		if fd == nil {
			// Not a field of this message. Left alone so that protojson is the
			// one to refuse it, with the name and the position it knows.
			continue
		}
		var err error
		switch {
		case fd.IsMap():
			if values, ok := v.(map[string]any); ok {
				for key, item := range values {
					values[key], err = oneToWire(item, fd.MapValue(), files)
					if err != nil {
						return nil, fmt.Errorf("%s[%s]: %w", k, key, err)
					}
				}
			}
		case fd.IsList():
			if values, ok := v.([]any); ok {
				for i, item := range values {
					values[i], err = oneToWire(item, fd, files)
					if err != nil {
						return nil, fmt.Errorf("%s[%d]: %w", k, i, err)
					}
				}
			}
		default:
			obj[k], err = oneToWire(v, fd, files)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	return obj, nil
}

func oneToWire(x any, fd protoreflect.FieldDescriptor, files *named) (any, error) {
	if fd.Kind() == protoreflect.MessageKind {
		// Only a generated Ref's unique-index member gets this abbreviation.
		// An ordinary one-field message keeps its ordinary protobuf contract.
		if _, object := x.(map[string]any); !object && x != nil && compactKey(fd) {
			inner := fd.Message().Fields().Get(0)
			x = map[string]any{inner.JSONName(): x}
		}
		return toWire(x, fd.Message(), files)
	}
	s, ok := x.(string)
	if !ok || fd.Kind() != protoreflect.BytesKind || !isId(fd) {
		return x, nil
	}
	id, err := pdid.Parse(s)
	if err != nil {
		return x, nil
	}
	return base64.StdEncoding.EncodeToString(id.Bytes()), nil
}

// jsonMapped identifies messages whose protobuf JSON form is not a traversal
// of their fields. Keep the allowlist explicit: other google.protobuf messages
// (notably descriptors) are ordinary messages and still use schema ordering.
// Any keeps the packed value's protojson form too, including its identifiers.
func jsonMapped(d protoreflect.MessageDescriptor) bool {
	if d == nil {
		return false
	}
	switch d.FullName() {
	case "google.protobuf.Any", "google.protobuf.Struct", "google.protobuf.Value", "google.protobuf.ListValue",
		"google.protobuf.Timestamp", "google.protobuf.Duration", "google.protobuf.FieldMask",
		"google.protobuf.DoubleValue", "google.protobuf.FloatValue", "google.protobuf.Int64Value", "google.protobuf.UInt64Value",
		"google.protobuf.Int32Value", "google.protobuf.UInt32Value", "google.protobuf.BoolValue", "google.protobuf.StringValue", "google.protobuf.BytesValue":
		return true
	default:
		return false
	}
}
