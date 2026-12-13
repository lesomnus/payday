package cmd_test

import (
	"context"
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// ResourceService.Search through this app's own stack (payday#378): what is
// found, and above all what is not. Most checks run on both paths -- no engine,
// which reads each type's List itself, and pdtest's engine, handed each row's
// document as `pd.SearchDoc` makes it -- because the rule is one rule: a row
// leaves only if the caller's own read of that type would answer it, and as
// that read answers it.

// searched is an app with rows to search, served through a stack of the test's
// choosing.
type searched struct {
	*built
	ctx   context.Context
	other pdid.Id

	// stack is what a search reads through; rels the relationship engine on
	// its sink, when there is one.
	stack app.Server
	rels  *pdtest.Engine

	// rows is every row of a type that declares a search, as stored.
	rows []proto.Message
}

func newSearched(t *testing.T) *searched {
	t.Helper()
	b, ctx := build(t)
	return newSearchedOn(t, b, ctx)
}

// newSearchedOn is [newSearched] on an app a test built itself.
func newSearchedOn(t *testing.T, b *built, ctx context.Context) *searched {
	t.Helper()
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	w := &searched{built: b, ctx: ctx, other: idOf(t, other.GetId())}
	w.stack = w.stackOf(t, nil)
	return w
}

// stackOf is the walled stack `cmd.Build` assembles, with `g` on its sink when
// it is not nil and `layers` between the app's own and the gate.
func (w *searched) stackOf(t *testing.T, g *relation.Guard, layers ...app.Builder) app.Server {
	t.Helper()
	x := require.New(t)
	sink, err := pd.NewSink(w.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(bare.Recorders{pd.Recorder(w.Contents), pd.AccessRecorder()}), bare.WithScope(pd.Wall()))
	x.NoError(err)
	sink = sink.WithWatch(w.Watch)
	if g != nil {
		sink = sink.WithRelations(g)
	}
	bs := append([]app.Builder{core.Build(w.Drv, w.Contents), pd.AuditBuild(), pd.SecretBuild()}, layers...)
	stack, err := app.Build(sink, append(bs, gateBuild())...)
	x.NoError(err)
	return stack
}

// guarded installs a relationship engine on the stack, which knows of every
// row there is so that it can list the ones it allows.
func (w *searched) guarded(t *testing.T, layers ...app.Builder) *pdtest.Engine {
	t.Helper()
	w.rels = pdtest.NewEngine(t)
	g, err := pd.NewRelations(w.rels, relation.Options{Entities: []string{"*.*"}})
	require.NoError(t, err)
	w.stack = w.stackOf(t, g, layers...)
	for _, v := range w.rows {
		w.rels.Exist(rowKey(t, v))
	}
	return w.rels
}

// server is ResourceService made of `stack` as `cmd.Server.Resources` makes
// it, with `e` its engine when it is not nil.
func (w *searched) server(t *testing.T, stack app.Server, e *pdtest.SearchEngine, p gate.Policy, l resource.SearchLimits) *resource.Server {
	t.Helper()
	return w.serverWith(t, stack, e, cmd0.Server.Guard(p), l)
}

// serverWith is [searched.server] held to `guard`.
func (w *searched) serverWith(t *testing.T, stack app.Server, e *pdtest.SearchEngine, guard resource.Guard, l resource.SearchLimits) *resource.Server {
	t.Helper()
	x := require.New(t)
	var engine search.Engine
	if e != nil {
		engine = e
	}
	s, err := pd.Search(stack, guard, engine)
	x.NoError(err)
	s.Limits = l
	walled, ok := app.Find[pd.Sink](stack)
	x.True(ok)
	srv, err := pd.Resources(w.Watch, walled.ResourceProjector(guard), resource.WithSearch(s))
	x.NoError(err)
	return srv
}

// keep keeps the row a write answers, as it is stored:
//
//	w.keep(t)(w.Ungated.Thing().Add(ctx, req))
func (w *searched) keep(t *testing.T) func(v proto.Message, err error) pdid.Id {
	return func(v proto.Message, err error) pdid.Id {
		t.Helper()
		require.NoError(t, err)
		id := rowKey(t, v)
		w.rows = append(w.rows, w.stored(t, v))
		if w.rels != nil {
			w.rels.Exist(id)
		}
		return id
	}
}

// stored is `v` read again through the server with no wall.
func (w *searched) stored(t *testing.T, v proto.Message) proto.Message {
	t.Helper()
	ref := rowKey(t, v).Bytes()
	var out proto.Message
	var err error
	switch v.(type) {
	case *app.Robot:
		out, err = w.Ungated.Robot().Get(w.ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: ref}.Build()}.Build())
	case *app.Tenant:
		out, err = w.Ungated.Tenant().Get(w.ctx, app.TenantGetRequest_builder{Ref: app.TenantRef_builder{Id: ref}.Build()}.Build())
	case *app.Thing:
		out, err = w.Ungated.Thing().Get(w.ctx, app.ThingGetRequest_builder{Ref: app.ThingRef_builder{Id: ref}.Build()}.Build())
	case *app.Joint:
		out, err = w.Ungated.Joint().Get(w.ctx, app.JointGetRequest_builder{Ref: app.JointRef_builder{Id: ref}.Build()}.Build())
	case *app.Machine:
		out, err = w.Ungated.Machine().Get(w.ctx, app.MachineGetRequest_builder{Ref: app.MachineRef_builder{Id: ref}.Build()}.Build())
	case *app.Reading:
		out, err = w.Ungated.Reading().Get(w.ctx, app.ReadingGetRequest_builder{Ref: app.ReadingRef_builder{Id: ref}.Build()}.Build())
	default:
		t.Fatalf("no search of %T", v)
	}
	require.NoError(t, err)
	return out
}

// robotAt and tenantAt are a row as stored, whose version a Patch names.
func (w *searched) robotAt(t *testing.T, id pdid.Id) *app.Robot {
	return w.stored(t, app.Robot_builder{Id: id.Bytes()}.Build()).(*app.Robot)
}

