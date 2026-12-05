package resource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/watch"
)

// What a search is bounded by. Each is a fixed number rather than a setting:
// a search answers a person typing into a box, and none of them is a number a
// deployment has a reason to know better than this.
const (
	// MaxQuery is the longest query, in bytes, as it was sent. A name, a label
	// or an identifier pasted from a log is well under it; a page of text is
	// not something a search box is for, and folding one is work done before
	// anything is known about the caller.
	MaxQuery = 256

	// DefaultLimit is how many rows a search that names no limit answers, and
	// MaxLimit the most any does: enough to choose from, which is what a
	// search is for. Reading every row that matches is a List's work.
	DefaultLimit = 20
	MaxLimit     = 100

	// MaxNames is the most types, fields or label keys one request names. Each
	// is checked against the schema before anything is read; this keeps a
	// request from making that check long.
	MaxNames = 64

	// DefaultRowsPerType and DefaultRowsPerCall are how many rows a search with
	// no engine reads, of one type and in all: what it is for is the sandbox, a
	// development server and a test, each a few hundred rows. A type read to
	// the first with rows left is reported unfinished.
	DefaultRowsPerType = 1000
	DefaultRowsPerCall = 5000

	// DefaultEngineTimeout is how long an engine is waited for, under whatever
	// deadline the call has: a search that waits longer than this for
	// candidates has already failed the person typing.
	DefaultEngineTimeout = 3 * time.Second
)

// SearchLimits are the bounds of a search with no engine, and how long one
// with an engine waits. The zero value of each is its default; a test sets
// them to see a bound reached without writing a thousand rows.
type SearchLimits struct {
	RowsPerType   int
	RowsPerCall   int
	EngineTimeout time.Duration
}

func (l SearchLimits) orDefault() SearchLimits {
	if l.RowsPerType <= 0 {
		l.RowsPerType = DefaultRowsPerType
	}
	if l.RowsPerCall <= 0 {
		l.RowsPerCall = DefaultRowsPerCall
	}
	if l.EngineTimeout <= 0 {
		l.EngineTimeout = DefaultEngineTimeout
	}
	return l
}

// Searching is what a [Server] answers `Search` with. The generated
// `pd.Search` makes it from an app's served stack; a [Server] given none
// answers Unimplemented.
//
// Every read here is a read of the served stack -- the value an app registers
// for its entities, with its wall, its relations and each of its layers -- and
// not of a server beneath it, nor a second stack built for search: so a row
// is answered only as that stack would answer it to the same caller, and a
// rule an app adds to its stack is a rule a search keeps without being told.
type Searching struct {
	// Names is the app's table of what a search finds, `pd.SearchNames`.
	Names search.Names

	// Types is how each type of Names is read, by [search.Name.Type]: one
	// entry for each, and none for any other.
	Types map[string]SearchType

	// Guard is what each type is held to before it is searched: the method a
	// caller reads it by -- its List, or its Get where it has none -- as a
	// call to that method is held on the way in. Build it as the resource
	// stream's is built, `config.ServerConfig.Guard`.
	Guard Guard

	// Readable answers which rows of `entity` the caller may read, as a List
	// named `by` would be narrowed: `relation.Guard.Readable` of the relations
	// installed on the served stack's sink. Nil where none is installed, and
	// then every row is.
	Readable func(ctx context.Context, by string, entity string) (ids []pdid.Id, all bool, err error)

	// Engine is what candidates are asked of. Nil is a search with no engine,
	// which reads each type's List itself and matches what it is answered.
	Engine search.Engine

	// Limits bounds a search; the zero value is the defaults.
	Limits SearchLimits
}

// SearchType is how one type is read, through the served stack.
type SearchType struct {
	// Global says its rows are in no tenant, and so are narrowed by none
	// before an engine is asked: the read back narrows them as it always
	// does.
	Global bool

	// List reads one page of the type's List, as the caller, with no filter,
	// after the cursor `after`: the rows, and the cursor of the next page, or
	// empty after the last. Nil for a type with no List.
	List func(ctx context.Context, after string) (rows []proto.Message, next string, err error)

	// ListRefs reads the rows `ids` names in one List, filtered by reference
	// to each -- at most [search.Name.ListFilters] of them -- as the caller.
	// A row the List does not answer is not one the caller may read. Nil
	// where the List cannot be filtered so.
	ListRefs func(ctx context.Context, ids []pdid.Id) ([]proto.Message, error)

	// Get reads row `id` by the type's Get, as the caller. Nil for a type
	// with no Get.
	Get func(ctx context.Context, id pdid.Id) (proto.Message, error)
}

