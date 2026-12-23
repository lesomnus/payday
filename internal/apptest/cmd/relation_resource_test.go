package cmd_test

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"
	"github.com/lesomnus/payday/watch"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The resource stream with a relationship engine (payday#339):
// `ResourceService.Watch` reads through no Get of the sink's, so the projector
// the walled sink makes (`Sink.ResourceProjector`) asks the sink's Guard about
// each image the guard and the scope let through, by its identifier. What is
// under test is that a refused image is what an image the wall hides is to the
// subscriber -- not sent, with nothing else to say it was there -- and that an
// engine that cannot answer ends the subscription rather than skip an event.

// relatedSink is the walled sink, with `scope` in place of the wall alone when
// one is given, and `g` installed when it is not nil. Nothing is stacked on it:
// the stream reads through none of what would be.
func relatedSink(t *testing.T, b *built, g *relation.Guard, scope ...bare.Scope) pd.Sink {
	t.Helper()
	s := bare.Scope(pd.Wall())
	if len(scope) > 0 {
		s = bare.Scopes(append([]bare.Scope{s}, scope...))
	}
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(s))
	require.NoError(t, err)
	if g != nil {
		sink = sink.WithRelations(g)
	}
	return sink
}

// relations is the Guard `d` is asked through, about app.Robot and app.Cell
// unless `o` says otherwise.
func relations(t *testing.T, d relation.Checker, o relation.Options) *relation.Guard {
	t.Helper()
	if len(o.Entities) == 0 {
		o.Entities = []string{"app.Robot", "app.Cell"}
	}
	g, err := pd.NewRelations(d, o)
	require.NoError(t, err)
	return g
}

// streaming is a subscription to `project`'s stream, made as the admin of
// `b`'s tenant on `ctx`, open once it answers.
func streaming(t *testing.T, b *built, ctx context.Context, project resource.Project, filter string) (*subscribed, <-chan error) {
	t.Helper()
	resources, err := pd.Resources(b.Watch, project)
	require.NoError(t, err)

	sctx, cancel := context.WithCancel(b.as(ctx))
	t.Cleanup(cancel)
	s := &subscribed{ctx: sctx, ready: make(chan struct{}), sent: make(chan *pdpb.WatchEvent, 4*watch.Backlog)}
	done := make(chan error, 1)
	go func() { done <- resources.Watch(pdpb.WatchRequest_builder{Filter: filter}.Build(), s) }()
	select {
	case <-s.ready:
	case err := <-done:
		t.Fatalf("watch ended before it was subscribed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("watch was not subscribed")
	}
	return s, done
}

// sentNext is the next event the subscription is sent.
func sentNext(t *testing.T, s *subscribed, done <-chan error) *pdpb.WatchEvent {
	t.Helper()
	select {
	case v := <-s.sent:
		return v
	case err := <-done:
		t.Fatalf("watch ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no event was sent")
	}
	return nil
}

// imageOf is the Robot an event is about, and its kind.
func imageOf(t *testing.T, v *pdpb.WatchEvent) (*app.Robot, pdpb.ChangeKind) {
	t.Helper()
	image := v.GetValue()
	if image == nil {
		image = v.GetPrevious()
	}
	r := &app.Robot{}
	require.NoError(t, image.UnmarshalTo(r))
	return r, v.GetKind()
}

// lived is a Robot of `tenant` with identifier `id`, added, renamed and
// erased, each a call of its own that publishes one event: a create (value),
// an update (value, and previous when the writer records it) and an erase
// (previous only).
func (b *built) lived(t *testing.T, ctx context.Context, writer app.Server, tenant, id pdid.Id, alias string) {
	t.Helper()
	x := require.New(t)
	var v *app.Robot
	x.NoError(b.Watch.Transaction(ctx, "/test/Add", func(ctx context.Context) (err error) {
		v, err = writer.Robot().Add(ctx, app.RobotAddRequest_builder{Id: id.Bytes(), Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(), Alias: alias}.Build())
		return err
	}))
	x.NoError(b.Watch.Transaction(ctx, "/test/Rename", func(ctx context.Context) (err error) {
		v, err = writer.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: v.Ref(), Alias: z.Ptr(alias + "-renamed"), DateUpdated: v.GetDateUpdated()}.Build())
		return err
	}))
	x.NoError(b.Watch.Transaction(ctx, "/test/Erase", func(ctx context.Context) error {
		_, err := writer.Robot().Erase(ctx, v.Ref())
		return err
	}))
}