func (w *searched) tenantAt(t *testing.T, id pdid.Id) *app.Tenant {
	return w.stored(t, app.Tenant_builder{Id: id.Bytes()}.Build()).(*app.Tenant)
}

func (w *searched) robot(t *testing.T, tenant pdid.Id, alias, keeper string) pdid.Id {
	t.Helper()
	return w.keep(t)(w.Ungated.Robot().Add(w.ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias, Keeper: keeper,
	}.Build()))
}

func (w *searched) thing(t *testing.T, alias string) pdid.Id {
	t.Helper()
	return w.keep(t)(w.Ungated.Thing().Add(w.ctx, app.ThingAddRequest_builder{Alias: alias}.Build()))
}

// tenants keeps the two tenants as they are now, after a test wrote to them.
func (w *searched) tenants(t *testing.T) {
	t.Helper()
	for _, id := range []pdid.Id{w.Tenant, w.other} {
		w.rows = slices.DeleteFunc(w.rows, func(v proto.Message) bool { return rowKey(t, v) == id })
		v, err := w.Ungated.Tenant().Get(w.ctx, app.TenantGetRequest_builder{Ref: app.TenantRef_builder{Id: id.Bytes()}.Build()}.Build())
		w.keep(t)(v, err)
	}
}

// engine is pdtest's engine holding the document of every row kept, made as
// `pd.SearchDoc` makes it of the row as stored.
func (w *searched) engine(t *testing.T) *pdtest.SearchEngine {
	t.Helper()
	e := pdtest.NewSearchEngine(t)
	w.index(t, e)
	return e
}

func (w *searched) index(t *testing.T, e *pdtest.SearchEngine) {
	t.Helper()
	w.indexOf(t, e, w.rows)
}

// indexOf writes the document of each of `rows` to `e`: an index as it was
// when those were the rows, which [searched.erase] may have taken some of
// since.
func (w *searched) indexOf(t *testing.T, e *pdtest.SearchEngine, rows []proto.Message) {
	t.Helper()
	b, err := bare.NewServer(w.Ent)
	require.NoError(t, err)
	ops := []search.Op{}
	for _, v := range rows {
		d, err := pd.SearchDoc(w.ctx, b, v)
		require.NoError(t, err)
		ops = append(ops, search.Put(d))
	}
	require.NoError(t, e.Write(w.ctx, ops))
}

// paths runs `f` with no engine, and with one indexed now.
func (w *searched) paths(t *testing.T, f func(t *testing.T, e *pdtest.SearchEngine)) {
	t.Run("no engine", func(t *testing.T) { f(t, nil) })
	t.Run("engine", func(t *testing.T) { f(t, w.engine(t)) })
}

func rowKey(t *testing.T, v proto.Message) pdid.Id {
	t.Helper()
	m := v.ProtoReflect()
	return idOf(t, m.Get(m.Descriptor().Fields().ByNumber(1)).Bytes())
}

// hits is each row a search answered.
func hits(t *testing.T, res *pdpb.SearchResponse) []proto.Message {
	t.Helper()
	out := []proto.Message{}
	for _, h := range res.GetHits() {
		v, err := h.GetValue().UnmarshalNew()
		require.NoError(t, err)
		out = append(out, v)
	}
	return out
}

// foundNames is the alias of each row a search answered, or for a row with none its
// identifier.
func foundNames(t *testing.T, res *pdpb.SearchResponse) []string {
	t.Helper()
	out := []string{}
	for _, v := range hits(t, res) {
		m := v.ProtoReflect()
		if fd := m.Descriptor().Fields().ByName("alias"); fd != nil {
			out = append(out, m.Get(fd).String())
			continue
		}
		out = append(out, rowKey(t, v).String())
	}
	return out
}

func searchFor(query string, f ...func(*pdpb.SearchRequest_builder)) *pdpb.SearchRequest {
	b := pdpb.SearchRequest_builder{Query: query}
	for _, v := range f {
		v(&b)
	}
	return b.Build()
}

func ofTypes(vs ...string) func(*pdpb.SearchRequest_builder) {
	return func(b *pdpb.SearchRequest_builder) { b.Types = vs }
}

func inFields(vs ...string) func(*pdpb.SearchRequest_builder) {
	return func(b *pdpb.SearchRequest_builder) { b.Fields = vs }
}

func limited(n uint32) func(*pdpb.SearchRequest_builder) {
	return func(b *pdpb.SearchRequest_builder) { b.Limit = n }
}

func matching(m pdpb.SearchMatch) func(*pdpb.SearchRequest_builder) {
	return func(b *pdpb.SearchRequest_builder) { b.Match = m }
}

// refusing is a policy that refuses the methods in it, and gives every caller
// its own tenant, as no policy does.
type refusing map[string]bool

func (p refusing) May(_ context.Context, c gate.Call) error {
	if p[c.Action] {
		return status.Errorf(codes.PermissionDenied, "%s is not for this caller", c.Action)
	}
	return nil
}

func (refusing) Where(_ context.Context, c gate.Call) (frame.Tenants, error) {
	if c.Tenant.IsZero() {
		return frame.Only(), nil
	}
	return frame.Only(c.Tenant), nil
}