// Option is something a [Server] is made with: see [NewWith].
type Option func(*Server) error

// WithSearch makes a [Server] answer `Search` with `x`. It is refused when
// `x` does not say how to read each type its table names, as that table says
// the type is read.
func WithSearch(x Searching) Option {
	return func(s *Server) error {
		if err := x.check(); err != nil {
			return err
		}
		x.Limits = x.Limits.orDefault()
		s.search = &x
		return nil
	}
}

func (x Searching) check() error {
	types := x.Names.Types()
	if len(types) == 0 {
		return errors.New("resource: a search with nothing to find: no entity declares one")
	}
	for _, typ := range types {
		n, _ := x.Names.Of(typ)
		t, ok := x.Types[typ]
		switch {
		case !ok:
			return fmt.Errorf("resource: search: %s is in the table and no way to read it is given", n.Entity)
		case (n.List != "") != (t.List != nil):
			return fmt.Errorf("resource: search: %s: its List is %q, and a List to read it by is given or not the other way", n.Entity, n.List)
		case n.ListByRef != (t.ListRefs != nil):
			return fmt.Errorf("resource: search: %s: the table says its List is filtered by reference: %v, and a way to read by reference is given or not the other way", n.Entity, n.ListByRef)
		case n.ListByRef && n.ListFilters < 1:
			return fmt.Errorf("resource: search: %s is read by reference and one List names no row", n.Entity)
		case (n.Get != "") != (t.Get != nil):
			return fmt.Errorf("resource: search: %s: its Get is %q, and a Get to read it by is given or not the other way", n.Entity, n.Get)
		case t.List == nil && t.Get == nil:
			return fmt.Errorf("resource: search: %s has no List and no Get, and a row found could not be read back", n.Entity)
		}
	}
	for typ := range x.Types {
		if _, ok := x.Names.Of(typ); !ok {
			return fmt.Errorf("resource: search: %q is read and is in no table", typ)
		}
	}
	return nil
}