// added is a Robot of `b`'s tenant added with identifier `id`, in one call
// that publishes its create.
func (b *built) added(t *testing.T, ctx context.Context, id pdid.Id, alias string) {
	t.Helper()
	require.NoError(t, b.Watch.Transaction(ctx, "/test/Add", func(ctx context.Context) error {
		_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Id: id.Bytes(), Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: alias}.Build())
		return err
	}))
}

// TestAResourceWatchSendsNoEventOfARefusedObject: the create, the update and
// the erase of a Robot the engine refuses are not sent, and those of one it
// allows are, in order. Each image the wall let through is asked about once,
// as a read of its object by the Robot's Get, by its identifier and with no
// row; an image the wall hides -- another tenant's Robot -- is not asked
// about, and is as silent as the refused one.
func TestAResourceWatchSendsNoEventOfARefusedObject(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)

	hidden, walled, shown := pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain)
	d := pdtest.NewEngine(t)
	d.Refuse(hidden)
	sink := relatedSink(t, b, relations(t, d, relation.Options{}))
	s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

	// The refused and the walled first: had either been sent, it would be the
	// first event the stream says anything about.
	b.lived(t, ctx, b.Ungated, b.Tenant, hidden, "hidden")
	b.lived(t, ctx, b.Ungated, mustId(x, other.GetId()), walled, "walled")
	b.lived(t, ctx, b.Ungated, b.Tenant, shown, "shown")

	for _, kind := range []pdpb.ChangeKind{pdpb.ChangeKind_CHANGE_KIND_CREATED, pdpb.ChangeKind_CHANGE_KIND_UPDATED, pdpb.ChangeKind_CHANGE_KIND_DELETED} {
		r, k := imageOf(t, sentNext(t, s, done))
		x.Equal(shown.Bytes(), r.GetId())
		x.Equal(kind, k)
	}
	x.Empty(s.sent)

	// One Check an image: three of the refused Robot's, the erase among them,
	// and three of the allowed one's. None of the walled one's.
	asked := d.Take()
	x.Len(asked, 6)
	for i, q := range asked {
		want := hidden
		if i >= 3 {
			want = shown
		}
		x.Equal(app.RobotService_Get_FullMethodName, q.By)
		x.Len(q.Items, 1)
		v := q.Items[0]
		x.Equal(relation.Read, v.Action)
		x.Equal("app.Robot", v.Entity)
		x.Equal("robot", v.Type)
		x.Equal(want, v.Object)
		x.Nil(v.Edges, "a read is asked about by identifier, and sets nothing")
		x.NotNil(q.Frame)
		x.Equal(b.Holder, q.Frame.Actor)
	}
}

// TestAnUpdateWithItsPreviousImageIsSentOnlyIfBothAreReadable: with
// `RecorderOptions.Previous` on, an update carries two images of one object,
// and each is asked about -- previous first. A refusal of either keeps the
// event; the value is not asked about once the previous was refused.
func TestAnUpdateWithItsPreviousImageIsSentOnlyIfBothAreReadable(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	rec := bare.Recorders{pd.Recorder(audit.Contents{}), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{Previous: true})}
	writer, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(rec))
	x.NoError(err)

	v, err := writer.Robot().Add(ctx, app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "first"}.Build())
	x.NoError(err)
	id := mustId(x, v.GetId())

	// The first ask refused is the first update's previous image; the third,
	// the second update's value.
	d := pdtest.NewEngine(t)
	n := 0
	d.RefuseWith(func(relation.Query, relation.Item) bool { n++; return n == 1 || n == 3 })
	sink := relatedSink(t, b, relations(t, d, relation.Options{}))
	s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

	for _, alias := range []string{"second", "third", "fourth"} {
		x.NoError(b.Watch.Transaction(ctx, "/test/Rename", func(ctx context.Context) (err error) {
			v, err = writer.Robot().Patch(ctx, app.RobotPatchRequest_builder{Ref: v.Ref(), Alias: z.Ptr(alias), DateUpdated: v.GetDateUpdated()}.Build())
			return err
		}))
	}

	event := sentNext(t, s, done)
	x.True(event.HasPrevious())
	r, _ := imageOf(t, event)
	x.Equal("fourth", r.GetAlias())
	x.Empty(s.sent)

	asked := d.Take()
	x.Len(asked, 5, "one for the first update, two for each other")
	for _, q := range asked {
		x.Len(q.Items, 1)
		x.Equal(id, q.Items[0].Object)
	}
}