// TestSearchFindsWhatAPersonTypes: with no engine, a fragment finds rows of
// two types at once; typed in full-width, a name stored in half-width; typed
// composed (NFC), Hangul a Mac stored decomposed (NFD); two Hangul letters in
// the middle of a word; a label's value under the key named and not under
// another; and a row by the first 8 and the last 8 hex digits of its
// identifier. The engine path is held to the same answers.
func TestSearchFindsWhatAPersonTypes(t *testing.T) {
	w := newSearched(t)
	x := require.New(t)
	_, err := w.Ungated.Tenant().Patch(w.ctx, app.TenantPatchRequest_builder{
		Ref:         app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(),
		DateUpdated: w.tenantAt(t, w.Tenant).GetDateUpdated(),
		Name:        z.Ptr(norm.NFD.String("회의실")),
		Desc:        z.Ptr("회의실의자"),
		Labels:      map[string]string{"cad/file": "Cover.STEP", "note": "housing"},
	}.Build())
	x.NoError(err)
	w.tenants(t)
	w.robot(t, w.Tenant, "acme-arm", "")
	w.robot(t, w.Tenant, "ARM-01", "")
	bolt := w.thing(t, "bolt")
	w.thing(t, "nut")

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		ask := func(r *pdpb.SearchRequest) []string {
			res, err := srv.Search(w.as(w.ctx), r)
			require.NoError(t, err)
			return foundNames(t, res)
		}
		x := require.New(t)
		x.Equal([]string{"acme", "acme-arm"}, ask(searchFor("Acme")), "the tenant equal, then the robot by prefix: two types")
		x.Equal([]string{"arm-01"}, ask(searchFor("ａｒｍ－０", matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX))), "full-width")
		x.Equal([]string{"acme"}, ask(searchFor(norm.NFC.String("회의실"), inFields("name"))), "NFC finds NFD")
		x.Equal([]string{"acme"}, ask(searchFor("의자")), "two Hangul letters")

		labels := func(keys ...string) func(*pdpb.SearchRequest_builder) {
			return func(b *pdpb.SearchRequest_builder) { b.Fields = []string{"labels"}; b.LabelKeys = keys }
		}
		x.Equal([]string{"acme"}, ask(searchFor("housing", labels())))
		x.Equal([]string{"acme"}, ask(searchFor("housing", labels("note"))))
		x.Empty(ask(searchFor("housing", labels("cad/file"))), "a value under another key")

		hex := search.ID(bolt)
		for _, q := range []string{hex[:8], hex[len(hex)-8:], strings.ToUpper(hex[len(hex)-8:]), bolt.String()} {
			x.Contains(ask(searchFor(q, ofTypes("shared.Thing"), inFields("id"))), "bolt", q)
		}
		x.Equal([]string{"bolt"}, ask(searchFor(hex[len(hex)-8:], ofTypes("shared.Thing"), inFields("id"))), "the last digits name one row")
	})
}

// TestSearchForANumberFindsNoRowByItsIdentifier is payday#391: rows whose
// identifiers hold `0057` -- at their start, inside them, across a byte --
// and one whose alias holds it. A person typing the digits of a number finds
// the alias alone, with no engine and with one, with no mode and CONTAINS,
// whether or not the request names `id`; eight digits of an identifier still
// find its row. An identifier's digits are not random -- its first eight are
// the same in every row made in one minute -- so the rows here are made with
// the digits where a test can count on them, through the key a request may
// name.
func TestSearchForANumberFindsNoRowByItsIdentifier(t *testing.T) {
	w := newSearched(t)
	thingAt := func(id pdid.Id, alias string) pdid.Id {
		t.Helper()
		return w.keep(t)(w.Ungated.Thing().Add(w.ctx, app.ThingAddRequest_builder{Id: id.Bytes(), Alias: alias}.Build()))
	}
	holding := func(at int) pdid.Id {
		t.Helper()
		h := []byte(search.ID(pdid.New(pd.Domains["shared.Thing"])))
		copy(h[at:], "0057")
		var id pdid.Id
		_, err := hex.Decode(id[:], h)
		require.NoError(t, err)
		return id
	}
	start := thingAt(holding(0), "crane-a")
	inside := thingAt(holding(24), "crane-b")
	thingAt(holding(21), "crane-c")
	motor := pdid.New(pd.Domains["shared.Thing"])
	for strings.Contains(search.ID(motor), "0057") {
		motor = pdid.New(pd.Domains["shared.Thing"])
	}
	thingAt(motor, "motor-0057")
	w.tenants(t)

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		ask := func(r *pdpb.SearchRequest) []string {
			t.Helper()
			res, err := srv.Search(w.as(w.ctx), r)
			require.NoError(t, err)
			return foundNames(t, res)
		}
		x := require.New(t)
		for _, m := range []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_UNSPECIFIED, pdpb.SearchMatch_SEARCH_MATCH_CONTAINS} {
			x.Equal([]string{"motor-0057"}, ask(searchFor("0057", matching(m))), "%s: every type, every field", m)
			x.Equal([]string{"motor-0057"}, ask(searchFor("0057", matching(m), ofTypes("shared.Thing"))), "%s", m)
			x.Empty(ask(searchFor("0057", matching(m), ofTypes("shared.Thing"), inFields("id"))), "%s: the identifier named alone", m)
			x.Empty(ask(searchFor(search.ID(inside)[22:29], matching(m), inFields("id"))), "%s: seven digits", m)

			x.Equal([]string{"crane-b"}, ask(searchFor(search.ID(inside)[22:30], matching(m))), "%s: eight digits", m)
			x.Equal([]string{"crane-b"}, ask(searchFor(search.ID(inside)[22:26]+"-"+search.ID(inside)[26:30], matching(m), inFields("id"))), "%s", m)
			x.Equal([]string{"crane-a"}, ask(searchFor(start.String()[:8], matching(m), ofTypes("shared.Thing"))), "%s: the first eight", m)
		}
	})
}

// TestSearchSaysWhatItDidNotRead: with no engine, a type read to its cap with
// rows left is reported, and so is a type with no List; neither is cut short
// silently. With an engine the type with no List is searched, and read back
// by its Get.
func TestSearchSaysWhatItDidNotRead(t *testing.T) {
	w := newSearched(t)
	x := require.New(t)
	for _, v := range []string{"arm-1", "arm-2", "arm-3"} {
		w.robot(t, w.Tenant, v, "")
	}
	r, err := w.Ungated.Robot().Get(w.ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: rowKey(t, w.rows[0]).Bytes()}.Build()}.Build())
	x.NoError(err)
	w.keep(t)(w.Ungated.Joint().Add(w.ctx, app.JointAddRequest_builder{Robot: r.Ref(), Alias: "arm-joint"}.Build()))

	res, err := w.server(t, w.stack, nil, nil, resource.SearchLimits{RowsPerType: 2}).Search(w.as(w.ctx), searchFor("arm"))
	x.NoError(err)
	x.Len(res.GetHits(), 2)
	x.Equal(map[string]pdpb.SearchIncomplete_Reason{
		"app.Robot": pdpb.SearchIncomplete_REASON_UNFINISHED,
		"app.Joint": pdpb.SearchIncomplete_REASON_NO_LIST, "app.Machine": pdpb.SearchIncomplete_REASON_NO_LIST, "app.Reading": pdpb.SearchIncomplete_REASON_NO_LIST,
	}, reasons(res))

	res, err = w.server(t, w.stack, w.engine(t), nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("arm"))
	x.NoError(err)
	x.ElementsMatch([]string{"arm-1", "arm-2", "arm-3", "arm-joint"}, foundNames(t, res))
	x.Empty(res.GetIncomplete())
}

