// Package resourcesearch_test is the tests of `resource`'s Search against
// fakes. They are here and not beside it because they use pdtest's engine,
// and pdtest reaches a database driver, the configuration and the trail: a
// test of `resource` is loaded by `go mod tidy` in every module that reaches
// `resource` -- `relation` does, and so each adapter of it built as a module
// of its own -- whose go.sum then had to name all of that for a test it never
// runs. Nothing here needs `resource`'s insides.
package resourcesearch_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/watch"
)

// The search of `resource`, against fakes: what is read is what a fake List
// or Get answers, and who may read what is what those fakes say -- so what is
// under test here is what the search does with them, and nothing about a
// database. internal/apptest holds the same rules through a real stack.

// messages are two entities built here rather than generated: `t.Row`, in a
// tenant, with a List, found by its alias, its name and its labels; and
// `t.Item`, global, with no List, found by its identifier and its alias.
func messages(t *testing.T) (row, item protoreflect.MessageDescriptor) {
	t.Helper()
	field := func(name string, n int32, typ descriptorpb.FieldDescriptorProto_Type, label descriptorpb.FieldDescriptorProto_Label, msg string) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{Name: &name, Number: &n, Type: typ.Enum(), Label: label.Enum()}
		if msg != "" {
			f.TypeName = &msg
		}
		return f
	}
	opt := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING
	byt := descriptorpb.FieldDescriptorProto_TYPE_BYTES
	entry := true
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name:    new("resource_search_test/t.proto"),
		Package: new("t"),
		Syntax:  new("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: new("Row"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("id", 1, byt, opt, ""),
				field("tenant_id", 2, byt, opt, ""),
				field("alias", 4, str, opt, ""),
				field("name", 5, str, opt, ""),
				field("labels", 7, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE, descriptorpb.FieldDescriptorProto_LABEL_REPEATED, ".t.Row.LabelsEntry"),
			},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name:    new("LabelsEntry"),
				Field:   []*descriptorpb.FieldDescriptorProto{field("key", 1, str, opt, ""), field("value", 2, str, opt, "")},
				Options: &descriptorpb.MessageOptions{MapEntry: &entry},
			}},
		}, {
			Name: new("Item"),
			Field: []*descriptorpb.FieldDescriptorProto{
				field("id", 1, byt, opt, ""),
				field("alias", 4, str, opt, ""),
			},
		}},
	}, nil)
	require.NoError(t, err)
	return fd.Messages().ByName("Row"), fd.Messages().ByName("Item")
}

const (
	rowDomain  pdid.Domain = 211
	itemDomain pdid.Domain = 212

	rowList = "/t.RowService/List"
	rowGet  = "/t.RowService/Get"
	itemGet = "/t.ItemService/Get"
)

var names = search.NewNames(
	search.Name{
		Type: "row", Entity: "t.Row", Domain: rowDomain,
		Fields:    []search.Field{{Number: 4, Name: "alias"}, {Number: 5, Name: "name"}, {Number: 7, Name: "labels", Map: true}},
		List:      rowList,
		ListByRef: true, ListFilters: 2,
		Get: rowGet,
	},
	search.Name{
		Type: "item", Entity: "t.Item", Domain: itemDomain,
		Fields: []search.Field{{Number: 1, Name: "id", ID: true}, {Number: 4, Name: "alias"}},
		Get:    itemGet,
	},
)

// stored is a row a fake holds: the message a read answers, and the tenant
// it is in.
type stored struct {
	msg    proto.Message
	id     pdid.Id
	tenant pdid.Id
}

// store is the fakes' rows and what they were asked, for both types. A row is
// answered to a caller whose frame sees its tenant (or to anybody, for the
// global type) and whom `refused` does not refuse -- what a wall and a Guard
// do, done here by the fake's own hand.
type store struct {
	t          *testing.T
	row, item  protoreflect.MessageDescriptor
	rows       []stored
	items      []stored
	refused    map[pdid.Id]bool
	page       int
	listErr    error
	pages      int
	refsAsked  [][]pdid.Id
	getsAsked  []pdid.Id
	hideName   bool
	unreadable error

	// narrowed says which types an app's own scope narrows for every
	// caller, by name, and narrowErr is what asking answers instead;
	// narrowAsked counts the asking.
	narrowed    map[string]bool
	narrowErr   error
	narrowAsked int
}

func newStore(t *testing.T) *store {
	row, item := messages(t)
	return &store{t: t, row: row, item: item, refused: map[pdid.Id]bool{}, page: 3, narrowed: map[string]bool{}}
}

func (s *store) addRow(tenant pdid.Id, alias, name string, labels map[string]string) pdid.Id {
	id := pdid.New(rowDomain)
	m := dynamicpb.NewMessage(s.row)
	fs := s.row.Fields()
	m.Set(fs.ByName("id"), protoreflect.ValueOfBytes(id.Bytes()))
	m.Set(fs.ByName("tenant_id"), protoreflect.ValueOfBytes(tenant.Bytes()))
	m.Set(fs.ByName("alias"), protoreflect.ValueOfString(alias))
	m.Set(fs.ByName("name"), protoreflect.ValueOfString(name))
	for k, v := range labels {
		m.Mutable(fs.ByName("labels")).Map().Set(protoreflect.ValueOfString(k).MapKey(), protoreflect.ValueOfString(v))
	}
	s.rows = append(s.rows, stored{m, id, tenant})
	return id
}

func (s *store) addItem(alias string) pdid.Id {
	id := pdid.New(itemDomain)
	m := dynamicpb.NewMessage(s.item)
	m.Set(s.item.Fields().ByName("id"), protoreflect.ValueOfBytes(id.Bytes()))
	m.Set(s.item.Fields().ByName("alias"), protoreflect.ValueOfString(alias))
	s.items = append(s.items, stored{m, id, pdid.Nil})
	return id
}