// TestAnEngineThatCannotAnswerEndsTheSubscription: an error, a panic, and
// no answer in time end the subscription -- Unavailable, Unavailable,
// DeadlineExceeded, in payday's words and not the engine's -- and the event
// it could not answer for is not sent. Skipped, it would be an event the
// subscriber cannot know it missed.
func TestAnEngineThatCannotAnswerEndsTheSubscription(t *testing.T) {
	for _, tt := range []struct {
		name string
		fail func(context.Context) error
		code codes.Code
	}{
		{"an error", func(context.Context) error { return status.Error(codes.NotFound, "engine down") }, codes.Unavailable},
		{"a panic", func(context.Context) error { panic("engine down") }, codes.Unavailable},
		{"no answer", func(ctx context.Context) error { <-ctx.Done(); return nil }, codes.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := require.New(t)
			b, ctx := build(t)

			d := pdtest.NewEngine(t)
			d.Before(tt.fail)
			sink := relatedSink(t, b, relations(t, d, relation.Options{Timeout: 20 * time.Millisecond}))
			s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

			b.added(t, ctx, pdid.New(pd.RobotDomain), "unanswered")
			select {
			case err := <-done:
				x.Equal(tt.code, status.Code(err), "%v", err)
				x.NotContains(err.Error(), "engine down")
				x.Contains(status.Convert(err).Message(), "watch resource authorization", "payday's words")
			case <-time.After(5 * time.Second):
				t.Fatal("the subscription went on")
			}
			x.Empty(s.sent)
		})
	}
}

// TestAResourceWatchAsksNothingItNeedNot: an entity the Guard does not
// select is not asked about, nor is a Watch its Skip says yes to -- by the
// outer method, the RPC gRPC dispatched, as every other read is -- and a
// Guard made and not installed on the sink is never asked. Each sends what
// the stream with no Guard would.
func TestAResourceWatchAsksNothingItNeedNot(t *testing.T) {
	dispatched := func(ctx context.Context) context.Context {
		return grpc.NewContextWithServerTransportStream(ctx, method(pdpb.ResourceService_Watch_FullMethodName))
	}
	for _, tt := range []struct {
		name string
		o    relation.Options
		// installed is whether the Guard is on the sink.
		installed bool
		// asked is whether the refused Robot's create is asked about, and so
		// not sent.
		asked bool
	}{
		{name: "not selected", o: relation.Options{Entities: []string{"app.Cell"}}, installed: true},
		{name: "skipped", o: relation.Options{Skip: func(m string) bool { return m == pdpb.ResourceService_Watch_FullMethodName }}, installed: true},
		{name: "not installed", o: relation.Options{}},
		// Not by the operation: a skip of the Robot's Get skips that RPC, and
		// not the reads a stream makes by it.
		{name: "skipping another method", o: relation.Options{Skip: func(m string) bool { return m == app.RobotService_Get_FullMethodName }}, installed: true, asked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x := require.New(t)
			b, ctx := build(t)

			hidden, shown := pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain)
			d := pdtest.NewEngine(t)
			d.Refuse(hidden)
			g := relations(t, d, tt.o)
			if !tt.installed {
				g = nil
			}
			sink := relatedSink(t, b, g)
			s, done := streaming(t, b, dispatched(ctx), sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

			b.added(t, ctx, hidden, "hidden")
			b.added(t, ctx, shown, "shown")

			r, _ := imageOf(t, sentNext(t, s, done))
			if tt.asked {
				x.Equal(shown.Bytes(), r.GetId())
				asked := d.Take()
				x.Len(asked, 2)
				x.Equal(pdpb.ResourceService_Watch_FullMethodName, asked[0].Method)
				x.Equal(app.RobotService_Get_FullMethodName, asked[0].By)
				return
			}
			x.Equal(hidden.Bytes(), r.GetId())
			r, _ = imageOf(t, sentNext(t, s, done))
			x.Equal(shown.Bytes(), r.GetId())
			x.Empty(d.Take())
		})
	}
}