func reasons(res *pdpb.SearchResponse) map[string]pdpb.SearchIncomplete_Reason {
	out := map[string]pdpb.SearchIncomplete_Reason{}
	for _, v := range res.GetIncomplete() {
		out[v.GetType()] = v.GetReason()
	}
	return out
}

// TestSearchAnswersNoRowItsReadWouldNot: on both paths, never answered -- a
// row of a tenant the caller does not see; a row the relationship engine
// refuses the caller a read of; any row of a type whose List the caller's
// policy refuses; a row erased (and still in the engine's index).
func TestSearchAnswersNoRowItsReadWouldNot(t *testing.T) {
	w := newSearched(t)
	w.guarded(t)
	mine := w.robot(t, w.Tenant, "zk-mine", "")
	w.robot(t, w.other, "zk-theirs", "")
	refused := w.robot(t, w.Tenant, "zk-refused", "")
	w.rels.Refuse(refused)
	w.thing(t, "zk-thing")
	erased := w.thing(t, "zk-erased")

	// Erased after it was kept, so that the engine's index still holds it.
	_, err := w.Ungated.Thing().Erase(w.ctx, app.ThingRef_builder{Id: erased.Bytes()}.Build())
	require.NoError(t, err)

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("zk"))
		x.NoError(err)
		x.ElementsMatch([]string{"zk-mine", "zk-thing"}, foundNames(t, res))
		x.False(res.GetMore())

		res, err = w.server(t, w.stack, e, refusing{app.RobotService_List_FullMethodName: true}, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("zk"))
		x.NoError(err)
		x.Equal([]string{"zk-thing"}, foundNames(t, res), "a type the caller may not List")

		if e != nil {
			for _, q := range e.Queries() {
				for _, k := range q.Kinds {
					if k.Type == "robot" {
						x.Equal(search.Only(w.Tenant), k.Tenants, "the wall, as a condition")
						x.False(k.Readable.All, "the relations, as a condition")
						x.Contains(k.Readable.IDs, mine)
						x.NotContains(k.Readable.IDs, refused)
					}
				}
			}
		}
	})
}

// TestSearchHoldsALyingEngineToTheReadPath: whatever the engine answers -- rows
// of every tenant, rows the relations refuse, rows that do not exist, past its
// limit, `more` the wrong way round, or anything at all -- only rows the
// caller's own reads answer leave, and the query it was asked carried the
// wall and the relations as conditions.
func TestSearchHoldsALyingEngineToTheReadPath(t *testing.T) {
	w := newSearched(t)
	w.guarded(t)
	mine := w.robot(t, w.Tenant, "zk-mine", "")
	theirs := w.robot(t, w.other, "zk-theirs", "")
	refused := w.robot(t, w.Tenant, "zk-refused", "")
	w.rels.Refuse(refused)
	ghost := pdid.New(pd.RobotDomain)

	for _, lie := range []struct {
		what string
		tell func(*pdtest.SearchEngine)
	}{
		{"every tenant", func(e *pdtest.SearchEngine) { e.IgnoreTenants() }},
		{"every row", func(e *pdtest.SearchEngine) { e.IgnoreReadable() }},
		{"any text", func(e *pdtest.SearchEngine) { e.IgnoreText().IgnoreTenants().IgnoreReadable() }},
		{"no limit", func(e *pdtest.SearchEngine) { e.IgnoreLimit().IgnoreTenants().IgnoreReadable() }},
		{"more flipped", func(e *pdtest.SearchEngine) { e.FlipMore().IgnoreTenants() }},
		{"invented", func(e *pdtest.SearchEngine) {
			e.Invent(search.Candidate{Type: "robot", ID: ghost}, search.Candidate{Type: "robot", ID: theirs}, search.Candidate{Type: "robot", ID: refused})
		}},
		{"anything", func(e *pdtest.SearchEngine) {
			e.FindWith(func(search.Query) ([]search.Candidate, bool) {
				return []search.Candidate{
					{Type: "robot", ID: theirs}, {Type: "robot", ID: refused}, {Type: "robot", ID: ghost},
					{Type: "tenant", ID: w.other}, {Type: "cell", ID: mine}, {Type: "robot", ID: mine},
				}, true
			})
		}},
	} {
		t.Run(lie.what, func(t *testing.T) {
			x := require.New(t)
			e := w.engine(t)
			lie.tell(e)
			res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("zk", limited(5)))
			x.NoError(err)
			got := foundNames(t, res)
			x.Subset([]string{"zk-mine"}, got, "only the caller's row")
			x.NotContains(got, "zk-theirs")
			x.NotContains(got, "zk-refused")
			x.NotContains(got, "other")
			x.False(res.GetMore())

			qs := e.Queries()
			x.NotEmpty(qs)
			x.Equal(5+1+resource.DefaultSlack, qs[0].Limit, "the limit, one, and the slack")
			for _, q := range qs {
				x.LessOrEqual(q.Limit, resource.DefaultCandidates, "asked past the cap")
				for _, k := range q.Kinds {
					switch k.Type {
					case "robot":
						x.Equal(search.Only(w.Tenant), k.Tenants)
						x.False(k.Readable.All)
						x.Contains(k.Readable.IDs, mine)
						x.NotContains(k.Readable.IDs, refused)
					case "thing":
						x.Equal(search.Every(), k.Tenants, "global")
					default:
						x.Equal(search.Only(w.Tenant), k.Tenants, k.Type)
					}
				}
			}
		})
	}
}