// visible is what a read as `ctx`'s caller answers of `v`: nothing for a row
// the wall or the Guard hides, and the row -- with its name cleared, when
// the app's "layer" hides names -- otherwise.
func (s *store) visible(ctx context.Context, v stored) proto.Message {
	if s.refused[v.id] {
		return nil
	}
	if v.tenant != pdid.Nil {
		f, ok := frame.From(ctx)
		if !ok || !(f.Scope.All() || slices.Contains(f.Scope.Ids(), v.tenant)) {
			return nil
		}
	}
	m := proto.Clone(v.msg)
	if s.hideName {
		m.ProtoReflect().Clear(m.ProtoReflect().Descriptor().Fields().ByName("name"))
	}
	return m
}

func (s *store) readable(ctx context.Context, by, entity string) ([]pdid.Id, bool, error) {
	if s.unreadable != nil {
		return nil, false, s.unreadable
	}
	if len(s.refused) == 0 {
		return nil, true, nil
	}
	ids := []pdid.Id{}
	for _, v := range append(slices.Clone(s.rows), s.items...) {
		if !s.refused[v.id] && v.id.Domain() == pdid.Domain(map[string]pdid.Domain{"t.Row": rowDomain, "t.Item": itemDomain}[entity]) {
			ids = append(ids, v.id)
		}
	}
	return ids, false, nil
}

// narrows is a type's SearchType.Narrowed: what `narrowed` says of it.
func (s *store) narrows(typ string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		s.narrowAsked++
		if s.narrowErr != nil {
			return false, s.narrowErr
		}
		return s.narrowed[typ], nil
	}
}

func (s *store) searching(engine search.Engine, policy gate.Policy) resource.Searching {
	return resource.Searching{
		Names:    names,
		Guard:    resource.Guard{Policy: policy},
		Engine:   engine,
		Readable: s.readable,
		Types: map[string]resource.SearchType{
			"row": {
				List: func(ctx context.Context, after string) ([]proto.Message, string, error) {
					s.pages++
					if s.listErr != nil {
						return nil, "", s.listErr
					}
					seen := []proto.Message{}
					for _, v := range s.rows {
						if m := s.visible(ctx, v); m != nil {
							seen = append(seen, m)
						}
					}
					at := 0
					if after != "" {
						at = int(after[0] - '0')
					}
					end := min(at+s.page, len(seen))
					next := ""
					if end < len(seen) {
						next = string(rune('0' + end))
					}
					return seen[at:end], next, nil
				},
				ListRefs: func(ctx context.Context, ids []pdid.Id) ([]proto.Message, error) {
					s.refsAsked = append(s.refsAsked, slices.Clone(ids))
					require.LessOrEqual(s.t, len(ids), 2, "one List names more rows than it filters by")
					out := []proto.Message{}
					for _, v := range s.rows {
						if slices.Contains(ids, v.id) {
							if m := s.visible(ctx, v); m != nil {
								out = append(out, m)
							}
						}
					}
					return out, nil
				},
				Get: func(ctx context.Context, id pdid.Id) (proto.Message, error) {
					s.t.Fatal("a row of a type read by reference is read by Get")
					return nil, nil
				},
				Narrowed: s.narrows("row"),
			},
			"item": {
				Global:   true,
				Narrowed: s.narrows("item"),
				Get: func(ctx context.Context, id pdid.Id) (proto.Message, error) {
					s.getsAsked = append(s.getsAsked, id)
					if s.refused[id] {
						return nil, status.Error(codes.PermissionDenied, "refused")
					}
					for _, v := range s.items {
						if v.id == id {
							return s.visible(ctx, v), nil
						}
					}
					return nil, status.Error(codes.NotFound, "no such item")
				},
			},
		},
	}
}

func (s *store) server(t *testing.T, engine search.Engine, policy gate.Policy, limits resource.SearchLimits) *resource.Server {
	t.Helper()
	x := s.searching(engine, policy)
	x.Limits = limits
	srv, err := resource.NewWith(watch.New(watch.Memory()), func(_ context.Context, v proto.Message) (proto.Message, error) { return v, nil }, nil, resource.WithSearch(x))
	require.NoError(t, err)
	return srv
}

// policy refuses the methods in it, and answers each caller its own tenant.
type policy map[string]bool

func (p policy) May(_ context.Context, c gate.Call) error {
	if p[c.Action] {
		return status.Errorf(codes.PermissionDenied, "%s: not for you", c.Action)
	}
	return nil
}

func (policy) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	return frame.Only(c.Tenant), nil
}

func as(ctx context.Context, tenant pdid.Id) context.Context {
	return frame.Into(ctx, frame.New(pdid.New(1), tenant, frame.Whole()).WithScope(frame.Only(tenant)))
}

// aliases is the alias of each row hit carries, in order.
func aliases(t *testing.T, res *pdpb.SearchResponse) []string {
	t.Helper()
	out := []string{}
	for _, h := range res.GetHits() {
		var m proto.Message
		switch h.GetValue().GetTypeUrl() {
		case "type.googleapis.com/t.Row":
			m = dynamicpb.NewMessage(rowDesc)
		case "type.googleapis.com/t.Item":
			m = dynamicpb.NewMessage(itemDesc)
		default:
			t.Fatalf("a hit of %s", h.GetValue().GetTypeUrl())
		}
		require.NoError(t, proto.Unmarshal(h.GetValue().GetValue(), m))
		out = append(out, m.ProtoReflect().Get(m.ProtoReflect().Descriptor().Fields().ByName("alias")).String())
	}
	return out
}

var rowDesc, itemDesc protoreflect.MessageDescriptor

func reported(res *pdpb.SearchResponse) map[string]pdpb.SearchIncomplete_Reason {
	out := map[string]pdpb.SearchIncomplete_Reason{}
	for _, v := range res.GetIncomplete() {
		out[v.GetType()] = v.GetReason()
	}
	return out
}