// method is a server transport stream of an RPC, which is what gRPC puts on
// the context of each call it dispatches and `grpc.Method` reads.
type method string

func (m method) Method() string             { return string(m) }
func (method) SetHeader(metadata.MD) error  { return nil }
func (method) SendHeader(metadata.MD) error { return nil }
func (method) SetTrailer(metadata.MD) error { return nil }

// TestTheSinksScopeIsWhatTheStreamIsNarrowedBy: the projector the sink makes
// reads with the scope installed on it -- the wall and a set (`pd.Grouped`)
// here -- and nobody passes it again: a Robot in a Cell the set leaves out is
// not sent, one in a Cell it lists is, and the engine allows both.
func TestTheSinksScopeIsWhatTheStreamIsNarrowedBy(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	north, south := b.cellIn(t, ctx, b.Tenant, "north", nil), b.cellIn(t, ctx, b.Tenant, "south", nil)
	e := newEngine()
	e.grant(named(mustId(x, north.GetId())), "view", named(b.Holder))

	d := pdtest.NewEngine(t)
	sink := relatedSink(t, b, relations(t, d, relation.Options{}), pd.Grouped(cellsOf(e)))
	s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

	for _, v := range []struct {
		alias string
		cell  []byte
	}{{"in-south", south.GetId()}, {"in-north", north.GetId()}} {
		x.NoError(b.Watch.Transaction(ctx, "/test/Add", func(ctx context.Context) error {
			_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Cell: app.CellRef_builder{Id: v.cell}.Build(), Alias: v.alias}.Build())
			return err
		}))
	}

	r, _ := imageOf(t, sentNext(t, s, done))
	x.Equal("in-north", r.GetAlias())
	x.Empty(s.sent)
	x.Len(d.Take(), 1, "the image the set hid is not asked about")
}

// TestAFilterIsNeverMatchedAgainstARefusedImage: a filter is matched against
// what the projector answers, after the engine was asked, so it has nothing
// to say about an image the engine refused. Here, one that fails on the
// refused Robot's alias -- a filter that would end the subscription on
// meeting it -- is never made to, the event after it arrives, and the engine
// is asked what it is asked with no filter at all: once an image.
func TestAFilterIsNeverMatchedAgainstARefusedImage(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	hidden, shown := pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain)
	d := pdtest.NewEngine(t)
	d.Refuse(hidden)
	sink := relatedSink(t, b, relations(t, d, relation.Options{}))
	// Division by zero for an alias of six letters, which "hidden" is.
	const filter = `has(event.value) && type(event.value) == app.Robot && (event.value.alias == "shown" || 1 / (size(event.value.alias) - 6) == 0)`
	s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), filter)

	b.added(t, ctx, hidden, "hidden")
	b.added(t, ctx, shown, "shown")

	r, _ := imageOf(t, sentNext(t, s, done))
	x.Equal(shown.Bytes(), r.GetId())
	x.Empty(s.sent)
	x.Len(d.Take(), 2)
}