// TestSearchByFragmentsOfAnUnreadableRowTellsNothing: asking by longer and
// longer fragments of the name of a row the caller cannot read -- another
// tenant's, and one the relations refuse -- is answered exactly as it is when
// no such name exists: the same hits, the same `more`, the same report. On
// both paths.
func TestSearchByFragmentsOfAnUnreadableRowTellsNothing(t *testing.T) {
	w := newSearched(t)
	w.guarded(t)
	w.robot(t, w.Tenant, "qx-public-1", "")
	w.robot(t, w.Tenant, "qx-public-2", "")
	theirs := w.robot(t, w.other, "qx-secret-77", "")
	refused := w.robot(t, w.Tenant, "qx-refused-77", "")
	w.rels.Refuse(refused)
	// Two more of theirs, so that what an engine would say of them past one
	// more than the limit -- its own `more` -- is something to tell.
	more := []pdid.Id{w.robot(t, w.other, "qx-secret-78", ""), w.robot(t, w.other, "qx-secret-79", "")}

	fragments := []string{}
	for _, name := range []string{"qx-secret-77", "qx-refused-77"} {
		for i := 1; i <= len(name); i++ {
			fragments = append(fragments, name[:i])
		}
	}
	answers := func(t *testing.T, e *pdtest.SearchEngine) []*pdpb.SearchResponse {
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		out := []*pdpb.SearchResponse{}
		for _, q := range fragments {
			for _, m := range []pdpb.SearchMatch{pdpb.SearchMatch_SEARCH_MATCH_UNSPECIFIED, pdpb.SearchMatch_SEARCH_MATCH_PREFIX} {
				res, err := srv.Search(w.as(w.ctx), searchFor(q, limited(1), matching(m)))
				require.NoError(t, err)
				out = append(out, res)
			}
		}
		return out
	}

	withEngine := []bool{false, true}
	before := map[bool][]*pdpb.SearchResponse{}
	for _, engine := range withEngine {
		var e *pdtest.SearchEngine
		if engine {
			e = w.engine(t)
		}
		before[engine] = answers(t, e)
	}

	// The two rows named otherwise, as if their names had never been.
	for _, id := range append([]pdid.Id{theirs, refused}, more...) {
		v, err := w.Ungated.Robot().Patch(w.ctx, app.RobotPatchRequest_builder{Ref: app.RobotRef_builder{Id: id.Bytes()}.Build(), Alias: z.Ptr("zz-" + search.ID(id)), DateUpdated: w.robotAt(t, id).GetDateUpdated()}.Build())
		require.NoError(t, err)
		w.rows = slices.DeleteFunc(w.rows, func(r proto.Message) bool { return rowKey(t, r) == id })
		w.rows = append(w.rows, w.stored(t, v))
	}
	for _, engine := range withEngine {
		t.Run(map[bool]string{false: "no engine", true: "engine"}[engine], func(t *testing.T) {
			var e *pdtest.SearchEngine
			if engine {
				e = w.engine(t)
			}
			after := answers(t, e)
			for i := range after {
				require.True(t, proto.Equal(before[engine][i], after[i]), "%q told something: %v, and with no such name %v", fragments[i/2], foundNames(t, before[engine][i]), foundNames(t, after[i]))
			}
			// And they are worth comparing: the short fragments find the
			// caller's own rows, and say there are more.
			require.Equal(t, []string{"qx-public-1"}, foundNames(t, after[2]))
			require.True(t, after[2].GetMore())
		})
	}
}

// keeperHidden is an app's own layer that clears every robot's keeper from what
// a Get and a List answer: a field the app hides from its callers.
func keeperHidden() app.Builder {
	return app.BuilderFunc(func(next app.Server) (app.Server, error) {
		return hidingKeeper{app.NewOverlay(next)}, nil
	})
}

type hidingKeeper struct{ app.Overlay }

func (s hidingKeeper) Robot() app.RobotServiceServer { return keeperless{s.Overlay.Robot()} }

type keeperless struct{ app.RobotServiceServer }

func (s keeperless) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	v, err := s.RobotServiceServer.Get(ctx, req)
	if err == nil {
		v.SetKeeper("")
	}
	return v, err
}

func (s keeperless) List(ctx context.Context, req *app.RobotListRequest) (*app.RobotListResponse, error) {
	v, err := s.RobotServiceServer.List(ctx, req)
	if err == nil {
		for _, r := range v.GetItems() {
			r.SetKeeper("")
		}
	}
	return v, err
}

// TestSearchMatchesTheRowAsTheCallerReadsIt: what a search with no engine
// matches is the row as the List answered it, so a field the app's own layer
// cleared matches nothing, even when the request names it. With an engine a
// literal mode is checked on the row as read back, and holds the same; the
// unspecified mode takes the engine's word, which is why an app that hides a
// field narrows `fields` in front of Search (TestSearchNarrowedByTheGuides
// Wrapper).
func TestSearchMatchesTheRowAsTheCallerReadsIt(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "arm-k", "Kim Minsu")
	w.stack = w.stackOf(t, nil, keeperHidden())

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		for _, r := range []*pdpb.SearchRequest{
			searchFor("minsu", matching(pdpb.SearchMatch_SEARCH_MATCH_CONTAINS)),
			searchFor("kim", matching(pdpb.SearchMatch_SEARCH_MATCH_PREFIX), inFields("keeper")),
			searchFor("kim minsu", matching(pdpb.SearchMatch_SEARCH_MATCH_EXACT)),
		} {
			res, err := srv.Search(w.as(w.ctx), r)
			x.NoError(err)
			x.Empty(res.GetHits(), r.GetQuery())
		}

		res, err := srv.Search(w.as(w.ctx), searchFor("minsu"))
		x.NoError(err)
		if e == nil {
			x.Empty(res.GetHits())
		} else {
			// The engine's word stands in the unspecified mode: the row is
			// found by a value it is answered without.
			x.Equal([]string{"arm-k"}, foundNames(t, res))
			x.Empty(hits(t, res)[0].(*app.Robot).GetKeeper(), "and answered as read")
		}
	})
}