func req(query string, mut ...func(*pdpb.SearchRequest_builder)) *pdpb.SearchRequest {
	b := pdpb.SearchRequest_builder{Query: query}
	for _, f := range mut {
		f(&b)
	}
	return b.Build()
}

func fixture(t *testing.T) (*store, pdid.Id, pdid.Id) {
	s := newStore(t)
	rowDesc, itemDesc = s.row, s.item
	return s, pdid.New(pdid.Unknown), pdid.New(pdid.Unknown)
}

// both runs `f` against a search with no engine and against one with an honest
// engine holding a document of every row, each as its stored message makes it.
func both(t *testing.T, s *store, f func(t *testing.T, e *pdtest.SearchEngine, limits resource.SearchLimits)) {
	t.Run("naive", func(t *testing.T) { f(t, nil, resource.SearchLimits{}) })
	t.Run("engine", func(t *testing.T) {
		e := pdtest.NewSearchEngine(t)
		index(t, e, s)
		f(t, e, resource.SearchLimits{})
	})
}

// index writes the document of every row `s` holds to `e`.
func index(t *testing.T, e *pdtest.SearchEngine, s *store) {
	t.Helper()
	ops := []search.Op{}
	for _, v := range s.rows {
		n, _ := names.Of("row")
		lines, err := n.Lines(v.msg)
		require.NoError(t, err)
		ops = append(ops, search.Put(search.Doc{Type: "row", ID: v.id, Tenant: v.tenant, Lines: lines}))
	}
	for _, v := range s.items {
		n, _ := names.Of("item")
		lines, err := n.Lines(v.msg)
		require.NoError(t, err)
		ops = append(ops, search.Put(search.Doc{Type: "item", ID: v.id, Tenant: pdid.Nil, Lines: lines}))
	}
	require.NoError(t, e.Write(t.Context(), ops))
}

func serverOf(t *testing.T, s *store, e *pdtest.SearchEngine, p gate.Policy, l resource.SearchLimits) *resource.Server {
	if e == nil {
		return s.server(t, nil, p, l)
	}
	return s.server(t, e, p, l)
}

// TestASearchWithNothingToSearchIsUnimplemented: a server given no search --
// an app that declares none -- answers Unimplemented, and a search made of a
// table that does not say how each of its types is read is refused where
// the server is made.
func TestASearchWithNothingToSearchIsUnimplemented(t *testing.T) {
	x := require.New(t)
	srv, err := resource.New(watch.New(watch.Memory()), func(_ context.Context, v proto.Message) (proto.Message, error) { return v, nil })
	x.NoError(err)
	_, err = srv.Search(t.Context(), req("a"))
	x.Equal(codes.Unimplemented, status.Code(err))

	s, _, _ := fixture(t)
	bad := s.searching(nil, nil)
	delete(bad.Types, "item")
	_, err = resource.NewWith(watch.New(watch.Memory()), func(_ context.Context, v proto.Message) (proto.Message, error) { return v, nil }, nil, resource.WithSearch(bad))
	x.ErrorContains(err, "t.Item is in the table and no way to read it is given")

	bad = s.searching(nil, nil)
	ty := bad.Types["row"]
	ty.ListRefs = nil
	bad.Types["row"] = ty
	_, err = resource.NewWith(watch.New(watch.Memory()), func(_ context.Context, v proto.Message) (proto.Message, error) { return v, nil }, nil, resource.WithSearch(bad))
	x.ErrorContains(err, "filtered by reference")
}