// TestOneWriteSeenByManySubscribersStarvesNothing: every subscription is
// handed a change at the same moment and each asks about it. More of them
// than the Guard has slots used to end the ones past the slots
// and to refuse every read the sink asked about in that
// moment, of any tenant. The stream's checks have slots of their own and wait
// for one: with every slot held and more subscribers than slots inside the
// projector at once, none is ended, a Get beside them is answered, and each
// is sent the change once the engine answers.
func TestOneWriteSeenByManySubscribersStarvesNothing(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	// The reviewer's case: forty subscribers, thirty-two slots (the default).
	// The engine holds the stream's checks until it is told to answer, so
	// "at once" is a state the test waits for rather than a race it hopes to
	// win; the sink's are answered at once.
	//
	// A Checker of its own rather than pdtest.Engine: it holds a check by the
	// method it is asked for, which an Engine's Before cannot see -- it is
	// handed the context an adapter is, with the call's values withheld --
	// and a RefuseWith that waited would wait holding the Engine's lock.
	const limit, subscribers = 32, 40
	var held, projecting atomic.Int32
	release := make(chan struct{})
	engine := relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		if q.Method == pdpb.ResourceService_Watch_FullMethodName {
			held.Add(1)
			<-release
		}
		allowed := make([]bool, len(q.Items))
		for i := range allowed {
			allowed[i] = true
		}
		return allowed, nil
	})
	sink := relatedSink(t, b, relations(t, engine, relation.Options{Limit: limit, Timeout: time.Minute}))
	inner := sink.ResourceProjector(cmd0.Server.Guard(b.Policy))
	project := func(ctx context.Context, m proto.Message) (proto.Message, error) {
		projecting.Add(1)
		return inner(ctx, m)
	}

	type subscription struct {
		s    *subscribed
		done <-chan error
	}
	subs := make([]subscription, subscribers)
	dispatched := grpc.NewContextWithServerTransportStream(ctx, method(pdpb.ResourceService_Watch_FullMethodName))
	for i := range subs {
		s, done := streaming(t, b, dispatched, project, "")
		subs[i] = subscription{s, done}
	}

	id := pdid.New(pd.RobotDomain)
	b.added(t, ctx, id, "seen")
	x.Eventually(func() bool { return projecting.Load() == subscribers && held.Load() == limit }, 5*time.Second, time.Millisecond,
		"every subscriber in the projector, and every slot held")

	// Eight more subscribers than slots are inside the projector at once,
	// and none has ended.
	for i, v := range subs {
		select {
		case err := <-v.done:
			t.Fatalf("subscription %d ended while it waited: %v", i, err)
		default:
		}
	}

	// Every slot of the stream's is taken now; the sink's are not.
	_, err := sink.Robot().Get(b.as(ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: id.Bytes()}.Build()}.Build())
	x.NoError(err, "a read refused because subscribers were being asked")

	close(release)
	for _, v := range subs {
		r, _ := imageOf(t, sentNext(t, v.s, v.done))
		x.Equal(id.Bytes(), r.GetId())
	}
	x.EqualValues(subscribers, held.Load())
}

// TestAStreamThatCannotGetASlotEnds: an engine that never answers, and
// ignores cancellation, keeps every slot of the stream's once its checks time
// out. A check after that waits the timeout for a slot -- no sooner: a stream
// check waits where a sink's fails at once, in the same words -- and is then
// refused, Unavailable, and its subscription ends with it -- seen, so
// its client subscribes again -- rather than stay open sending nothing.
func TestAStreamThatCannotGetASlotEnds(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	never := make(chan struct{})
	defer close(never)
	engine := pdtest.NewEngine(t).Before(func(context.Context) error { <-never; return nil })
	sink := relatedSink(t, b, relations(t, engine, relation.Options{Limit: 1, Timeout: 200 * time.Millisecond}))
	project := sink.ResourceProjector(cmd0.Server.Guard(b.Policy))

	ended := func(done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("the subscription went on")
			return nil
		}
	}

	// The first takes the one slot and is abandoned at its timeout; its
	// Checker keeps the slot.
	_, first := streaming(t, b, ctx, project, "")
	b.added(t, ctx, pdid.New(pd.RobotDomain), "first")
	x.Equal(codes.DeadlineExceeded, status.Code(ended(first)))

	// Every later one waits for a slot that does not come back.
	s, later := streaming(t, b, ctx, project, "")
	start := time.Now()
	b.added(t, ctx, pdid.New(pd.RobotDomain), "later")
	err := ended(later)
	x.GreaterOrEqual(time.Since(start), 200*time.Millisecond, "ended without waiting for a slot")
	x.Equal(codes.Unavailable, status.Code(err), "%v", err)
	x.Equal("watch resource authorization is unavailable; subscribe again", status.Convert(err).Message())
	x.Empty(s.sent)
}