// TestSearchAnswersEachRowAsItsGetDoes: every row a search answers is, byte
// for byte, what that type's Get answers the same caller -- with a field the
// app's own layer clears cleared, on both paths, of every type found.
func TestSearchAnswersEachRowAsItsGetDoes(t *testing.T) {
	w := newSearched(t)
	r := w.robot(t, w.Tenant, "eq-robot", "Kim Minsu")
	w.thing(t, "eq-thing")
	w.keep(t)(w.Ungated.Machine().Add(w.ctx, app.MachineAddRequest_builder{Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Alias: "eq-machine", Model: "m"}.Build()))
	w.keep(t)(w.Ungated.Joint().Add(w.ctx, app.JointAddRequest_builder{Robot: app.RobotRef_builder{Id: r.Bytes()}.Build(), Alias: "eq-joint"}.Build()))
	_, err := w.Ungated.Tenant().Patch(w.ctx, app.TenantPatchRequest_builder{Ref: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Name: z.Ptr("eq-tenant"), DateUpdated: w.tenantAt(t, w.Tenant).GetDateUpdated()}.Build())
	require.NoError(t, err)
	w.tenants(t)

	for _, hidden := range []bool{false, true} {
		var layers []app.Builder
		if hidden {
			layers = append(layers, keeperHidden())
		}
		stack := w.stackOf(t, nil, layers...)
		t.Run(map[bool]string{false: "as stored", true: "a field hidden"}[hidden], func(t *testing.T) {
			w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
				x := require.New(t)
				res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("eq-"))
				x.NoError(err)
				want := map[bool]int{false: 3, true: 5}[e != nil]
				x.Len(res.GetHits(), want, "%v", foundNames(t, res))
				for _, v := range hits(t, res) {
					got := getOf(t, stack, w.as(w.ctx), v)
					a, err := proto.MarshalOptions{Deterministic: true}.Marshal(v)
					x.NoError(err)
					b, err := proto.MarshalOptions{Deterministic: true}.Marshal(got)
					x.NoError(err)
					x.Equal(b, a, "%T", v)
					if robot, ok := v.(*app.Robot); ok {
						x.Equal(!hidden, robot.GetKeeper() != "")
					}
				}
			})
		})
	}
}

// getOf is what `stack`'s Get of `v`'s type answers of its key.
func getOf(t *testing.T, stack app.Server, ctx context.Context, v proto.Message) proto.Message {
	t.Helper()
	ref := rowKey(t, v).Bytes()
	var out proto.Message
	var err error
	switch v.(type) {
	case *app.Robot:
		out, err = stack.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: ref}.Build()}.Build())
	case *app.Tenant:
		out, err = stack.Tenant().Get(ctx, app.TenantGetRequest_builder{Ref: app.TenantRef_builder{Id: ref}.Build()}.Build())
	case *app.Thing:
		out, err = stack.Thing().Get(ctx, app.ThingGetRequest_builder{Ref: app.ThingRef_builder{Id: ref}.Build()}.Build())
	case *app.Joint:
		out, err = stack.Joint().Get(ctx, app.JointGetRequest_builder{Ref: app.JointRef_builder{Id: ref}.Build()}.Build())
	case *app.Machine:
		out, err = stack.Machine().Get(ctx, app.MachineGetRequest_builder{Ref: app.MachineRef_builder{Id: ref}.Build()}.Build())
	default:
		t.Fatalf("a hit of %T", v)
	}
	require.NoError(t, err)
	return out
}

// TestSearchFailsWithItsEngine: an engine that errs, does not answer in time,
// or panics, fails the search Unavailable -- no row, and no List or Get read
// in its place.
func TestSearchFailsWithItsEngine(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "arm", "")
	read := 0
	counted := pd.InterceptBuild([]grpc.UnaryServerInterceptor{func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if strings.HasSuffix(info.FullMethod, "/List") || strings.HasSuffix(info.FullMethod, "/Get") {
			read++
		}
		return next(ctx, req)
	}}, nil)
	stack := w.stackOf(t, nil, counted)

	for _, f := range []struct {
		what string
		make func(*pdtest.SearchEngine)
	}{
		{"an error", func(e *pdtest.SearchEngine) { e.OnFind().Fail(status.Error(codes.Internal, "arm")) }},
		{"no answer in time", func(e *pdtest.SearchEngine) { e.OnFind().Delay(time.Minute) }},
		{"a panic", func(e *pdtest.SearchEngine) { e.OnFind().Panic("arm") }},
	} {
		t.Run(f.what, func(t *testing.T) {
			x := require.New(t)
			e := w.engine(t)
			f.make(e)
			read = 0
			res, err := w.server(t, stack, e, nil, resource.SearchLimits{EngineTimeout: 100 * time.Millisecond}).Search(w.as(w.ctx), searchFor("arm"))
			x.Nil(res)
			x.Equal(codes.Unavailable, status.Code(err))
			x.Zero(read, "a row was read with the engine down")
			x.Len(e.Queries(), 1)
		})
	}

	// And healed, the same search reads its candidates back.
	read = 0
	res, err := w.server(t, stack, w.engine(t), nil, resource.SearchLimits{}).Search(w.as(w.ctx), searchFor("arm"))
	require.NoError(t, err)
	require.Equal(t, []string{"arm"}, foundNames(t, res))
	require.NotZero(t, read)
}