// TestARequestIsCheckedAgainstTheSchemaTheSameForEveryCaller: what a request
// may name is the schema's, which every caller can read, so a refusal of it
// is the same whoever asks -- a caller of another tenant, one whose policy
// refuses every type, one with no frame at all -- and comes before anything
// is read or asked.
func TestARequestIsCheckedAgainstTheSchemaTheSameForEveryCaller(t *testing.T) {
	s, acme, other := fixture(t)
	s.addRow(acme, "arm", "Arm", nil)
	long := make([]byte, resource.MaxQuery+1)
	for i := range long {
		long[i] = 'a'
	}
	// 85 of U+FDFA are 255 bytes sent and fold to some 1,530 UTF-16 units,
	// past what the engine payday ships matches a line literally by.
	folds := strings.Repeat("ﷺ", 85)
	require.LessOrEqual(t, len(folds), resource.MaxQuery)
	require.Greater(t, len(search.Fold(folds)), resource.MaxFoldedQuery)
	many := make([]string, resource.MaxNames+1)
	for i := range many {
		many[i] = "t.Row"
	}
	cases := []struct {
		what string
		req  *pdpb.SearchRequest
		code codes.Code
		says string
	}{
		{"an empty query", req(""), codes.InvalidArgument, "query: nothing to search for"},
		{"a query of white space", req(" \t　"), codes.InvalidArgument, "query: nothing to search for"},
		{"a query too long", req(string(long)), codes.InvalidArgument, "query: at most 256 bytes"},
		{"a query that folds too long", req(folds), codes.InvalidArgument, "query: at most 1024 bytes once folded"},
		{"a query that folds too long, matched literally", req(folds, func(b *pdpb.SearchRequest_builder) { b.Match = pdpb.SearchMatch_SEARCH_MATCH_EXACT }), codes.InvalidArgument, "query: at most 1024 bytes once folded"},
		{"a mode there is not", req("a", func(b *pdpb.SearchRequest_builder) { b.Match = 9 }), codes.InvalidArgument, "match: 9 is not a way a search matches"},
		{"a type that declares no search", req("a", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Row", "t.Cell"} }), codes.InvalidArgument, `types[1]: "t.Cell" is no type a search finds; they are t.Item, t.Row`},
		{"a field none of the types declares", req("a", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Item"}; b.Fields = []string{"name"} }), codes.InvalidArgument, `fields[0]: "name" is declared by none of the types searched`},
		{"too many types", req("a", func(b *pdpb.SearchRequest_builder) { b.Types = many }), codes.InvalidArgument, "types: at most 64"},
	}
	callers := map[string]func(context.Context) context.Context{
		"acme":           func(ctx context.Context) context.Context { return as(ctx, acme) },
		"another":        func(ctx context.Context) context.Context { return as(ctx, other) },
		"nobody's":       func(ctx context.Context) context.Context { return ctx },
		"refused it all": func(ctx context.Context) context.Context { return as(ctx, acme) },
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			x := require.New(t)
			answers := map[string]string{}
			for who, ctx := range callers {
				p := gate.Policy(nil)
				if who == "refused it all" {
					p = policy{rowList: true, itemGet: true}
				}
				e := pdtest.NewSearchEngine(t)
				for _, srv := range []*resource.Server{s.server(t, nil, p, resource.SearchLimits{}), s.server(t, e, p, resource.SearchLimits{})} {
					s.pages = 0
					_, err := srv.Search(ctx(t.Context()), c.req)
					x.Equal(c.code, status.Code(err), who)
					answers[who] = status.Convert(err).Message()
					x.Zero(s.pages, "a refused request read a row")
				}
				x.Empty(e.Queries(), "a refused request asked the engine")
			}
			for who, v := range answers {
				x.Equal(c.says, v, who)
			}
		})
	}
}

// TestAQueryThatFoldsToTheBoundIsAnswered: a query sent within MaxQuery that
// folds to exactly MaxFoldedQuery bytes is searched, with an engine and
// without, and finds the row it is the alias of in each literal mode; a byte
// more once folded is refused.
func TestAQueryThatFoldsToTheBoundIsAnswered(t *testing.T) {
	s, acme, _ := fixture(t)
	unit := len(search.Fold("ﷺ"))
	n := resource.MaxFoldedQuery / unit
	at := strings.Repeat("ﷺ", n) + strings.Repeat("a", resource.MaxFoldedQuery-n*unit)
	require.LessOrEqual(t, len(at)+1, resource.MaxQuery)
	require.Len(t, search.Fold(at), resource.MaxFoldedQuery)
	s.addRow(acme, at, "", nil)

	both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
		x := require.New(t)
		ctx := as(t.Context(), acme)
		for _, m := range []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_EXACT, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS} {
			res, err := serverOf(t, s, e, nil, l).Search(ctx, req(at, func(b *pdpb.SearchRequest_builder) { b.Match = m }))
			x.NoError(err, m.String())
			x.Equal([]string{at}, aliases(t, res), m.String())
		}
		_, err := serverOf(t, s, e, nil, l).Search(ctx, req(at+"a"))
		x.Equal(codes.InvalidArgument, status.Code(err))
	})
}

// TestATypeTheCallerMayNotListIsNotSearched: the policy is asked about the
// method each type is read by -- its List, or its Get with none -- and a type
// it refuses is left out, said nowhere, as the resource stream reads a refusal
// as "send nothing"; every type refused is an empty answer and no error. A type
// the request named and the policy refuses is answered with the refusal, as
// that type's List answers this caller. On both paths.
func TestATypeTheCallerMayNotListIsNotSearched(t *testing.T) {
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "", nil)
	s.addItem("arm-2")
	both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
		x := require.New(t)
		ctx := as(t.Context(), acme)

		// With no engine the item, which has no List, is said and not read;
		// with one it is found.
		res, err := serverOf(t, s, e, nil, l).Search(ctx, req("arm"))
		x.NoError(err)
		if e == nil {
			x.Equal([]string{"arm-1"}, aliases(t, res))
		} else {
			x.ElementsMatch([]string{"arm-1", "arm-2"}, aliases(t, res))
		}

		if e != nil {
			e.Reset()
		}
		res, err = serverOf(t, s, e, policy{rowList: true}, l).Search(ctx, req("arm"))
		x.NoError(err)
		if e == nil {
			x.Empty(aliases(t, res))
		} else {
			x.Equal([]string{"arm-2"}, aliases(t, res))
		}
		x.NotContains(reported(res), "t.Row", "a type refused is said")

		res, err = serverOf(t, s, e, policy{rowList: true, itemGet: true}, l).Search(ctx, req("arm"))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.False(res.GetMore())
		x.Empty(res.GetIncomplete())

		_, err = serverOf(t, s, e, policy{rowList: true}, l).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Row", "t.Item"} }))
		x.Equal(codes.PermissionDenied, status.Code(err))
		x.Equal(rowList+": not for you", status.Convert(err).Message(), "what the List answers")
		if e != nil {
			for _, q := range e.Queries() {
				for _, k := range q.Kinds {
					x.NotEqual("row", k.Type, "a refused type was asked of the engine")
				}
			}
		}
	})
}

