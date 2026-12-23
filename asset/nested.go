package asset

import (
	"cmp"
	"errors"
	"iter"
	"slices"
	"strconv"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pdpb"
)

// A file inside a column (payday#510): a `payday.Asset` held by a message the
// column is, by a list of them or by a map, at any depth, rather than being
// the column. The column is one document, written whole, and every file in it
// is claimed as a file that is the column is -- each for the row's tenant, in
// place -- so that what the row keeps is what the claims answered, all of it.
//
// What a column holds is read off the value by reflection, and not off a list
// of paths the generator wrote. The descriptor says which columns can hold a
// file, and the generator asks that; where in a value the files are is the
// value's to say, and a walk of the value finds every one of them however it
// is nested, a message that holds itself among it, since a value is finite
// where its type need not be. The walk reads generated messages and the
// dynamic ones a compiled patch document holds alike.

// assetName is the message a file is written as.
var assetName = (&pdpb.Asset{}).ProtoReflect().Descriptor().FullName()

// isAssetField is whether a value of `fd` is one `payday.Asset`: the column is the
// file, and not a document that holds files.
func isAssetField(fd protoreflect.FieldDescriptor) bool {
	return !fd.IsList() && !fd.IsMap() && fd.Message() != nil && fd.Message().FullName() == assetName
}

// Holds is whether the value of `fd` in `m` holds a `payday.Asset` that is
// set, at any depth: an asset message present, an element of a list of them,
// a value of a map. What a write of the field would have [ClaimIn] claim.
// A field that is one asset is not asked about here; see [isAssetField].
func Holds(m protoreflect.Message, fd protoreflect.FieldDescriptor) bool {
	held := false
	_ = walkField(m, fd, "", func(string, protoreflect.Message, func(*pdpb.Asset)) error {
		held = true
		return errStop
	})

	return held
}

// ClaimIn replaces every `payday.Asset` the value of `fd` in `m` holds with
// what `claim` answers of it, in place: what a write of a column that holds
// files sends on, each claimed for the row's tenant. `m` is changed, so a
// caller hands it a copy of the request -- the caller's message is theirs.
//
// A refusal is put at the place of the file in the field, as [At] puts it --
// `picture.variants[1].file.ref.digest` -- and is the first in the order of
// the value: fields by number, a list by index, a map by key. Nothing after
// it is claimed; what was claimed before it stays claimed, as a write that
// fails after its claim leaves its file (the package comment says why).
func ClaimIn(m protoreflect.Message, fd protoreflect.FieldDescriptor, claim func(*pdpb.Asset) (*pdpb.Asset, error)) error {
	return walkField(m, fd, string(fd.Name()), func(at string, a protoreflect.Message, put func(*pdpb.Asset)) error {
		c, err := claim(asAsset(a))
		if err != nil {
			return At(at, err)
		}
		put(c)
		return nil
	})
}

// Within is every `payday.Asset` the stored `m` holds, `m` itself if it is
// one, in the order [ClaimIn] claims them: what a reader of the files a row
// refers to counts ([RefOf]). Nil is none.
func Within(m proto.Message) iter.Seq[*pdpb.Asset] {
	return func(yield func(*pdpb.Asset) bool) {
		if m == nil {
			return
		}
		r := m.ProtoReflect()
		if !r.IsValid() {
			return
		}
		if r.Descriptor().FullName() == assetName {
			yield(asAsset(r))
			return
		}
		_ = walkMessage(r, "", func(_ string, a protoreflect.Message, _ func(*pdpb.Asset)) error {
			if !yield(asAsset(a)) {
				return errStop
			}
			return nil
		})
	}
}

// errStop ends a walk that has its answer.
var errStop = errors.New("asset: the walk was stopped")

// visit is handed each asset a walk meets: where it is, the asset as the value
// holds it, and what puts another in its place.
type visit func(at string, a protoreflect.Message, put func(*pdpb.Asset)) error

