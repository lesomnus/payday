package resource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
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

	// MaxFoldedQuery is the longest query, in bytes, once folded
	// ([search.Fold]). NFKC can make a text much longer than it was sent --
	// U+FDFA is three bytes and folds to eighteen letters -- so [MaxQuery]
	// alone bounds nothing an engine is asked. 1024 because an engine matches
	// a line literally by its first part, and payday's own (`searchopensearch`)
	// keeps 1024 UTF-16 units of it: a UTF-16 unit is at least one byte of
	// UTF-8, so a query within this bound is within that. Without it, a query
	// past what the engine matches literally would be refused by the engine, a
	// search Unavailable and a warning that the engine failed -- one any
	// caller could make at will, and an answer the search with no engine does
	// not give. Refused instead before anything is asked, with an engine or
	// without, so the two answer it alike.
	MaxFoldedQuery = 1024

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
	// deadline the call has -- every time it is asked in one search, together:
	// a search that waits longer than this for candidates has already failed
	// the person typing.
	DefaultEngineTimeout = 3 * time.Second

	// DefaultSlack is how many candidates past the limit and one an engine is
	// first asked for, so that a few dropped in the read back -- entries the
	// index has not caught up with, rows an app's layer hides whole -- are
	// made up for without asking it again: a second time is a second wait,
	// which a caller can time, and it happens when more than this many were
	// dropped. See [Searching.engine].
	DefaultSlack = 64

	// DefaultCandidates is the most candidates one search reads back, over
	// every time the engine is asked: what bounds the reads a search makes
	// on an engine's word, honest or not. Ten times the largest limit, so
	// that only a query whose candidates are nearly all dropped reaches it.
	DefaultCandidates = 1000

	// DefaultEngineCalls is how many calls to an engine one server waits on
	// at once. A call that does not heed its deadline is not waited on, and
	// is left running; this is what bounds how many are left so. A search
	// that finds them all taken is Unavailable at once.
	DefaultEngineCalls = 64
)