// TestANaiveSearchReadsEachListToItsCap: with no engine each type's List is
// read page by page, as far as the caps; a type read to its cap with rows
// left, or not read because the call's cap was spent, is reported unfinished
// -- never cut short silently -- and a type with no List is reported as one a
// search with no engine cannot read. Matches come better first, then in the
// types' order, then in the List's.
func TestANaiveSearchReadsEachListToItsCap(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	for _, v := range []string{"xarm", "arm", "armada", "farm", "arms", "arm"} {
		s.addRow(acme, v, "", nil)
	}
	s.addItem("arm")
	ctx := as(t.Context(), acme)

	res, err := s.server(t, nil, nil, resource.SearchLimits{}).Search(ctx, req("ARM"))
	x.NoError(err)
	x.Equal([]string{"arm", "arm", "armada", "arms", "xarm", "farm"}, aliases(t, res), "equal, then prefix, then inside; of one degree, the List's order")
	x.False(res.GetMore())
	x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Item": pdpb.SearchIncomplete_REASON_NO_LIST}, reported(res))

	res, err = s.server(t, nil, nil, resource.SearchLimits{}).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Limit = 2 }))
	x.NoError(err)
	x.Equal([]string{"arm", "arm"}, aliases(t, res))
	x.True(res.GetMore(), "a match left out by the limit")

	// The cap at a page's end, with another page after it; and in a page's
	// middle.
	for _, most := range []int{3, 4} {
		res, err = s.server(t, nil, nil, resource.SearchLimits{RowsPerType: most}).Search(ctx, req("arm"))
		x.NoError(err)
		x.Len(aliases(t, res), most, "only what was read is matched")
		x.Equal(pdpb.SearchIncomplete_REASON_UNFINISHED, reported(res)["t.Row"], "a type read to its cap is said")
	}
	res, err = s.server(t, nil, nil, resource.SearchLimits{RowsPerType: 6}).Search(ctx, req("arm"))
	x.NoError(err)
	x.NotContains(reported(res), "t.Row", "every row was read")

	// The call's cap, below the type's: it bounds the type as its own does.
	res, err = s.server(t, nil, nil, resource.SearchLimits{RowsPerCall: 2}).Search(ctx, req("arm"))
	x.NoError(err)
	x.Len(aliases(t, res), 2)
	x.Equal(pdpb.SearchIncomplete_REASON_UNFINISHED, reported(res)["t.Row"])
}

// TestAListThatCannotBeNarrowedIsSaidOrAnswered: a List under relations that
// cannot be narrowed answers Unimplemented (no Lister) or FailedPrecondition
// for TOO_MANY_READABLE (more than Most); a search of every type leaves the type out and says why,
// and one that named it answers that error, as its List does. Any other error
// fails the search. On both paths: the engine's narrowing asks the same
// Lister.
func TestAListThatCannotBeNarrowedIsSaidOrAnswered(t *testing.T) {
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "", nil)
	s.addItem("arm-2")
	for _, v := range []struct {
		fail error
		why  pdpb.SearchIncomplete_Reason
	}{
		{status.Error(codes.Unimplemented, "relations said so"), pdpb.SearchIncomplete_REASON_UNLISTABLE},
		{pderr.Refusef(pderr.TooManyReadable, "relations said so"), pdpb.SearchIncomplete_REASON_TOO_MANY},
	} {
		t.Run(status.Code(v.fail).String(), func(t *testing.T) {
			both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
				x := require.New(t)
				ctx := as(t.Context(), acme)
				fail := v.fail
				if e == nil {
					s.listErr = fail
				} else {
					s.unreadable = fail
				}
				defer func() { s.listErr, s.unreadable = nil, nil }()

				res, err := serverOf(t, s, e, nil, l).Search(ctx, req("arm"))
				x.NoError(err)
				if e == nil {
					x.Empty(aliases(t, res), "the item has no List, and the row's List failed")
					x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Row": v.why, "t.Item": pdpb.SearchIncomplete_REASON_NO_LIST}, reported(res))
				} else {
					// The engine path asks the Lister of every type it searches.
					x.Empty(aliases(t, res))
					x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Row": v.why, "t.Item": v.why}, reported(res))
				}

				_, err = serverOf(t, s, e, nil, l).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Row"} }))
				x.Equal(status.Code(v.fail), status.Code(err))
				x.Equal("relations said so", status.Convert(err).Message())
			})
		})
	}

	t.Run("any other error", func(t *testing.T) {
		both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
			x := require.New(t)
			fail := status.Error(codes.Unavailable, "the engine is down")
			if e == nil {
				s.listErr = fail
			} else {
				s.unreadable = fail
			}
			defer func() { s.listErr, s.unreadable = nil, nil }()
			_, err := serverOf(t, s, e, nil, l).Search(as(t.Context(), acme), req("arm"))
			x.Equal(codes.Unavailable, status.Code(err))
		})
	})

	// A List of the app's own, or a limiter behind it: not that the caller may
	// read too much, and saying so would send them to narrow a search that has
	// only to wait.
	t.Run("a List out of something else", func(t *testing.T) {
		both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
			x := require.New(t)
			fail := pderr.After(time.Second, pderr.Refusef(pderr.RateLimited, "too many calls"))
			if e == nil {
				s.listErr = fail
			} else {
				s.unreadable = fail
			}
			defer func() { s.listErr, s.unreadable = nil, nil }()
			_, err := serverOf(t, s, e, nil, l).Search(as(t.Context(), acme), req("arm"))
			x.Equal(codes.ResourceExhausted, status.Code(err))
			x.Equal(pderr.RateLimited, pderr.ReasonOf(err))
		})
	})
}