// TestSearchIsTheSameWithNoRelationsAndAnAllowingGuard: a stack whose
// relationship engine allows everything answers every search as a stack with
// none does, on both paths.
func TestSearchIsTheSameWithNoRelationsAndAnAllowingGuard(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "same-1", "Kim")
	w.robot(t, w.other, "same-2", "")
	w.thing(t, "same-thing")
	w.keep(t)(w.Ungated.Machine().Add(w.ctx, app.MachineAddRequest_builder{Tenant: app.TenantRef_builder{Id: w.Tenant.Bytes()}.Build(), Alias: "same-machine", Model: "m"}.Build()))
	w.tenants(t)
	plain := w.stack
	w.guarded(t)
	allowing := w.stack

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		for _, r := range []*pdpb.SearchRequest{searchFor("same"), searchFor("SAME-", limited(1)), searchFor("kim", inFields("keeper")), searchFor("acme"), searchFor("same", ofTypes("app.Robot"))} {
			a, err := w.server(t, plain, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), r)
			x.NoError(err)
			b, err := w.server(t, allowing, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), r)
			x.NoError(err)
			x.True(proto.Equal(a, b), "%s: %v and %v", r.GetQuery(), foundNames(t, a), foundNames(t, b))
			x.NotEmpty(a.GetHits(), r.GetQuery())
		}
	})
}

// TestSearchWithNoFrameFindsNothing: a call nobody vouched for -- which gets
// this far only where a deployment serves Search to anybody -- is refused
// every type, Unauthenticated: the refusal when the request names its types,
// whether or not that type's List would have answered the call (a global
// type's wall needs no tenant), and an empty answer when it does not. The
// engine is asked nothing. On both paths, with and without relations.
func TestSearchWithNoFrameFindsNothing(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "nf-robot", "")
	w.thing(t, "nf-thing")
	plain := w.stack
	w.guarded(t)

	for _, stack := range map[string]app.Server{"no relations": plain, "relations": w.stack} {
		w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
			x := require.New(t)
			ctx := w.ctx
			srv := w.server(t, stack, e, nil, resource.SearchLimits{})

			for _, typ := range []string{"app.Robot", "shared.Thing"} {
				_, err := srv.Search(ctx, searchFor("nf", ofTypes(typ)))
				x.Equal(codes.Unauthenticated, status.Code(err), typ)
			}
			res, err := srv.Search(ctx, searchFor("nf"))
			x.NoError(err)
			x.Empty(res.GetHits())
			x.False(res.GetMore())
			x.Empty(res.GetIncomplete())
			if e != nil {
				x.Empty(e.Queries(), "the engine was asked for nobody")
			}
		})
	}
}

// TestSearchAsARepresentedCaller: a call made by a device on behalf of a
// person, and not by a delegation, is searched as that call's List reads --
// what both may see, each asked by the policy and the wall. A delegated call
// is held to what its delegation covers, of the method decided and of each
// List a search reads: one covering the Robot List lists what the person
// sees, one covering Search and not that List finds no Robot, PermissionDenied
// where the request names the type, and one whose verifier said nothing of
// what it covers is refused the List itself (see
// TestSearchByADelegationFindsWhatItCovers).
func TestSearchAsARepresentedCaller(t *testing.T) {
	w := newSearched(t)
	w.robot(t, w.Tenant, "rp-mine", "")
	w.robot(t, w.other, "rp-theirs", "")
	represented := func(by pdid.Id, delegated bool, covers ...string) context.Context {
		f := frame.New(w.Holder, w.Tenant, frame.Whole()).WithScope(frame.Only(w.Tenant))
		f.Caller = &frame.Principal{Actor: pdid.New(pd.HolderDomain), Tenant: by}
		f.Delegated = delegated
		if covers != nil {
			f.Covers = func(m string) bool { return slices.Contains(covers, m) }
		}
		return frame.Into(w.ctx, f)
	}

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		for _, c := range []struct {
			ctx  context.Context
			want []string
		}{
			{represented(w.Tenant, false), []string{"rp-mine"}},
			{represented(w.other, false), []string{}},
		} {
			// Each held to its method as the interceptor holds a call that
			// arrives: a represented call sees what both of its parties see.
			lctx, err := cmd0.Server.Guard(nil).Allow(c.ctx, app.RobotService_List_FullMethodName)
			x.NoError(err)
			sctx, err := cmd0.Server.Guard(nil).Allow(c.ctx, pdpb.ResourceService_Search_FullMethodName)
			x.NoError(err)
			listed, err := w.stack.Robot().List(lctx, app.RobotListRequest_builder{}.Build())
			x.NoError(err)
			want := []string{}
			for _, v := range listed.GetItems() {
				want = append(want, v.GetAlias())
			}
			x.Equal(c.want, want, "what the List answers")
			res, err := w.server(t, w.stack, e, nil, resource.SearchLimits{}).Search(sctx, searchFor("rp", ofTypes("app.Robot")))
			x.NoError(err)
			x.Equal(want, foundNames(t, res))
		}

		// Delegated: each decided as the gate decides a call the verifier let
		// in. Covering the List, it answers the person's robots; covering
		// Search and not the List, Search finds none.
		lctx, err := gate.Decide(represented(w.other, true, app.RobotService_List_FullMethodName), nil, app.RobotService_List_FullMethodName)
		x.NoError(err)
		listed, err := w.stack.Robot().List(lctx, app.RobotListRequest_builder{}.Build())
		x.NoError(err)
		x.Len(listed.GetItems(), 1)
		_, err = gate.Decide(represented(w.other, true), nil, app.RobotService_List_FullMethodName)
		x.Equal(codes.PermissionDenied, status.Code(err), "a verifier that said nothing covers nothing")
		x.Contains(status.Convert(err).Message(), "delegation")
		sctx, err := gate.Decide(represented(w.other, true, pdpb.ResourceService_Search_FullMethodName), nil, pdpb.ResourceService_Search_FullMethodName)
		x.NoError(err)
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		if e != nil {
			e.TakeQueries()
		}
		_, err = srv.Search(sctx, searchFor("rp", ofTypes("app.Robot")))
		x.Equal(codes.PermissionDenied, status.Code(err))
		x.Contains(status.Convert(err).Message(), "delegation")
		res, err := srv.Search(sctx, searchFor("rp"))
		x.NoError(err)
		x.Empty(res.GetHits())
		if e != nil {
			x.Empty(e.Queries(), "the engine was asked for a delegation")
		}
	})
}