// NewWith is [New] with options.
func NewWith(w *watch.Watch, project Project, messages []proto.Message, opts ...Option) (*Server, error) {
	s, err := New(w, project, messages...)
	if err != nil {
		return nil, err
	}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// asked is a request, checked against the table and folded: what both kinds
// of search work from.
type asked struct {
	text  string
	mode  search.Mode
	kinds []kind
	limit int

	// named says the request named its types, rather than asking for every
	// one: a type it named that cannot be searched is answered as that
	// type's List answers, where one of every type is left out and said.
	named bool
}

// kind is one type a request searches.
type kind struct {
	name   search.Name
	read   SearchType
	fields []int32
	maps   []int32
	keys   []string
}

// by is the method this type is read by, and so what the caller is held to:
// its List, or its Get where it has none.
func (k kind) by() string {
	if k.name.List != "" {
		return k.name.List
	}
	return k.name.Get
}

// match is how well the lines of `row`, as it was read, match `text` in `mode`
// in the fields the request names -- and of a map, the keys it names. The
// row's own lines, and not a document an engine was handed: what is matched
// is what the read answered this caller, so a value a layer cleared for them
// matches nothing.
func (k kind) match(row proto.Message, mode search.Mode, text string) (search.Degree, error) {
	lines, err := k.name.Lines(row)
	if err != nil {
		return search.Missed, status.Errorf(codes.Internal, "search: a row of %s is not the shape the search table says", k.name.Entity)
	}
	best := search.Missed
	for _, l := range lines {
		if !slices.Contains(k.fields, l.Field) {
			continue
		}
		if slices.Contains(k.maps, l.Field) && len(k.keys) > 0 && !slices.Contains(k.keys, l.Key) {
			continue
		}
		best = max(best, l.Match(mode, text))
	}
	return best, nil
}

func modeOf(m pdpb.SearchMatch) (search.Mode, bool) {
	switch m {
	case pdpb.SearchMatch_SEARCH_MATCH_UNSPECIFIED:
		return search.Unspecified, true
	case pdpb.SearchMatch_SEARCH_MATCH_EXACT:
		return search.Exact, true
	case pdpb.SearchMatch_SEARCH_MATCH_PREFIX:
		return search.Prefix, true
	case pdpb.SearchMatch_SEARCH_MATCH_CONTAINS:
		return search.Contains, true
	}
	return search.Unspecified, false
}

// parse checks `req` against the table and nothing else.
//
// Nothing here reads who is asking, and it is all done before anything that
// does: which types and fields a search finds is the schema's, which every
// caller can read, so a refusal here is the same for each of them and says
// nothing about any row. A type the caller may not search is not refused
// here; it is left out later, as one the caller could not have known of.
func (x *Searching) parse(req *pdpb.SearchRequest) (asked, error) {
	q := asked{}
	if len(req.GetQuery()) > MaxQuery {
		return q, status.Errorf(codes.InvalidArgument, "query: at most %d bytes", MaxQuery)
	}
	q.text = search.Fold(strings.TrimSpace(req.GetQuery()))
	if q.text == "" {
		return q, status.Error(codes.InvalidArgument, "query: nothing to search for")
	}
	mode, ok := modeOf(req.GetMatch())
	if !ok {
		return q, status.Errorf(codes.InvalidArgument, "match: %v is not a way a search matches", req.GetMatch())
	}
	q.mode = mode

	for _, v := range []struct {
		name string
		n    int
	}{{"types", len(req.GetTypes())}, {"fields", len(req.GetFields())}, {"label_keys", len(req.GetLabelKeys())}} {
		if v.n > MaxNames {
			return q, status.Errorf(codes.InvalidArgument, "%s: at most %d", v.name, MaxNames)
		}
	}

	names := []search.Name{}
	if ts := req.GetTypes(); len(ts) > 0 {
		q.named = true
		for i, v := range ts {
			n, ok := x.Names.Entity(v)
			if !ok {
				return q, status.Errorf(codes.InvalidArgument, "types[%d]: %q is no type a search finds; they are %s", i, v, x.entities())
			}
			if !slices.ContainsFunc(names, func(m search.Name) bool { return m.Type == n.Type }) {
				names = append(names, n)
			}
		}
	} else {
		for _, typ := range x.Names.Types() {
			n, _ := x.Names.Of(typ)
			names = append(names, n)
		}
	}

	fields := req.GetFields()
	for i, f := range fields {
		declared := false
		for _, n := range names {
			declared = declared || slices.ContainsFunc(n.Fields, func(v search.Field) bool { return v.Name == f })
		}
		if !declared {
			return q, status.Errorf(codes.InvalidArgument, "fields[%d]: %q is declared by none of the types searched", i, f)
		}
	}

	for _, n := range names {
		k := kind{name: n, read: x.Types[n.Type], keys: slices.Clone(req.GetLabelKeys())}
		for _, f := range n.Fields {
			if len(fields) > 0 && !slices.Contains(fields, f.Name) {
				continue
			}
			k.fields = append(k.fields, f.Number)
			if f.Map {
				k.maps = append(k.maps, f.Number)
			}
		}
		if len(k.fields) == 0 {
			// Asked about none of its fields: not searched, as a type the
			// request did not name is not.
			continue
		}
		q.kinds = append(q.kinds, k)
	}

	q.limit = int(req.GetLimit())
	switch {
	case q.limit == 0:
		q.limit = DefaultLimit
	case q.limit > MaxLimit:
		// As a List clamps a page: the most it gets however loudly it asks.
		q.limit = MaxLimit
	}
	return q, nil
}

func (x *Searching) entities() string {
	vs := []string{}
	for _, typ := range x.Names.Types() {
		n, _ := x.Names.Of(typ)
		vs = append(vs, n.Entity)
	}
	slices.Sort(vs)
	return strings.Join(vs, ", ")
}

// allow holds the caller to the method `k` is read by, as the resource
// stream holds a subscriber to a Get, and answers the context that read is
// made in -- whose scope is the one the policy gives that method, which is
// not necessarily the one it gives Search.
//
// A refusal leaves the type out, said nowhere, as the stream reads
// PermissionDenied as "send nothing": the caller may not read the type, and
// learns from the answer only what it would learn by calling its List. Except
// for a type the request named, which is answered with the refusal itself --
// what that List answers this caller -- rather than an empty answer to a
// question it did not ask.
//
// InvalidArgument is a refusal too: a List named a download is called by
// itself, with what it is for, and a search hands rows out for nothing.
func (x *Searching) allow(ctx context.Context, k kind, named bool) (context.Context, bool, error) {
	c, err := x.Guard.Allow(ctx, k.by())
	if err == nil {
		return c, true, nil
	}
	switch status.Code(err) {
	case codes.PermissionDenied, codes.Unauthenticated, codes.Unimplemented, codes.InvalidArgument:
		if named {
			return nil, false, err
		}
		return nil, false, nil
	}
	return nil, false, err
}

// unread is the reason a read of a type answered `err` is reported for, when
// it is one a search of every type leaves the type out for: what a List under
// relations answers when it cannot be narrowed. Zero for any other.
//
// Both depend on the caller and on nothing but what the caller may read:
// Unimplemented, that the relationship engine cannot list, the same for every
// caller; ResourceExhausted, that the caller may read more rows than a List is
// narrowed by.
func unread(err error) pdpb.SearchIncomplete_Reason {
	switch status.Code(err) {
	case codes.Unimplemented:
		return pdpb.SearchIncomplete_REASON_UNLISTABLE
	case codes.ResourceExhausted:
		return pdpb.SearchIncomplete_REASON_TOO_MANY
	}
	return pdpb.SearchIncomplete_REASON_UNSPECIFIED
}

func incomplete(k kind, why pdpb.SearchIncomplete_Reason) *pdpb.SearchIncomplete {
	return pdpb.SearchIncomplete_builder{Type: k.name.Entity, Reason: why}.Build()
}

// Search answers the rows of the types a request names -- every type that
// declares a search when it names none -- whose declared fields match its
// query, each as the caller's own read of that type answers it.
//
// The two ways it answers, with an engine and without, are on
// [Searching.naive] and [Searching.engine]; what they share is here. The
// request is checked against the schema first, the same for every caller.
func (s *Server) Search(ctx context.Context, req *pdpb.SearchRequest) (*pdpb.SearchResponse, error) {
	x := s.search
	if x == nil {
		return nil, status.Error(codes.Unimplemented, "search: this app declares no search, or this server was given none (pd.Search)")
	}
	q, err := x.parse(req)
	if err != nil {
		return nil, err
	}
	if x.Engine == nil {
		return x.naive(ctx, q)
	}
	return x.engine(ctx, q)
}

// found is one row a search matched.
type found struct {
	degree search.Degree
	row    proto.Message
}

func answer(rows []proto.Message, limit int, more bool, skipped []*pdpb.SearchIncomplete) (*pdpb.SearchResponse, error) {
	if len(rows) > limit {
		rows, more = rows[:limit], true
	}
	hits := make([]*pdpb.SearchHit, len(rows))
	for i, v := range rows {
		a, err := anypb.New(v)
		if err != nil {
			return nil, status.Error(codes.Internal, "search: a row found cannot be encoded")
		}
		hits[i] = pdpb.SearchHit_builder{Value: a}.Build()
	}
	return pdpb.SearchResponse_builder{Hits: hits, More: more, Incomplete: skipped}.Build(), nil
}

// naive is a search with no engine: each type's List, read as the caller with
// no filter, page by page, and each row it answers matched as it was answered.
//
// Nothing is narrowed here, because the List narrows: its wall, its relations,
// the app's own scope and its layers decide which rows it answers and what
// each holds, and a row it does not answer is never seen here. So nothing a
// caller cannot read is matched, and a field a layer cleared for this caller
// matches nothing even when the request names it.
//
// # What the cap tells
//
// A type is read to [SearchLimits.RowsPerType] rows, and every type together
// to [SearchLimits.RowsPerCall]; one read to its cap with rows left is
// answered REASON_UNFINISHED, never cut short silently. That tells the caller
// only about rows it may read: what is counted is the rows the List answered,
// and the List answers only those -- under relations it is narrowed to what
// the Lister answers before its query is built (`relation`, "Not at all"), so
// a page is full, and a cursor is given, of readable rows alone. A row behind
// the wall or one the relations refuse is never counted, so it can neither
// fill the cap nor be what was left past it.
//
// # Order
//
// Better matches first -- the whole of a value, then its start, then
// anywhere -- then the order of the types, then each List's own order.
// `more` is whether a match was left out by the limit. Matches among rows
// past a cap were not seen, and the type is reported instead.
func (x *Searching) naive(ctx context.Context, q asked) (*pdpb.SearchResponse, error) {
	skipped := []*pdpb.SearchIncomplete{}
	matched := [][]found{}
	left := x.Limits.RowsPerCall
	for _, k := range q.kinds {
		tctx, ok, err := x.allow(ctx, k, q.named)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if k.read.List == nil {
			// Its rows are read one at a time by key, and a search with no
			// engine has no keys to read.
			skipped = append(skipped, incomplete(k, pdpb.SearchIncomplete_REASON_NO_LIST))
			continue
		}

		of, read, finished, err := x.scan(tctx, k, q, min(x.Limits.RowsPerType, left))
		left -= read
		if err != nil {
			why := unread(err)
			if why == pdpb.SearchIncomplete_REASON_UNSPECIFIED || q.named {
				return nil, err
			}
			// What was matched of it before it failed is not answered: a
			// type is searched or reported, never half of each.
			skipped = append(skipped, incomplete(k, why))
			continue
		}
		if !finished {
			skipped = append(skipped, incomplete(k, pdpb.SearchIncomplete_REASON_UNFINISHED))
		}
		matched = append(matched, of)
	}

	all := []found{}
	for _, of := range matched {
		all = append(all, of...)
	}
	// Stable: of one degree, the types' order and then each List's stand.
	slices.SortStableFunc(all, func(a, b found) int { return int(b.degree) - int(a.degree) })
	rows := make([]proto.Message, len(all))
	for i, v := range all {
		rows[i] = v.row
	}
	return answer(rows, q.limit, false, skipped)
}

// scan reads `k`'s List up to `most` rows and answers what of them matched,
// how many were read, and whether that was every row there is.
func (x *Searching) scan(ctx context.Context, k kind, q asked, most int) (out []found, read int, finished bool, err error) {
	after := ""
	for {
		if read >= most {
			// The cap reached, and the last page said there was another.
			return out, read, false, nil
		}
		rows, next, err := k.read.List(ctx, after)
		if err != nil {
			return nil, read, false, err
		}
		for _, row := range rows {
			if read >= most {
				// Rows of this page left over.
				return out, read, false, nil
			}
			read++
			d, err := k.match(row, q.mode, q.text)
			if err != nil {
				return nil, read, false, err
			}
			if d > search.Missed {
				out = append(out, found{d, row})
			}
		}
		if next == "" {
			return out, read, true, nil
		}
		if next == after {
			// A cursor that leads back to its own page is a List that would
			// be read for ever, a page at a time, under the cap.
			return nil, read, false, status.Errorf(codes.Internal, "search: the List of %s answered the cursor it was asked with", k.name.Entity)
		}
		after = next
	}
}

// engine is a search an engine answers: narrowed before it is asked, and read
// back after.
//
// # Before
//
// Each type the caller may search is asked about with what the caller may
// read of it -- the tenants the wall would narrow its List to
// (`frame.Narrow`, in the context the policy gave that List), or every tenant
// for a type in none; and the rows the relations let it read
// ([Searching.Readable]), or every row where none decides. A type of which the
// caller may read no tenant, or no row, is not asked about at all.
//
// # After
//
// What the engine answers is a list of candidates, and nothing it says is
// shown. A candidate of a type not asked about, of an identifier no row of the
// type could have, of a row the readable rows do not hold, or one answered
// twice, is dropped before anything is read: an engine that lies cannot make
// a read happen on its behalf outside what it was asked. The rest are read
// back through the served stack, as the caller: by one List filtered by
// reference to each where the type has one, by a Get each otherwise. What is
// not read back is dropped, and what is read back is what is answered -- as
// that read answered it.
//
// For the three literal modes each row read back is matched again, as it was
// read, and dropped when it does not match: an index is a copy, and may be
// late; an engine's analyzer is not [search.Match]; and this is what makes
// EXACT, PREFIX and CONTAINS mean the same with any engine, or none. For the
// unspecified mode the engine's word stands.
//
// # More
//
// The engine is asked for one candidate more than the limit, and `more` is
// whether more rows than the limit survived the read back. The engine's own
// `more` is not used: it counts candidates, and a candidate dropped above may
// be a row the caller cannot read. So `more` is never true because of a row
// the caller cannot read. What it costs is that a candidate dropped -- a row
// an app's own scope hides, which no condition an engine is handed can say,
// or one the index has not caught up with -- takes a place among the ones
// asked for, and the answer can be shorter than the limit with `more` false
// while there were rows past it. See docs/guide/search.md for what a caller
// can and cannot learn from that.
func (x *Searching) engine(ctx context.Context, q asked) (*pdpb.SearchResponse, error) {
	skipped := []*pdpb.SearchIncomplete{}
	type asking struct {
		k        kind
		ctx      context.Context
		readable search.Set
	}
	by := map[string]*asking{}
	order := []string{}
	query := search.Query{Text: q.text, Mode: q.mode, Limit: q.limit + 1}
	for _, k := range q.kinds {
		tctx, ok, err := x.allow(ctx, k, q.named)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}

		tenants := search.Every()
		if !k.read.Global {
			vs, all, err := frame.Narrow(tctx)
			if err != nil {
				return nil, err
			}
			if !all {
				if len(vs) == 0 {
					continue
				}
				ids := make([]pdid.Id, len(vs))
				for i, v := range vs {
					ids[i] = pdid.Id(v)
				}
				tenants = search.Only(ids...)
			}
		}

		readable := search.Every()
		if x.Readable != nil {
			ids, all, err := x.Readable(tctx, k.by(), k.name.Entity)
			if err != nil {
				why := unread(err)
				if why == pdpb.SearchIncomplete_REASON_UNSPECIFIED || q.named {
					return nil, err
				}
				skipped = append(skipped, incomplete(k, why))
				continue
			}
			if !all {
				if len(ids) == 0 {
					continue
				}
				readable = search.Only(ids...)
			}
		}

		query.Kinds = append(query.Kinds, search.Kind{
			Type:     k.name.Type,
			Tenants:  tenants,
			Readable: readable,
			Fields:   slices.Clone(k.fields),
			Keys:     slices.Clone(k.keys),
		})
		by[k.name.Type] = &asking{k: k, ctx: tctx, readable: readable}
		order = append(order, k.name.Type)
	}
	if len(query.Kinds) == 0 {
		return answer(nil, q.limit, false, skipped)
	}

	cs, err := x.find(ctx, query)
	if err != nil {
		return nil, err
	}

	// Of what it answered, only as many as were asked for, and only those the
	// query could have let through.
	if len(cs) > query.Limit {
		cs = cs[:query.Limit]
	}
	type key struct {
		typ string
		id  pdid.Id
	}
	kept := []key{}
	seen := map[key]bool{}
	ids := map[string][]pdid.Id{}
	for _, c := range cs {
		a, ok := by[c.Type]
		k := key{c.Type, c.ID}
		if !ok || seen[k] || c.ID.Domain() != a.k.name.Domain || !a.readable.Has(c.ID) {
			continue
		}
		seen[k] = true
		kept = append(kept, k)
		ids[c.Type] = append(ids[c.Type], c.ID)
	}

	rows := map[key]proto.Message{}
	for _, typ := range order {
		a := by[typ]
		vs, err := a.k.readBack(a.ctx, ids[typ])
		if err != nil {
			return nil, err
		}
		for id, row := range vs {
			rows[key{typ, id}] = row
		}
	}

	out := []proto.Message{}
	for _, k := range kept {
		row, ok := rows[k]
		if !ok {
			continue
		}
		if q.mode != search.Unspecified {
			d, err := by[k.typ].k.match(row, q.mode, q.text)
			if err != nil {
				return nil, err
			}
			if d == search.Missed {
				continue
			}
		}
		out = append(out, row)
	}
	return answer(out, q.limit, false, skipped)
}