// TestAnEngineIsAskedOnlyAboutWhatTheCallerMayRead: each type is asked about
// with the tenants the caller's List would be narrowed to -- every tenant for
// a global type -- and the rows the relations let it read, in the fields it
// asked about; a caller who sees no tenant asks nothing about a type behind
// the wall, and one who may read no row of a type asks nothing about it.
func TestAnEngineIsAskedOnlyAboutWhatTheCallerMayRead(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	a := s.addRow(acme, "arm-1", "", nil)
	b := s.addRow(acme, "arm-2", "", nil)
	i := s.addItem("arm-3")
	s.refused[b] = true
	e := pdtest.NewSearchEngine(t)
	index(t, e, s)

	res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(as(t.Context(), acme), req("arm", func(b *pdpb.SearchRequest_builder) {
		b.Fields = []string{"alias", "labels"}
		b.LabelKeys = []string{"cad/file"}
		b.Match = pdpb.SearchMatch_SEARCH_MATCH_PREFIX
		b.Limit = 5
	}))
	x.NoError(err)
	x.Equal([]string{"arm-3", "arm-1"}, aliases(t, res))
	qs := e.TakeQueries()
	x.Len(qs, 1, "the engine is asked once")
	// The limit, one, and the slack: what a few candidates dropped in the
	// read back are made up from without asking again.
	x.Equal(search.Query{Text: "arm", Mode: search.Prefix, Limit: 5 + 1 + resource.DefaultSlack, Kinds: []search.Kind{
		{Type: "item", Tenants: search.Every(), Readable: search.Only(i), Fields: []int32{4}, Keys: []string{"cad/file"}},
		{Type: "row", Tenants: search.Only(acme), Readable: search.Only(a), Fields: []int32{4, 7}, Keys: []string{"cad/file"}},
	}}, qs[0])

	// Nobody's tenant: nothing asked about the walled type.
	nowhere := frame.Into(t.Context(), frame.New(pdid.New(1), pdid.Nil, frame.Whole()).WithScope(frame.Only()))
	_, err = s.server(t, e, nil, resource.SearchLimits{}).Search(nowhere, req("arm"))
	x.NoError(err)
	qs = e.TakeQueries()
	x.Len(qs, 1)
	x.Len(qs[0].Kinds, 1)
	x.Equal("item", qs[0].Kinds[0].Type)

	// No row readable: nothing asked about it, and with nothing to ask,
	// no query at all.
	s.refused[a], s.refused[i] = true, true
	res, err = s.server(t, e, nil, resource.SearchLimits{}).Search(as(t.Context(), acme), req("arm"))
	x.NoError(err)
	x.Empty(res.GetHits())
	x.Empty(e.TakeQueries())
}

// TestWhatALyingEngineAnswersIsNotShown: an engine that answers rows of other
// tenants, rows the caller may not read, rows that are not there, types not
// asked about, the same row twice, more than its limit, or `more` the wrong
// way round, has none of it shown: a candidate the query could not have let
// through is dropped before anything is read, and the rest are read back as
// the caller, which drops what it may not read.
func TestWhatALyingEngineAnswersIsNotShown(t *testing.T) {
	s, acme, other := fixture(t)
	mine := s.addRow(acme, "arm-mine", "", nil)
	theirs := s.addRow(other, "arm-theirs", "", nil)
	hidden := s.addRow(acme, "arm-hidden", "", nil)
	item := s.addItem("arm-item")
	s.refused[hidden] = true
	ghost := pdid.New(rowDomain)
	foreign := pdid.New(itemDomain)

	for _, lie := range []struct {
		what string
		tell func(*pdtest.SearchEngine)
	}{
		{"tenants ignored", func(e *pdtest.SearchEngine) { e.IgnoreTenants() }},
		{"readable ignored", func(e *pdtest.SearchEngine) { e.IgnoreReadable() }},
		{"text ignored", func(e *pdtest.SearchEngine) { e.IgnoreText() }},
		{"limit ignored", func(e *pdtest.SearchEngine) { e.IgnoreTenants().IgnoreReadable().IgnoreLimit() }},
		{"more flipped", func(e *pdtest.SearchEngine) { e.FlipMore() }},
		{"rows invented", func(e *pdtest.SearchEngine) {
			e.Invent(search.Candidate{Type: "row", ID: ghost}, search.Candidate{Type: "row", ID: theirs}, search.Candidate{Type: "row", ID: hidden})
		}},
		{"anything at all", func(e *pdtest.SearchEngine) {
			e.FindWith(func(search.Query) ([]search.Candidate, bool) {
				return []search.Candidate{
					{Type: "cell", ID: mine}, {Type: "item", ID: mine}, {Type: "row", ID: foreign},
					{Type: "row", ID: theirs}, {Type: "row", ID: hidden}, {Type: "row", ID: ghost},
					{Type: "row", ID: mine}, {Type: "row", ID: mine}, {Type: "item", ID: item},
				}, true
			})
		}},
	} {
		t.Run(lie.what, func(t *testing.T) {
			x := require.New(t)
			e := pdtest.NewSearchEngine(t)
			index(t, e, s)
			lie.tell(e)
			s.refsAsked, s.getsAsked = nil, nil

			res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(as(t.Context(), acme), req("arm", func(b *pdpb.SearchRequest_builder) { b.Limit = 5 }))
			x.NoError(err)
			got := aliases(t, res)
			x.Subset([]string{"arm-mine", "arm-item"}, got)
			x.NotContains(got, "arm-theirs")
			x.NotContains(got, "arm-hidden")
			x.False(res.GetMore(), "more is true of fewer rows than the limit")
			x.Equal(len(got), len(slices.Compact(slices.Clone(got))), "a row answered twice")

			// What was read: only rows the query let through.
			for _, ids := range s.refsAsked {
				for _, id := range ids {
					x.NotEqual(hidden, id, "a row the relations refuse was read on the engine's word")
					x.NotEqual(foreign, id, "an identifier of another type was read as a row")
				}
			}
			for _, id := range s.getsAsked {
				x.Equal(item, id, "an item was read on the engine's word")
			}

			// And it was told the conditions, whatever it did with them.
			for _, q := range e.Queries() {
				for _, k := range q.Kinds {
					if k.Type == "row" {
						x.Equal(search.Only(acme), k.Tenants)
						x.False(k.Readable.All)
						x.NotContains(k.Readable.IDs, hidden)
					}
				}
			}
		})
	}
}