// TestAStreamThatFallsBehindWhileItsChecksWaitIsEndedAsAnySlowOne: a stream
// whose checks wait stops reading its broker, and one that falls far enough
// behind is ended by the broker's own rule -- ResourceExhausted, "fell
// behind", what any slow subscriber is told -- and not by a refusal of the
// Guard's.
func TestAStreamThatFallsBehindWhileItsChecksWaitIsEndedAsAnySlowOne(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	d := pdtest.NewEngine(t)
	d.Before(func(context.Context) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return nil
	})
	sink := relatedSink(t, b, relations(t, d, relation.Options{Timeout: time.Minute}))
	_, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

	b.added(t, ctx, pdid.New(pd.RobotDomain), "first")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first image was not asked about")
	}
	for i := range watch.Backlog/bare.RobotAddManyMax + 1 {
		x.NoError(b.Watch.Transaction(ctx, "/test/AddMany", func(ctx context.Context) error {
			_, err := b.Ungated.Robot().AddMany(ctx, many(b, "more-"+strconv.Itoa(i), bare.RobotAddManyMax))
			return err
		}))
	}
	close(release)

	select {
	case err := <-done:
		x.Equal(codes.ResourceExhausted, status.Code(err))
		x.Equal(pderr.FellBehind, pderr.ReasonOf(err))
		x.Contains(status.Convert(err).Message(), "fell behind")
	case <-time.After(10 * time.Second):
		t.Fatal("the subscription went on")
	}
}

// TestAStreamServedAsksTheRelationsOfTheSinkItsStackStandsOn: the projector
// is made from the sink under the stack that is served, found through the
// stack -- so relations given to the sink inline, where the stack is built,
// are the ones the stream asks. A stack whose layers lead to no sink is not
// served at all.
func TestAStreamServedAsksTheRelationsOfTheSinkItsStackStandsOn(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	hidden, shown := pdid.New(pd.RobotDomain), pdid.New(pd.RobotDomain)
	d := pdtest.NewEngine(t)
	d.Refuse(hidden)
	walled, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)
	b.Walled, err = app.Build(walled.WithRelations(relations(t, d, relation.Options{})).WithWatch(b.Watch), pd.AuditBuild(), pd.SecretBuild(), gateBuild())
	x.NoError(err)

	conn := pdtest.Serve(t, b.grpc(t))
	sctx, cancel := context.WithTimeout(b.travels(ctx), 10*time.Second)
	defer cancel()
	stream, err := pdpb.NewResourceServiceClient(conn).Watch(sctx, pdpb.WatchRequest_builder{}.Build())
	x.NoError(err)
	_, err = stream.Header()
	x.NoError(err)

	b.added(t, ctx, hidden, "hidden")
	b.added(t, ctx, shown, "shown")
	event, err := stream.Recv()
	x.NoError(err)
	r, _ := imageOf(t, event)
	x.Equal(shown.Bytes(), r.GetId())

	asked := d.Take()
	x.Len(asked, 2)
	x.Equal(pdpb.ResourceService_Watch_FullMethodName, asked[0].Method)

	served := b.Walled
	b.Walled = opaque{served}
	_, err = b.Grpc(t.Context(), cmd0)
	x.ErrorContains(err, "found none")

	// A pointer to the sink is another type, and is not found either.
	b.Walled = &walled
	_, err = b.Grpc(t.Context(), cmd0)
	x.ErrorContains(err, "found none")

	// And a sink with no scope is not one the stream is served from: it
	// would send every tenant's rows.
	unwalled, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()))
	x.NoError(err)
	b.Walled, err = app.Build(unwalled.WithWatch(b.Watch), pd.AuditBuild(), gateBuild())
	x.NoError(err)
	_, err = b.Grpc(t.Context(), cmd0)
	x.ErrorContains(err, "no scope")
}

// opaque is a layer that does not say what is behind it.
type opaque struct{ app.Server }