// readBack reads the rows `ids` names as the caller, by the type's List
// filtered by reference where it can be, a List a [search.Name.ListFilters]
// of them, and by its Get each otherwise. A row neither answers is not in
// what it answers: one the caller may not read, or one there is not.
//
// A Get that answers NotFound or PermissionDenied is such a row. Any other
// error fails the search: the read could not say, and a row it could not say
// about is not one to leave out silently.
func (k kind) readBack(ctx context.Context, ids []pdid.Id) (map[pdid.Id]proto.Message, error) {
	out := map[pdid.Id]proto.Message{}
	if len(ids) == 0 {
		return out, nil
	}
	if k.read.ListRefs != nil {
		for chunk := range slices.Chunk(ids, k.name.ListFilters) {
			rows, err := k.read.ListRefs(ctx, chunk)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if id, ok := keyOf(row); ok && slices.Contains(chunk, id) {
					out[id] = row
				}
			}
		}
		return out, nil
	}
	for _, id := range ids {
		row, err := k.read.Get(ctx, id)
		switch status.Code(err) {
		case codes.OK:
		case codes.NotFound, codes.PermissionDenied:
			continue
		default:
			return nil, err
		}
		if got, ok := keyOf(row); ok && got == id {
			out[id] = row
		}
	}
	return out, nil
}