// TestALiteralModeIsCheckedOnTheRowAsRead: for EXACT, PREFIX and CONTAINS each
// row read back is matched again as it was read, and dropped when it does not
// match -- an index is a copy and may be late, and an engine's analyzer is not
// search.Match -- so a value changed since it was indexed, or one the app's
// layer cleared for this caller, does not find the row. For the unspecified
// mode the engine's word stands.
func TestALiteralModeIsCheckedOnTheRowAsRead(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "Hidden Name", nil)
	e := pdtest.NewSearchEngine(t)
	index(t, e, s)
	s.hideName = true
	ctx := as(t.Context(), acme)

	for _, m := range []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_EXACT, pdpb.SearchMatch_SEARCH_MATCH_PREFIX, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS} {
		res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("hidden name", func(b *pdpb.SearchRequest_builder) { b.Match = m }))
		x.NoError(err)
		x.Empty(res.GetHits(), m.String())
		x.False(res.GetMore())
	}
	res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("hidden name"))
	x.NoError(err)
	x.Equal([]string{"arm-1"}, aliases(t, res), "the engine's word, in the unspecified mode")

	// An engine whose analyzer is not Match: what it answers in a literal
	// mode that Match does not, is not answered.
	e.Honest().IgnoreText()
	res, err = s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("zzz", func(b *pdpb.SearchRequest_builder) { b.Match = pdpb.SearchMatch_SEARCH_MATCH_CONTAINS }))
	x.NoError(err)
	x.Empty(res.GetHits())
}

// TestMoreIsOnlyAboutRowsTheCallerMayRead: with an engine, `more` is whether
// more rows than the limit survived the read back, and nothing the engine said
// of the rest: a candidate dropped is not counted. So a query that the
// engine's honest `more` would answer true of because of a row the read back
// drops -- an entry the index has not caught up with, or a row a layer hides;
// here a fake read that answers nothing of it -- is answered false, and a page
// shorter than the limit is never `more`.
func TestMoreIsOnlyAboutRowsTheCallerMayRead(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "", nil)
	s.addRow(acme, "arm-2", "", nil)
	scoped := s.addRow(acme, "arm-3", "", nil)
	e := pdtest.NewSearchEngine(t)
	index(t, e, s)
	ctx := as(t.Context(), acme)
	limit := func(n uint32) func(*pdpb.SearchRequest_builder) {
		return func(b *pdpb.SearchRequest_builder) { b.Limit = n }
	}

	res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm", limit(2)))
	x.NoError(err)
	x.Len(res.GetHits(), 2)
	x.True(res.GetMore())

	// Gone from the read: the engine still has it, the read does not.
	s.rows = slices.DeleteFunc(s.rows, func(v stored) bool { return v.id == scoped })
	res, err = s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm", limit(2)))
	x.NoError(err)
	x.Len(res.GetHits(), 2)
	x.False(res.GetMore(), "more is told by a row the caller cannot read")

	res, err = s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm", limit(1)))
	x.NoError(err)
	x.Len(res.GetHits(), 1)
	x.True(res.GetMore())
}

// TestAnEngineThatFailsFailsTheSearch: an engine that errs, takes longer than
// the search waits, or panics, is Unavailable, in this package's words and not
// the engine's; no row is answered, and no List is read in its place.
func TestAnEngineThatFailsFailsTheSearch(t *testing.T) {
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "", nil)
	for _, f := range []struct {
		what string
		make func(*pdtest.SearchEngine)
	}{
		{"an error", func(e *pdtest.SearchEngine) { e.OnFind().Fail(errors.New("the query arm-1 failed")) }},
		{"a timeout", func(e *pdtest.SearchEngine) { e.OnFind().Delay(time.Minute) }},
		{"one that ignores its context", func(e *pdtest.SearchEngine) {
			e.OnFind().Before(func(context.Context) error { time.Sleep(time.Second); return nil })
		}},
		{"a panic", func(e *pdtest.SearchEngine) { e.OnFind().Panic("arm-1") }},
	} {
		t.Run(f.what, func(t *testing.T) {
			x := require.New(t)
			e := pdtest.NewSearchEngine(t)
			index(t, e, s)
			f.make(e)
			s.pages, s.refsAsked = 0, nil
			srv := s.server(t, e, nil, resource.SearchLimits{EngineTimeout: 50 * time.Millisecond})
			res, err := srv.Search(as(t.Context(), acme), req("arm"))
			x.Nil(res)
			x.Equal(codes.Unavailable, status.Code(err))
			x.NotContains(status.Convert(err).Message(), "arm")
			x.Zero(s.pages, "a List was read in the engine's place")
			x.Empty(s.refsAsked)
		})
	}
}

// TestAFieldALayerClearedDoesNotMatchWithNoEngine: a search with no engine
// matches the row as the List answered it, so a value the app's layer cleared
// for this caller matches nothing even when the request names its field.
func TestAFieldALayerClearedDoesNotMatchWithNoEngine(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm-1", "Secret Name", nil)
	ctx := as(t.Context(), acme)

	res, err := s.server(t, nil, nil, resource.SearchLimits{}).Search(ctx, req("secret"))
	x.NoError(err)
	x.Equal([]string{"arm-1"}, aliases(t, res))

	s.hideName = true
	for _, fields := range [][]string{nil, {"name"}} {
		res, err = s.server(t, nil, nil, resource.SearchLimits{}).Search(ctx, req("secret", func(b *pdpb.SearchRequest_builder) { b.Fields = fields }))
		x.NoError(err)
		x.Empty(res.GetHits())
	}
}

// TestALabelIsMatchedUnderTheKeysNamed: of a map field, a value is matched
// only under the keys the request names, and under every key when it names
// none. On both paths.
func TestALabelIsMatchedUnderTheKeysNamed(t *testing.T) {
	s, acme, _ := fixture(t)
	s.addRow(acme, "a", "", map[string]string{"cad/file": "Cover.STEP"})
	s.addRow(acme, "b", "", map[string]string{"note": "cover me"})
	both(t, s, func(t *testing.T, e *pdtest.SearchEngine, l resource.SearchLimits) {
		x := require.New(t)
		ctx := as(t.Context(), acme)
		res, err := serverOf(t, s, e, nil, l).Search(ctx, req("cover", func(b *pdpb.SearchRequest_builder) { b.Fields = []string{"labels"} }))
		x.NoError(err)
		x.ElementsMatch([]string{"a", "b"}, aliases(t, res))

		res, err = serverOf(t, s, e, nil, l).Search(ctx, req("cover", func(b *pdpb.SearchRequest_builder) {
			b.Fields = []string{"labels"}
			b.LabelKeys = []string{"cad/file"}
		}))
		x.NoError(err)
		x.Equal([]string{"a"}, aliases(t, res))
	})
}