// TestSearchAsAnAccount: an account served as one of its memberships, over the
// wire, is searched as its List reads: the robots of the tenant it named, and
// of no other.
func TestSearchAsAnAccount(t *testing.T) {
	for _, engine := range []bool{false, true} {
		t.Run(map[bool]string{false: "no engine", true: "engine"}[engine], func(t *testing.T) {
			x := require.New(t)
			var w *accounts
			var ctx context.Context
			var e *pdtest.SearchEngine
			if !engine {
				w, ctx = withAccounts(t)
			} else {
				// Named as a deployment names one, so the server is built
				// with it rather than handed it after.
				e = pdtest.NewSearchEngine(t)
				named, bctx := buildFrom(t, cmd.Config{
					Db:     dbOf(t),
					Watch:  config.WatchConfig{Broker: config.BrokerMemory},
					Search: searchtest.Named(t, e),
				})
				w, ctx = withAccountsOn(t, named, bctx)
				b, err := bare.NewServer(w.Ent)
				x.NoError(err)
				for _, id := range w.robots {
					v, err := w.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: id}.Build()}.Build())
					x.NoError(err)
					d, err := pd.SearchDoc(ctx, b, v)
					x.NoError(err)
					x.NoError(e.Write(ctx, []search.Op{search.Put(d)}))
				}
			}
			conn := w.conn
			client := pdpb.NewResourceServiceClient(conn)
			for _, call := range []context.Context{w.as(ctx, w.both, "acme"), w.as(ctx, w.both, "hooli"), w.as(ctx, w.one)} {
				listed, err := app.NewRobotServiceClient(conn).List(call, app.RobotListRequest_builder{}.Build())
				x.NoError(err)
				res, err := client.Search(call, searchFor("arm", ofTypes("app.Robot")))
				x.NoError(err)
				want := []pdid.Id{}
				for _, v := range listed.GetItems() {
					want = append(want, rowKey(t, v))
				}
				got := []pdid.Id{}
				for _, v := range hits(t, res) {
					got = append(got, rowKey(t, v))
				}
				x.NotEmpty(want)
				x.Equal(want, got, "the robots its List answers")
				if e != nil {
					x.NotEmpty(e.TakeQueries(), "found by the engine, and not by the List")
				}
			}
		})
	}
}

// TestSearchAsksAboutEverySearchableType is the coverage walk's for Search,
// which it cannot make itself (relation_coverage_test.go): for every type that
// declares a search, a row of it -- from the walk's own fixtures -- is found
// through a Guard that allows everything, and not through one that refuses
// everything, on both paths; with no engine, a type with no List is said
// rather than read.
func TestSearchAsksAboutEverySearchableType(t *testing.T) {
	types := pd.SearchNames.Types()
	x := require.New(t)
	x.NotEmpty(types)
	for _, typ := range types {
		n, _ := pd.SearchNames.Of(typ)
		t.Run(n.Entity, func(t *testing.T) {
			for _, engine := range []bool{false, true} {
				t.Run(map[bool]string{false: "no engine", true: "engine"}[engine], func(t *testing.T) {
					x := require.New(t)
					w := newSearched(t)
					r, ok, err := w.rowOf(w.ctx, n.Entity)
					x.NoError(err)
					x.True(ok, "no fixture of %s: write one in rowOf", n.Entity)
					row := w.storedOf(t, n.Entity, r.Key)
					lines, err := n.Lines(row)
					x.NoError(err)
					x.NotEmpty(lines)
					line := lines[0]
					field := ""
					for _, f := range n.Fields {
						if f.Number == line.Field {
							field = f.Name
						}
					}
					q := searchFor(line.Text, ofTypes(n.Entity), inFields(field), matching(pdpb.SearchMatch_SEARCH_MATCH_EXACT))
					if line.Key != "" {
						q = searchFor(line.Text, ofTypes(n.Entity), inFields(field), matching(pdpb.SearchMatch_SEARCH_MATCH_EXACT), func(b *pdpb.SearchRequest_builder) { b.LabelKeys = []string{line.Key} })
					}

					for _, refuse := range []bool{false, true} {
						rels := pdtest.NewEngine(t).Exist(r.Key)
						if refuse {
							rels.RefuseAll()
						}
						g, err := pd.NewRelations(rels, relation.Options{Entities: []string{"*.*"}})
						x.NoError(err)
						stack := w.stackOf(t, g)
						var e *pdtest.SearchEngine
						if engine {
							w.rows = []proto.Message{row}
							e = w.engine(t)
						}
						res, err := w.server(t, stack, e, nil, resource.SearchLimits{}).Search(w.as(w.ctx), q)
						x.NoError(err)
						found := slices.ContainsFunc(hits(t, res), func(v proto.Message) bool { return rowKey(t, v) == r.Key })
						switch {
						case !engine && n.List == "":
							x.False(found)
							x.Equal(map[string]pdpb.SearchIncomplete_Reason{n.Entity: pdpb.SearchIncomplete_REASON_NO_LIST}, reasons(res))
						case refuse:
							x.False(found, "a row the relations refuse is found")
							x.NotZero(len(rels.Queries())+len(rels.Listings()), "nothing was asked of the relations")
						default:
							x.True(found, "a row the relations allow is not found")
						}
					}
				})
			}
		})
	}
}

// storedOf is row `key` of `entity`, as stored.
func (w *searched) storedOf(t *testing.T, entity string, key pdid.Id) proto.Message {
	t.Helper()
	var v proto.Message
	switch entity {
	case "app.Robot":
		v = app.Robot_builder{Id: key.Bytes()}.Build()
	case "app.Tenant":
		v = app.Tenant_builder{Id: key.Bytes()}.Build()
	case "shared.Thing":
		v = app.Thing_builder{Id: key.Bytes()}.Build()
	case "app.Joint":
		v = app.Joint_builder{Id: key.Bytes()}.Build()
	case "app.Machine":
		v = app.Machine_builder{Id: key.Bytes()}.Build()
	case "app.Reading":
		v = app.Reading_builder{Id: key.Bytes()}.Build()
	default:
		t.Fatalf("no search of %s", entity)
	}
	return w.stored(t, v)
}