// SearchLimits are the bounds of a search with no engine, and of one with an
// engine. The zero value of each is its default; a test sets them to see a
// bound reached without writing a thousand rows.
type SearchLimits struct {
	RowsPerType   int
	RowsPerCall   int
	EngineTimeout time.Duration

	// Slack is [DefaultSlack], Candidates [DefaultCandidates] and EngineCalls
	// [DefaultEngineCalls].
	Slack       int
	Candidates  int
	EngineCalls int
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
	if l.Slack <= 0 {
		l.Slack = DefaultSlack
	}
	if l.Candidates <= 0 {
		l.Candidates = DefaultCandidates
	}
	if l.EngineCalls <= 0 {
		l.EngineCalls = DefaultEngineCalls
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
	// stream's is built, `config.ServerConfig.Guard`, told the public set
	// ([Guard.Public]); see "Who is searched for at all" on [Searching.allow].
	Guard Guard

	// Readable answers which rows of `entity` the caller may read, as a List
	// named `by` would be narrowed: `relation.Guard.Readable` of the relations
	// installed on the served stack's sink. Nil where none is installed, and
	// then every row is.
	Readable func(ctx context.Context, by string, entity string) (ids []pdid.Id, all bool, err error)

	// Engine is what candidates are asked of. Nil is a search with no engine,
	// which reads each type's List itself and matches what it is answered.
	// With one, a type [SearchType.Narrowed] says is narrowed for the caller
	// is still read so, and not asked of it.
	Engine search.Engine

	// Limits bounds a search; the zero value is the defaults.
	Limits SearchLimits

	// Log is where a search says that its engine failed, or that every call
	// to it this server allows is still waiting; nil is [slog.Default]. A
	// field, as `relation.Options.Log` is: a package `relation` reaches is
	// handed the logger it speaks to, and takes no way of reading one off a
	// request's context (`otx/log`) for two warnings about the engine.
	Log *slog.Logger

	// calls holds a place for each call to Engine not yet returned, at most
	// [SearchLimits.EngineCalls]; made by [WithSearch].
	calls chan struct{}
}

// SearchType is how one type is read, through the served stack.
type SearchType struct {
	// Global says its rows are in no tenant, and so are narrowed by none
	// before an engine is asked: the read back narrows them as it always
	// does.
	Global bool

	// List reads one page of the type's List, as the caller, with no filter
	// and every field selected -- so that each row is what the type's Get
	// answers the caller -- after the cursor `after`: the rows, and the cursor
	// of the next page, or empty after the last. Nil for a type with no List.
	List func(ctx context.Context, after string) (rows []proto.Message, next string, err error)

	// ListRefs reads the rows `ids` names in one List, filtered by reference
	// to each -- at most [search.Name.ListFilters] of them -- as the caller,
	// every field selected, as List. A row the List does not answer is not
	// one the caller may read. Nil where the List cannot be filtered so.
	ListRefs func(ctx context.Context, ids []pdid.Id) ([]proto.Message, error)

	// Get reads row `id` by the type's Get, as the caller. Nil for a type
	// with no Get.
	Get func(ctx context.Context, id pdid.Id) (proto.Message, error)

	// Narrowed answers whether the caller's reads of the type, in `ctx` -- the
	// context the policy gave its read, which its List or Get is called with,
	// before any layer of the app's -- are narrowed by anything but what an
	// engine's query says: the wall's tenants and the rows the relations let
	// it read. True for a type an app's own scope narrows for this caller,
	// and for one whose narrowing cannot be taken apart to tell. With an
	// engine, such a type is not asked of it, and is searched as with none,
	// by its List: see [Searching.engine]. Unused with no engine.
	//
	// So a scope that hides rows decides from the caller's frame, which is
	// what it is asked with here. One that narrows only when an app's layer
	// has put something into the context answers "nothing" here and hides at
	// the sink, under the layer: to a search with an engine it is a layer
	// hiding rows, whose rows are candidates, and the limit written for
	// layers on [Searching.engine] is its limit. What a layer adds to a
	// context on the way down is the app's, and nothing above the layer can
	// see it. Asking through the whole stack instead -- a witness carried in
	// the context, a scope on the sink reporting through it, and a probing
	// read of every type of every search -- was rejected: a read per type per
	// search, a relationship engine's Lister asked twice, and generated code
	// on every read path, to cover a scope written against what a scope is.
	//
	// The zero value, nil, is "cannot tell", and a [Searching] with an Engine
	// is refused where it is made when a type has none -- rather than read as
	// narrowed, which would be a deployment that named an engine scanning its
	// tables without a word, or as not narrowed, which is the hole this is
	// here to close.
	Narrowed func(ctx context.Context) (bool, error)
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
		if x.Log == nil {
			x.Log = slog.Default()
		}
		x.calls = make(chan struct{}, x.Limits.EngineCalls)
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
		case x.Engine != nil && t.Narrowed == nil:
			return fmt.Errorf("resource: search: %s: an engine is given and nothing says whether a caller's reads of the type are narrowed by more than an engine's query says (SearchType.Narrowed)", n.Entity)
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
	// The query against nothing but itself, as the bound above: a refusal
	// here is the same for every caller and tells nothing of any row. Here,
	// and not in an engine, so that a search with an engine and one with
	// none refuse it alike; see [MaxFoldedQuery].
	if len(q.text) > MaxFoldedQuery {
		return q, status.Errorf(codes.InvalidArgument, "query: at most %d bytes once folded", MaxFoldedQuery)
	}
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
//
// # Who is searched for at all
//
// The Guard decides each type for every caller, by the method it is read by,
// and that includes what `auth` decided of `Search` alone before there was a
// frame -- which, asked of `Search`, says nothing of a List: whether the
// method is served to a caller with no credential, and whether a delegation
// covers it. The Guard is told both as values -- the deployment's public set
// ([Guard.Public]), and what the verifier said the delegation covers
// ([frame.Frame.Covers]) -- and asks them of the type's List; by default
// neither names any, so by default:
//
//   - no frame: every type refused, Unauthenticated, unless the public set
//     names its List;
//   - a delegated frame ([frame.Frame.Delegated]): every type refused,
//     PermissionDenied, unless the delegation covers its List.
//
// The verifier itself is not asked again for each List: a proof that is
// spent once cannot be, and one that can would be asked several times for
// one call. A represented call that is not delegated is decided as it is on
// the way in: the person and the device each asked by the policy and the
// wall.
//
// One caller is refused every type here, before the Guard: a frame of an
// account calling as itself ([frame.Frame.AsAccount]). It is in no tenant and
// reads only what the layer serving its own method declared, which no layer
// does for Search. The reads after it are refused today anyway --
// `gate.Decide` by the frame's methods, the generated gate by
// `pd.AccountMethod`, which cannot name Search -- but as errors of a List,
// which fail a search whole, and by two rules that are not about search.
// Refused here, it is one answer, before anything is asked of an engine --
// PermissionDenied.
func (x *Searching) allow(ctx context.Context, k kind, named bool) (context.Context, bool, error) {
	if f, ok := frame.From(ctx); ok && f.AsAccount() {
		err := status.Error(codes.PermissionDenied, "search: an account calling as itself is in no tenant and reads only what its own method declares, and a search declares nothing")
		if named {
			return nil, false, err
		}
		return nil, false, nil
	}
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

// narrowing is what a search makes of an error from narrowing a type for the
// caller -- the wall's tenants, an app's scope, the relations' readable rows,
// or the List itself -- when it refuses: the type's refusal, as
// [Searching.allow] makes one of the Guard's, and not the search's failure.
// It is what a caller with no frame meets where the Guard let it read a type
// the wall narrows by tenant: the type's List answers it Unauthenticated, and
// so does a search naming the type, where one of every type leaves it out.
// An error that does not refuse is not this function's: it answers false.
func narrowing(err error, named bool) (refused bool, _ error) {
	switch status.Code(err) {
	case codes.PermissionDenied, codes.Unauthenticated:
		if named {
			return true, err
		}
		return true, nil
	}
	return false, nil
}

// unread is the reason a read of a type answered `err` is reported for, when
// it is one a search of every type leaves the type out for: what a List under
// relations answers when it cannot be narrowed. Zero for any other.
//
// Both depend on the caller and on nothing but what the caller may read:
// Unimplemented, that the relationship engine cannot list, the same for every
// caller; and [pderr.TooManyReadable], that the caller may read more rows than
// a List is narrowed by -- the reason and not its code, which a List of the
// app's own may answer for anything.
func unread(err error) pdpb.SearchIncomplete_Reason {
	switch {
	case status.Code(err) == codes.Unimplemented:
		return pdpb.SearchIncomplete_REASON_UNLISTABLE
	case pderr.ReasonOf(err) == pderr.TooManyReadable:
		return pdpb.SearchIncomplete_REASON_TOO_MANY
	}
	return pdpb.SearchIncomplete_REASON_UNSPECIFIED
}

func incomplete(k kind, why pdpb.SearchIncomplete_Reason) *pdpb.SearchIncomplete {
	return pdpb.SearchIncomplete_builder{Type: k.name.Entity, Reason: why}.Build()
}

// Search answers the rows of the types a request names -- every type that
// declares a search when it names none -- whose declared fields match its
// query, each only if the caller's own read of that type would answer it, and
// as that type's Get answers it the caller -- every field selected, which is
// what the generated reads ask a List for, so that a row is one shape
// whichever read found it.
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
	l := x.lists(q)
	for _, k := range q.kinds {
		tctx, ok, err := x.allow(ctx, k, q.named)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if err := l.search(tctx, k); err != nil {
			return nil, err
		}
	}
	return answer(l.rows(), q.limit, false, l.skipped)
}

// listing is the types a search reads by their Lists -- every type with no
// engine, and with one the types [SearchType.Narrowed] says it is not asked
// about -- and what was matched and said of them, in the order they were
// searched.
type listing struct {
	x       *Searching
	q       asked
	left    int
	matched []found
	skipped []*pdpb.SearchIncomplete
}

func (x *Searching) lists(q asked) *listing {
	return &listing{x: x, q: q, left: x.Limits.RowsPerCall, skipped: []*pdpb.SearchIncomplete{}}
}

// search reads `k` by its List in `ctx`, the context the policy gave it, to
// its cap and the call's, and keeps what matched -- or says why it could not.
// An error it answers fails the search.
func (l *listing) search(ctx context.Context, k kind) error {
	if k.read.List == nil {
		// Its rows are read one at a time by key, and a search that reads a
		// type by its List has no keys to read.
		l.skipped = append(l.skipped, incomplete(k, pdpb.SearchIncomplete_REASON_NO_LIST))
		return nil
	}

	of, read, finished, err := l.x.scan(ctx, k, l.q, min(l.x.Limits.RowsPerType, l.left))
	l.left -= read
	if err != nil {
		return l.failed(k, err)
	}
	if !finished {
		l.skipped = append(l.skipped, incomplete(k, pdpb.SearchIncomplete_REASON_UNFINISHED))
	}
	// What was matched of a type that failed is not answered: a type is
	// searched or reported, never half of each.
	l.matched = append(l.matched, of...)
	return nil
}

// failed is what a read of `k` that answered `err` comes to: the type's
// refusal for an error that refuses ([narrowing]); the type said, for the two
// errors a search of every type says; and the error otherwise.
func (l *listing) failed(k kind, err error) error {
	if refused, err := narrowing(err, l.q.named); refused {
		return err
	}
	why := unread(err)
	if why == pdpb.SearchIncomplete_REASON_UNSPECIFIED || l.q.named {
		return err
	}
	l.skipped = append(l.skipped, incomplete(k, why))
	return nil
}

// rows is every row matched, better first.
func (l *listing) rows() []proto.Message {
	all := slices.Clone(l.matched)
	// Stable: of one degree, the types' order and then each List's stand.
	slices.SortStableFunc(all, func(a, b found) int { return int(b.degree) - int(a.degree) })
	rows := make([]proto.Message, len(all))
	for i, v := range all {
		rows[i] = v.row
	}
	return rows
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
// # Which types are asked of it
//
// An engine is asked about a type only when everything that narrows this
// caller's reads of it is in the query: the tenants the wall narrows them to,
// and the rows the relations let it read. A type whose reads are narrowed for
// this caller by anything else -- an app's own `bare.Scope`, a set's
// (`pd.Grouped`), a scope that cannot be taken apart to tell
// ([SearchType.Narrowed]) -- is searched as with no engine, by its List read as
// the caller under the same caps, and nothing of it is asked of the engine. So
// no row such a scope hides is ever a candidate -- a scope that decides from
// the caller's frame, that is. One that narrows only on a layer's word is
// asked before the layer, answers that it narrows nothing, and hides what it
// hides as a layer does: below.
//
// The rejected way, the one before, asked about every type and dropped what
// the read back did not answer, asking past the drops up to a cap. It held
// only while the caller could not make candidates to drop: rows of its own
// that the scope hides from it, or rows it has just erased while the index is
// a moment behind. With enough of those -- a cap's worth, or a slack's, whose
// second round shows as time -- whether one more hidden row matched a guess
// was in the answer, and any answer made from a bounded prefix of candidates
// depends on how many of them were dropped. A condition that could say the
// scope would put the type back with the engine; the query can say tenants
// and readable rows and nothing else, and a document does not carry a set.
//
// # Before
//
// Each type asked about is asked with what the caller may read of it -- the
// tenants the wall would narrow its List to (`frame.Narrow`, in the context
// the policy gave that List), or every tenant for a type in none; and the rows
// the relations let it read ([Searching.Readable]), or every row where none
// decides. A type of which the caller may read no tenant, or no row, is not
// asked about at all.
//
// # After
//
// What the engine answers is a list of candidates, and nothing it says is
// shown. A candidate of a type not asked about, of an identifier no row of the
// type could have, of a row the readable rows do not hold, one answered
// twice, or one past as many as were asked for, is dropped before anything is
// read. The rest are read back through the served stack, as the caller: by
// one List filtered by reference to each where the type has one, by a Get
// each otherwise. What is not read back is dropped, and what is read back is
// what is answered -- the row as that type's Get answers the caller, every
// field selected.
//
// One read a lying engine can still make happen outside its query: a
// candidate of another tenant. A candidate is a type and an identifier, and
// which tenant its row is in is not known until it is read, so it is read --
// through the wall, which answers nothing of it -- and dropped as a row not
// read back. Reading each candidate's tenant first would be a read of its own
// on the engine's word, and through no wall.
//
// For the three literal modes each row read back is matched again, as it was
// read, and dropped when it does not match: an index is a copy, and may be
// late; an engine's analyzer is not [search.Match]; and this is what makes
// EXACT, PREFIX and CONTAINS mean the same with any engine, or none. For the
// unspecified mode the engine's word stands.
//
// # What the read back can still drop
//
// With the types an app's scope narrows kept from the engine, an honest
// engine answers no candidate the conditions exclude, and the read back drops
// two kinds: an entry the index has not caught up with -- a row the caller can
// read, or could a moment ago -- and a row an app's layer hides whole, which
// nothing can know of before it is read. The answer is the first `limit`
// candidates that survive, in the engine's order, and `more` is whether
// another survived, so a few dropped do not change it: the engine is asked for
// the limit, one, and [SearchLimits.Slack] more; when fewer than the limit and
// one survive and it answered as many as it was asked for, it is asked again
// -- from the top, since the contract has no cursor -- for four times as many,
// up to [SearchLimits.Candidates], and only what was not read already is read.
//
// That bounds what is read; it does not make the answer independent of what
// was dropped. A second round happens when more than the slack were dropped,
// and a caller can time it; at the cap, below, the answer is short with `more`
// true. So a caller who can make droppable candidates of its own -- rows it
// erases while the index is behind -- learns from either how many were
// dropped, which for a stale entry is a row it could read; and of a row a
// layer hides whole, whether it matches a guess. An app that hides whole rows
// from some readers does it with relations or a scope, not in a layer.
//
// Whether the engine may have more is read from how many it answered -- as
// many as it was asked for -- and not from its `more`, which a search would
// then have to trust and gains nothing by. An engine is not trusted with
// either: one that answers more than it was asked has the rest cut, and one
// that answers fewer is taken to have no more. A lie about it can make an
// answer wrong -- short, or `more` false with rows left -- but cannot make it
// tell of a row the caller cannot read, which is never read past the
// conditions, nor make a search read or ask past the cap.
//
// # At the cap
//
// When the cap is reached and the engine still answered as many as it was
// asked for, with fewer than the limit and one surviving, the search did not
// see everything: `more` is true, "there may be more", and never false. It is
// not said in `incomplete`, which is about a type, and this is about the whole
// search.
//
// # A search of both
//
// The answer of a search some of whose types went to the engine and some were
// read by their Lists is the engine's survivors first, in its order, then the
// rows the Lists matched, better first as with no engine; `limit` is of the
// whole, and `more` is whether anything was left out by it, from either part.
// It is the same for the same rows every time. What it costs: a type read by
// its List is pushed past the limit by the engine's hits, however well it
// matched; a search naming that type alone finds it. Interleaving by degree
// was rejected: the engine's order is its ranking, which a degree is not.
func (x *Searching) engine(ctx context.Context, q asked) (*pdpb.SearchResponse, error) {
	l := x.lists(q)
	by := map[string]*asking{}
	order := []string{}
	query := search.Query{Text: q.text, Mode: q.mode}
	for _, k := range q.kinds {
		tctx, ok, err := x.allow(ctx, k, q.named)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}

		narrowed, err := k.read.Narrowed(tctx)
		if err != nil {
			if err := l.failed(k, err); err != nil {
				return nil, err
			}
			continue
		}
		if narrowed {
			if err := l.search(tctx, k); err != nil {
				return nil, err
			}
			continue
		}

		tenants := search.Every()
		if !k.read.Global {
			vs, all, err := frame.Narrow(tctx)
			if err != nil {
				if err := l.failed(k, err); err != nil {
					return nil, err
				}
				continue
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
				if err := l.failed(k, err); err != nil {
					return nil, err
				}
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

	rows, more := []proto.Message{}, false
	if len(query.Kinds) > 0 {
		var err error
		if rows, more, err = x.candidates(ctx, q, query, by, order); err != nil {
			return nil, err
		}
	}
	return answer(append(rows, l.rows()...), q.limit, more, l.skipped)
}

// asking is a type asked of an engine: the context its reads are made in, and
// the rows the relations let it read, which a candidate is held to.
type asking struct {
	k        kind
	ctx      context.Context
	readable search.Set
}

// candidates asks the engine `query` and reads back what it answers, as
// [Searching.engine] says: the rows that survived, in its order -- the limit
// and one when there were that many -- and whether there may be more.
func (x *Searching) candidates(ctx context.Context, q asked, query search.Query, by map[string]*asking, order []string) ([]proto.Message, bool, error) {
	want := q.limit + 1
	most := max(x.Limits.Candidates, want)
	ask := min(want+x.Limits.Slack, most)
	until := time.Now().Add(x.Limits.EngineTimeout)

	type key struct {
		typ string
		id  pdid.Id
	}
	// read is every candidate read back so far: the row as read, or nil for
	// one dropped. Asked again, the engine answers what it answered before
	// first, and none of it is read twice.
	read := map[key]proto.Message{}
	for {
		query.Limit = ask
		cs, err := x.find(ctx, until, query)
		if err != nil {
			return nil, false, err
		}
		full := len(cs) >= ask
		if len(cs) > ask {
			cs = cs[:ask]
		}

		// Only those the query could have let through, and of those no more
		// than the cap, over every time it was asked.
		capped := false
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
			if _, done := read[k]; !done {
				if len(read) >= most {
					capped = true
					break
				}
				read[k] = nil
				ids[c.Type] = append(ids[c.Type], c.ID)
			}
			kept = append(kept, k)
		}

		for _, typ := range order {
			a := by[typ]
			vs, err := a.k.readBack(a.ctx, ids[typ])
			if err != nil {
				return nil, false, err
			}
			for _, id := range ids[typ] {
				row, ok := vs[id]
				if !ok {
					continue
				}
				if q.mode != search.Unspecified {
					d, err := a.k.match(row, q.mode, q.text)
					if err != nil {
						return nil, false, err
					}
					if d == search.Missed {
						continue
					}
				}
				read[key{typ, id}] = row
			}
		}

		out := []proto.Message{}
		for _, k := range kept {
			if row := read[k]; row != nil {
				out = append(out, row)
			}
		}
		switch {
		case len(out) >= want:
			return out, true, nil
		case !full && !capped:
			return out, false, nil
		case capped || ask >= most:
			// At the cap: see "At the cap" on [Searching.engine].
			return out, true, nil
		}
		ask = min(ask*4, most)
	}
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

// errBusy is what a search answers when the engine has as many calls waited
// on as the server allows: Unavailable, as an engine that could not answer.
var errBusy = status.Error(codes.Unavailable, "search: the search engine is busy; search again")

// find asks the engine, under the search's deadline for it, `until`, beneath
// the call's, and answers its candidates. An error, the deadline passing, or
// a panic is [errEngine]: no row is answered from an engine that failed, and
// none from any other way of searching either -- a deployment that chose an
// engine did not choose a scan of its tables for when the engine is down.
//
// The engine runs on a goroutine of its own, so that one that does not heed
// its context is not waited on past the deadline; it is left to finish, and
// what it answers then is dropped. What it holds until then is one of the
// server's [SearchLimits.EngineCalls] places, and a search that finds none
// free is [errBusy] at once, without asking: an engine that hangs leaves that
// many goroutines and no more, rather than one for every search made while it
// hangs. Waiting for a place instead would be the same pile, of searches.
func (x *Searching) find(ctx context.Context, until time.Time, q search.Query) ([]search.Candidate, error) {
	select {
	case x.calls <- struct{}{}:
	default:
		x.Log.WarnContext(ctx, "search: every call to the search engine this server allows is still waiting")
		return nil, errBusy
	}

	ectx, cancel := context.WithDeadline(ctx, until)
	defer cancel()

	type answered struct {
		cs  []search.Candidate
		err error
	}
	done := make(chan answered, 1)
	go func() {
		defer func() { <-x.calls }()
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
	x.Log.WarnContext(ctx, "search: the search engine "+why)
	return nil, errEngine
}