// TestATypeNarrowedBeyondTheQueryIsReadByItsListWithAnEngine: a type whose
// reads are narrowed for the caller by more than an engine's query says is not
// asked of the engine -- no kind of it in any query -- and is searched by its
// List, as with no engine, under the same caps. The answer is the engine's
// survivors first, in its order, then the rows the Lists matched, better
// first; `limit` is of the whole, and `more` whether anything of either part
// was left out by it.
func TestATypeNarrowedBeyondTheQueryIsReadByItsListWithAnEngine(t *testing.T) {
	s, acme, _ := fixture(t)
	for _, v := range []string{"xarm", "arm-1", "arm"} {
		s.addRow(acme, v, "", nil)
	}
	s.addItem("xarm-i")
	s.addItem("arm")
	s.narrowed["row"] = true
	ctx := as(t.Context(), acme)
	e := pdtest.NewSearchEngine(t)
	index(t, e, s)

	for _, v := range []struct {
		limit uint32
		hits  []string
		more  bool
	}{
		{10, []string{"arm", "xarm-i", "arm", "arm-1", "xarm"}, false},
		{5, []string{"arm", "xarm-i", "arm", "arm-1", "xarm"}, false},
		{4, []string{"arm", "xarm-i", "arm", "arm-1"}, true},
		{2, []string{"arm", "xarm-i"}, true},
		{1, []string{"arm"}, true},
	} {
		x := require.New(t)
		res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Limit = v.limit }))
		x.NoError(err)
		x.Equal(v.hits, aliases(t, res), "the engine's, in its order, then the List's, better first: limit %d", v.limit)
		x.Equal(v.more, res.GetMore(), "limit %d", v.limit)
		x.Empty(res.GetIncomplete())
		for _, q := range e.TakeQueries() {
			for _, k := range q.Kinds {
				x.NotEqual("row", k.Type, "a narrowed type was asked of the engine")
			}
		}
	}

	t.Run("its cap", func(t *testing.T) {
		x := require.New(t)
		res, err := s.server(t, e, nil, resource.SearchLimits{RowsPerType: 2}).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Row"} }))
		x.NoError(err)
		x.Equal([]string{"arm-1", "xarm"}, aliases(t, res), "only what was read is matched")
		x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Row": pdpb.SearchIncomplete_REASON_UNFINISHED}, reported(res))
		x.Empty(e.TakeQueries(), "nothing to ask an engine")
	})

	t.Run("no List", func(t *testing.T) {
		x := require.New(t)
		s.narrowed["item"] = true
		defer delete(s.narrowed, "item")
		res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm"))
		x.NoError(err)
		x.Equal([]string{"arm", "arm-1", "xarm"}, aliases(t, res))
		x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Item": pdpb.SearchIncomplete_REASON_NO_LIST}, reported(res))
		x.Empty(e.TakeQueries(), "nothing to ask an engine")
	})

	t.Run("cannot be asked", func(t *testing.T) {
		// What a List that failed so answers: said for a search of every
		// type, the error for one that named it, and any other error fails
		// the search.
		x := require.New(t)
		s.narrowErr = status.Error(codes.Unimplemented, "the scope said so")
		defer func() { s.narrowErr = nil }()
		res, err := s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm"))
		x.NoError(err)
		x.Empty(res.GetHits())
		x.Equal(map[string]pdpb.SearchIncomplete_Reason{"t.Row": pdpb.SearchIncomplete_REASON_UNLISTABLE, "t.Item": pdpb.SearchIncomplete_REASON_UNLISTABLE}, reported(res))
		_, err = s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm", func(b *pdpb.SearchRequest_builder) { b.Types = []string{"t.Row"} }))
		x.Equal(codes.Unimplemented, status.Code(err))
		s.narrowErr = status.Error(codes.Internal, "the scope broke")
		_, err = s.server(t, e, nil, resource.SearchLimits{}).Search(ctx, req("arm"))
		x.Equal(codes.Internal, status.Code(err))
		x.Empty(e.TakeQueries())
	})
}

// TestWhetherATypeIsNarrowedIsAskedOnlyWithAnEngine: with no engine, nothing
// asks it and nothing changes -- every type is read by its List as before. A
// search with an engine is refused where it is made when a type cannot say,
// rather than reading "cannot tell" as either answer.
func TestWhetherATypeIsNarrowedIsAskedOnlyWithAnEngine(t *testing.T) {
	x := require.New(t)
	s, acme, _ := fixture(t)
	s.addRow(acme, "arm", "", nil)
	s.narrowed["row"] = true
	res, err := s.server(t, nil, nil, resource.SearchLimits{}).Search(as(t.Context(), acme), req("arm"))
	x.NoError(err)
	x.Equal([]string{"arm"}, aliases(t, res))
	x.Zero(s.narrowAsked)

	for _, engine := range []bool{false, true} {
		v := s.searching(nil, nil)
		if engine {
			v = s.searching(pdtest.NewSearchEngine(t), nil)
		}
		ty := v.Types["item"]
		ty.Narrowed = nil
		v.Types["item"] = ty
		_, err = resource.NewWith(watch.New(watch.Memory()), func(_ context.Context, v proto.Message) (proto.Message, error) { return v, nil }, nil, resource.WithSearch(v))
		if engine {
			x.ErrorContains(err, "t.Item: an engine is given and nothing says whether")
		} else {
			x.NoError(err)
		}
	}
}