// keyOf is a row's identifier, at the field every payday entity keeps it.
func keyOf(row proto.Message) (pdid.Id, bool) {
	if row == nil {
		return pdid.Nil, false
	}
	m := row.ProtoReflect()
	fd := m.Descriptor().Fields().ByNumber(protoreflect.FieldNumber(search.IDField))
	if fd == nil || fd.Kind() != protoreflect.BytesKind {
		return pdid.Nil, false
	}
	id, err := pdid.From(m.Get(fd).Bytes())
	return id, err == nil
}

// errEngine is what a search answers when its engine could not: Unavailable,
// in this package's words and never the engine's, which may hold the query.
var errEngine = status.Error(codes.Unavailable, "search: the search engine could not answer; search again")

// find asks the engine, under a deadline of its own beneath the call's, and
// answers its candidates. An error, its deadline passing, or a panic is
// [errEngine]: no row is answered from an engine that failed, and none from
// any other way of searching either -- a deployment that chose an engine did
// not choose a scan of its tables for when the engine is down.
//
// The engine runs on a goroutine of its own, so that one that does not heed
// its context is not waited on past the deadline; it is left to finish, and
// what it answers then is dropped.
func (x *Searching) find(ctx context.Context, q search.Query) ([]search.Candidate, error) {
	ectx, cancel := context.WithTimeout(ctx, x.Limits.EngineTimeout)
	defer cancel()

	type answered struct {
		cs  []search.Candidate
		err error
	}
	done := make(chan answered, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- answered{err: errors.New("search: the engine panicked")}
			}
		}()
		cs, _, err := x.Engine.Find(ectx, q)
		done <- answered{cs, err}
	}()

	var a answered
	select {
	case a = <-done:
	case <-ectx.Done():
		a.err = ectx.Err()
	}
	if a.err == nil {
		return a.cs, nil
	}
	if ctx.Err() != nil {
		// The caller went away or its own deadline passed: its answer, not
		// the engine's.
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	// The engine's words are not logged: an adapter may say the query in
	// them, and the query is said nowhere.
	why := "failed"
	if errors.Is(a.err, context.DeadlineExceeded) {
		why = "did not answer in time"
	}
	log.From(ctx).WarnContext(ctx, "search: the search engine "+why)
	return nil, errEngine
}