// TestAStreamForNobodyIsSentNothingTheRelationsDecide: relations are of
// somebody, and a stream for nobody is sent no image of an entity they decide,
// without asking -- the read the entity's Get would answer nobody
// Unauthenticated -- and is not ended by one: a stream served to nobody never
// ends `Internal`. Here the sink has relations and no wall, so it is the
// relations and not the wall that would answer. A guard told no public set
// refuses such a stream as it opens; one that names the Robot's Get and the
// Thing's opens, is not sent the Robot, and is sent the Thing written after
// it, which the relations do not decide.
func TestAStreamForNobodyIsSentNothingTheRelationsDecide(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	d := pdtest.NewEngine(t)
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()))
	x.NoError(err)
	sink = sink.WithRelations(relations(t, d, relation.Options{}))

	resources, err := pd.Resources(b.Watch, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)))
	x.NoError(err)
	sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s := &subscribed{ctx: sctx, ready: make(chan struct{}), sent: make(chan *pdpb.WatchEvent, 4)}
	err = resources.Watch(pdpb.WatchRequest_builder{}.Build(), s)
	x.Equal(codes.Unauthenticated, status.Code(err), "a guard told nothing")

	guard := cmd0.Server.Guard(b.Policy)
	guard.Public = func(m string) bool {
		return m == app.RobotService_Get_FullMethodName || m == app.ThingService_Get_FullMethodName
	}
	resources, err = pd.Resources(b.Watch, sink.ResourceProjector(guard), resource.WithGuard(guard))
	x.NoError(err)
	s = &subscribed{ctx: sctx, ready: make(chan struct{}), sent: make(chan *pdpb.WatchEvent, 4)}
	done := make(chan error, 1)
	go func() { done <- resources.Watch(pdpb.WatchRequest_builder{}.Build(), s) }()
	select {
	case <-s.ready:
	case err := <-done:
		t.Fatalf("watch ended before it was subscribed: %v", err)
	}

	b.added(t, ctx, pdid.New(pd.RobotDomain), "nobody")
	var thing *app.Thing
	x.NoError(b.Watch.Transaction(ctx, "/test/Add", func(ctx context.Context) (err error) {
		thing, err = b.Ungated.Thing().Add(ctx, app.ThingAddRequest_builder{Alias: "nobody-thing"}.Build())
		return err
	}))
	select {
	case event := <-s.sent:
		got := &app.Thing{}
		x.NoError(event.GetValue().UnmarshalTo(got), "the first image sent is the Thing")
		x.Equal(thing.GetId(), got.GetId())
	case err := <-done:
		t.Fatalf("the subscription ended: %v", err)
	}
	x.Empty(d.Take())
}

// TestAnImageWithNoIdentifierIsNotSent: a row whose key is no identifier of
// its entity's -- written by a server with no minter -- cannot be named to the
// engine, and its image is not sent, without asking; as the sink's reads do
// not show it.
func TestAnImageWithNoIdentifierIsNotSent(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	rec := bare.Recorders{pd.Recorder(audit.Contents{}), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{})}
	unminted, err := pd.NewSink(b.Ent, bare.WithRecorder(rec))
	x.NoError(err)

	d := pdtest.NewEngine(t)
	sink := relatedSink(t, b, relations(t, d, relation.Options{}))
	s, done := streaming(t, b, ctx, sink.ResourceProjector(cmd0.Server.Guard(b.Policy)), "")

	// A Cell's identifier, held by a Robot.
	stray := pdid.New(pd.CellDomain)
	x.NoError(b.Watch.Transaction(ctx, "/test/Add", func(ctx context.Context) error {
		_, err := unminted.Robot().Add(ctx, app.RobotAddRequest_builder{Id: stray.Bytes(), Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "stray"}.Build())
		return err
	}))
	shown := pdid.New(pd.RobotDomain)
	b.added(t, ctx, shown, "shown")

	r, _ := imageOf(t, sentNext(t, s, done))
	x.Equal(shown.Bytes(), r.GetId())
	x.Empty(s.sent)
	asked := d.Take()
	x.Len(asked, 1)
	x.Equal(shown, asked[0].Items[0].Object)
}