// walkField walks the value of `fd` in `m`, if it has one.
func walkField(m protoreflect.Message, fd protoreflect.FieldDescriptor, at string, f visit) error {
	switch {
	case fd.IsMap():
		vd := fd.MapValue()
		if vd.Message() == nil || !m.Has(fd) {
			return nil
		}
		mp := m.Get(fd).Map()
		keys := []protoreflect.MapKey{}
		mp.Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
			keys = append(keys, k)
			return true
		})
		slices.SortFunc(keys, compareKeys)
		for _, k := range keys {
			v := mp.Get(k).Message()
			at := at + "[" + keyOf(k) + "]"
			if isAsset(v) {
				err := f(at, v, func(c *pdpb.Asset) { mp.Set(k, valueAs(mp.NewValue(), c)) })
				if err != nil {
					return err
				}
				continue
			}
			if err := walkMessage(v, at, f); err != nil {
				return err
			}
		}
		return nil

	case fd.IsList():
		if fd.Message() == nil || !m.Has(fd) {
			return nil
		}
		l := m.Get(fd).List()
		for i := range l.Len() {
			v := l.Get(i).Message()
			at := at + "[" + strconv.Itoa(i) + "]"
			if isAsset(v) {
				err := f(at, v, func(c *pdpb.Asset) { l.Set(i, valueAs(l.NewElement(), c)) })
				if err != nil {
					return err
				}
				continue
			}
			if err := walkMessage(v, at, f); err != nil {
				return err
			}
		}
		return nil

	case fd.Message() != nil:
		if !m.Has(fd) {
			return nil
		}
		v := m.Get(fd).Message()
		if isAsset(v) {
			return f(at, v, func(c *pdpb.Asset) { m.Set(fd, valueAs(m.NewField(fd), c)) })
		}
		return walkMessage(v, at, f)
	}

	return nil
}

// walkMessage walks every field of `m` that is set, by number.
func walkMessage(m protoreflect.Message, at string, f visit) error {
	fs := m.Descriptor().Fields()
	for i := range fs.Len() {
		fd := fs.Get(i)
		if err := walkField(m, fd, join(at, string(fd.Name())), f); err != nil {
			return err
		}
	}

	return nil
}

func isAsset(m protoreflect.Message) bool {
	return m.Descriptor().FullName() == assetName
}

// asAsset is `m` as the generated type: itself where it is one, and a copy
// where it is a message built over the descriptor, as a compiled document's
// values are. The wire is what the two share.
func asAsset(m protoreflect.Message) *pdpb.Asset {
	if a, ok := m.Interface().(*pdpb.Asset); ok {
		return a
	}
	a := &pdpb.Asset{}
	b, err := proto.Marshal(m.Interface())
	if err == nil {
		err = proto.Unmarshal(b, a)
	}
	if err != nil {
		// Both are the same message, so the one cannot fail to be the
		// other; an asset that names nothing is refused by the claim.
		return &pdpb.Asset{}
	}

	return a
}

// valueAs is `c` as a value of the kind `blank` is a new one of: itself for
// the generated type, and copied into `blank` otherwise.
func valueAs(blank protoreflect.Value, c *pdpb.Asset) protoreflect.Value {
	if _, ok := blank.Message().Interface().(*pdpb.Asset); ok {
		return protoreflect.ValueOfMessage(c.ProtoReflect())
	}
	b, err := proto.Marshal(c)
	if err == nil {
		err = proto.UnmarshalOptions{Merge: true}.Unmarshal(b, blank.Message().Interface())
	}
	if err != nil {
		panic("asset: a claimed asset is not an asset: " + err.Error())
	}

	return blank
}

// keyOf is a map key as a field path writes it: a string quoted, so that a key
// with a `.` or a `]` in it is one key.
func keyOf(k protoreflect.MapKey) string {
	if s, ok := k.Interface().(string); ok {
		return strconv.Quote(s)
	}

	return k.String()
}

func compareKeys(a, b protoreflect.MapKey) int {
	switch x := a.Interface().(type) {
	case string:
		return cmp.Compare(x, b.Interface().(string))
	case bool:
		y := b.Interface().(bool)
		switch {
		case x == y:
			return 0
		case !x:
			return -1
		default:
			return 1
		}
	case int32:
		return cmp.Compare(x, b.Interface().(int32))
	case int64:
		return cmp.Compare(x, b.Interface().(int64))
	case uint32:
		return cmp.Compare(x, b.Interface().(uint32))
	case uint64:
		return cmp.Compare(x, b.Interface().(uint64))
	}

	return 0
}
