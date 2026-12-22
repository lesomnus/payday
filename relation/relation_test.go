package relation_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"runtime"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	robotDomain pdid.Domain = 7
	cellDomain  pdid.Domain = 10
)

// names is a table of two entities, one asked about and one not, typed
// unlike their messages so a type made from the entity's name is caught.
func names() relation.Names {
	return relation.NewNames(
		relation.Name{Entity: "app.Robot", Type: "robot_table", Domain: robotDomain, Formerly: []string{"droid"}, Edges: []relation.Edge{{Field: "cell", Entity: "app.Cell"}}},
		relation.Name{Entity: "app.Cell", Type: "cell_table", Domain: cellDomain},
	)
}

// eligible is every entity of [names]: the tests below that are not about
// which entities may be selected leave none out.
func eligible() []string { return names().Entities() }

func identity() context.Context {
	return frame.Into(context.Background(), frame.New(pdid.New(2), pdid.New(1), frame.Whole()))
}
func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

func allow(_ context.Context, q relation.Query) ([]bool, error) {
	out := make([]bool, len(q.Items))
	for i := range out {
		out[i] = true
	}
	return out, nil
}

func TestNewRefusesWhatWouldLeaveAnEntityUnasked(t *testing.T) {
	for _, o := range []relation.Options{
		{},
		{Entities: []string{"app.Missing"}},
		{Entities: []string{"app.*", "missing.*"}},
		{Entities: []string{"app.Robot"}, Timeout: -1},
		{Entities: []string{"app.Robot"}, Limit: -1},
		{Entities: []string{"app.Robot"}, Most: -1},
	} {
		_, err := relation.New(relation.Func(allow), o, names(), eligible(), nil)
		require.Error(t, err, "%+v", o)
	}
	_, err := relation.New(nil, relation.Options{Entities: []string{"app.Robot"}}, names(), eligible(), nil)
	require.Error(t, err)

	g, err := relation.New(relation.Func(allow), relation.Options{Entities: []string{"app.*"}}, names(), eligible(), nil)
	require.NoError(t, err)
	require.True(t, g.Decides(identity(), "/x", "app.Robot"))
	require.True(t, g.Decides(identity(), "/x", "app.Cell"))
	require.False(t, g.Decides(identity(), "/x", "shared.Thing"))
}

// TestOnlyAnEligibleEntityIsSelected: the name table holds every entity, and
// what a pattern selects from is the list New is given. A recording entity
// is in the one and not the other, so `*.*` passes over it and a pattern that
// names it alone matches nothing.
func TestOnlyAnEligibleEntityIsSelected(t *testing.T) {
	x := require.New(t)
	table := relation.NewNames(
		relation.Name{Entity: "app.Robot", Type: "robot", Domain: robotDomain},
		relation.Name{Entity: "app.Audit", Type: "audit", Domain: 3},
	)

	g, err := relation.New(relation.Func(allow), relation.Options{Entities: []string{"*.*"}}, table, []string{"app.Robot"}, nil)
	x.NoError(err)
	x.True(g.Decides(identity(), "/x", "app.Robot"))
	x.False(g.Decides(identity(), "/x", "app.Audit"), "a pattern selected an entity that is not eligible")

	for _, patterns := range [][]string{{"app.Audit"}, {"*.Audit"}} {
		_, err := relation.New(relation.Func(allow), relation.Options{Entities: patterns}, table, []string{"app.Robot"}, nil)
		x.Error(err, "%v", patterns)
	}

	// And an eligible entity the table has no type for is a caller's
	// mistake, said when the Guard is made rather than as an item that names
	// nothing.
	_, err = relation.New(relation.Func(allow), relation.Options{Entities: []string{"*.*"}}, table, []string{"app.Robot", "app.Missing"}, nil)
	x.Error(err)
}

// dispatched is the stream gRPC puts in the context of a call it dispatched,
// which is all grpc.Method reads.
type dispatched string

func (d dispatched) Method() string             { return string(d) }
func (dispatched) SetHeader(metadata.MD) error  { return nil }
func (dispatched) SendHeader(metadata.MD) error { return nil }
func (dispatched) SetTrailer(metadata.MD) error { return nil }

// TestTheOuterMethodIsTheOneDispatched: a Query carries the RPC gRPC
// dispatched as its Method and the operation that asked as By, and Skip is
// asked with the outer one -- so skipping a List skips that RPC, and not the
// List a Watch reads its snapshot through.
func TestTheOuterMethodIsTheOneDispatched(t *testing.T) {
	x := require.New(t)
	var calls []relation.Query
	var skipped []string
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		calls = append(calls, q)
		return allow(context.Background(), q)
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet(), Skip: func(m string) bool {
		skipped = append(skipped, m)
		return m == "/app.RobotService/List"
	}}, names(), eligible(), nil)
	x.NoError(err)
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}

	// In process: nothing was dispatched, so the operation is the method,
	// and a List it skips is skipped.
	_, err = g.Check(identity(), "/app.RobotService/List", item)
	x.NoError(err)
	x.Empty(calls, "a skipped List was asked about")

	// Under a Watch: the same List, asked about.
	watch := grpc.NewContextWithServerTransportStream(identity(), dispatched("/app.RobotService/Watch"))
	_, err = g.Check(watch, "/app.RobotService/List", item)
	x.NoError(err)
	x.Len(calls, 1)
	x.Equal("/app.RobotService/Watch", calls[0].Method)
	x.Equal("/app.RobotService/List", calls[0].By)
	x.Equal([]string{"/app.RobotService/List", "/app.RobotService/Watch"}, skipped, "Skip was asked with the operation rather than the RPC")
}

func TestNamesAreLookedUpByEntityAndByIdentifier(t *testing.T) {
	x := require.New(t)
	n := names()

	v, ok := n.Type("app.Robot")
	x.True(ok)
	x.Equal("robot_table", v)
	_, ok = n.Type("app.Missing")
	x.False(ok)

	v, ok = n.TypeOf(pdid.New(cellDomain))
	x.True(ok)
	x.Equal("cell_table", v)
	_, ok = n.TypeOf(pdid.New(99))
	x.False(ok)

	x.Equal([]string{"app.Cell", "app.Robot"}, n.Entities())
	x.Equal([]relation.Edge{{Field: "cell", Entity: "app.Cell"}}, n.Edges("app.Robot"))
	x.Equal([]string{"droid"}, n.Formerly("app.Robot"))

	// What it answers with is a copy: the table is the one every Guard reads.
	n.Edges("app.Robot")[0].Field = "changed"
	n.Formerly("app.Robot")[0] = "changed"
	n.Entities()[0] = "changed"
	x.Equal("cell", n.Edges("app.Robot")[0].Field)
	x.Equal("droid", n.Formerly("app.Robot")[0])
	x.Equal("app.Cell", n.Entities()[0])
}

func TestTheCheckerIsAskedOnlyWhatItIsAskedAbout(t *testing.T) {
	x := require.New(t)
	var calls []relation.Query
	g, err := relation.New(relation.Func(func(ctx context.Context, q relation.Query) ([]bool, error) {
		calls = append(calls, q)
		out := make([]bool, len(q.Items))
		for i, v := range q.Items {
			out[i] = v.Action == relation.Read
		}
		return out, nil
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet(), Skip: func(m string) bool { return m == "/app.RobotService/Skipped" }}, names(), eligible(), nil)
	x.NoError(err)

	robot, other, cell := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(cellDomain)
	items := []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot, Type: "made-up"},
		{Action: relation.Read, Entity: "app.Cell", Object: cell},
		{Action: relation.Patch, Entity: "app.Robot", Object: robot},
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Read, Entity: "app.Robot", Object: other},
	}

	allowed, err := g.Check(identity(), "/app.RobotService/Get", items)
	x.NoError(err)
	x.Equal([]bool{true, true, false, true, true}, allowed)
	x.Len(calls, 1, "one call for the whole of a response")
	x.Equal("/app.RobotService/Get", calls[0].Method, "called in process, the outer method is the operation")
	x.Equal("/app.RobotService/Get", calls[0].By)
	x.Len(calls[0].Items, 3, "an entity not asked about was put, or one (action, object) was put twice")
	for _, v := range calls[0].Items {
		x.Equal("app.Robot", v.Entity)
		x.Equal("robot_table", v.Type, "the type is the table's, whatever the caller said")
	}
	x.Equal("made-up", items[0].Type, "the caller's item was changed")

	// A method it skips, and a call with nothing it asks about, are allowed
	// without the Checker -- and without a frame, which nothing needs.
	for _, tt := range []struct {
		method string
		items  []relation.Item
	}{
		{"/app.RobotService/Skipped", items},
		{"/app.CellService/Get", items[1:2]},
		{"/app.RobotService/Get", nil},
	} {
		allowed, err := g.Check(context.Background(), tt.method, tt.items)
		x.NoError(err)
		x.Len(allowed, len(tt.items))
		for _, v := range allowed {
			x.True(v)
		}
	}
	x.Len(calls, 1, "the Checker was asked about what it is not asked about")
}

func TestACheckerSeesCopiesWithoutSecretsOrContextValues(t *testing.T) {
	x := require.New(t)
	field := func(name string, n int32) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(n), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()}
	}
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{Name: proto.String("relation_test.proto"), Package: proto.String("test"), Syntax: proto.String("proto3"), MessageType: []*descriptorpb.DescriptorProto{
		{Name: proto.String("Row"), Field: []*descriptorpb.FieldDescriptorProto{field("secret", 2), field("name", 4)}},
	}}, nil)
	x.NoError(err)
	row := dynamicpb.NewMessage(fd.Messages().Get(0))
	for _, name := range []protoreflect.Name{"secret", "name"} {
		row.Set(row.Descriptor().Fields().ByName(name), protoreflect.ValueOfString(string(name)))
	}
	row.SetUnknown([]byte{0xa0, 0x06, 0x01})
	cell := pdid.New(cellDomain)
	edges := []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}
	clears := []string{"cell"}

	f, _ := frame.From(identity())
	f.Row = row
	f.Caller = &frame.Principal{Actor: pdid.New(2), Row: row}
	f.Scope = frame.Only(f.Tenant)
	f.Grant = frame.Whole().In(f.Tenant).To("/app.Robot/Patch")
	ctx := metadata.NewIncomingContext(frame.Into(context.Background(), f), metadata.Pairs("authorization", "Bearer secret"))

	var seen relation.Query
	g, err := relation.New(relation.Func(func(ctx context.Context, q relation.Query) ([]bool, error) {
		seen = q
		if md, ok := metadata.FromIncomingContext(ctx); ok && len(md) > 0 {
			return nil, errors.New("credentials leaked")
		}
		if got, ok := frame.From(ctx); !ok || got != q.Frame {
			return nil, errors.New("the frame in the context is not the Query's")
		}
		for _, v := range []proto.Message{q.Frame.Row, q.Frame.Caller.Row} {
			m := v.ProtoReflect()
			if m.Has(m.Descriptor().Fields().ByName("secret")) || len(m.GetUnknown()) != 0 {
				return nil, errors.New("secret leaked")
			}
		}
		if q.Items[0].Edges[0].Type != "cell_table" {
			return nil, errors.New("an edge was handed over without its type")
		}
		q.Frame.Scope.Ids()[0] = pdid.Nil
		q.Frame.Grant.TenantIds()[0] = pdid.Nil
		q.Frame.Grant.Actions()[0] = "*"
		if len(q.Items[1].Cleared) != 1 || q.Items[1].Cleared[0] != "cell" {
			return nil, errors.New("what a write clears was not handed over")
		}
		q.Items[0].Edges[0].Object = pdid.Nil
		q.Items[1].Cleared[0] = "changed"
		return []bool{true, true, true}, nil
	}), relation.Options{Entities: []string{"*.*"}, Log: quiet()}, names(), eligible(), map[protoreflect.FullName][]protoreflect.FieldNumber{"test.Row": {2}})
	x.NoError(err)

	_, err = g.Check(ctx, "/app.RobotService/Patch", []relation.Item{
		{Action: relation.Patch, Entity: "app.Robot", Object: pdid.New(robotDomain), Edges: edges},
		{Action: relation.Patch, Entity: "app.Robot", Object: pdid.New(robotDomain), Cleared: clears},
		{Action: relation.Add, Entity: "app.Cell", Object: pdid.New(cellDomain)},
	})
	x.NoError(err)
	x.NotNil(seen.Frame.Caller)
	x.Equal(f.Tenant, f.Scope.Ids()[0])
	x.Equal(f.Tenant, f.Grant.TenantIds()[0])
	x.Equal("/app.Robot/Patch", f.Grant.Actions()[0])
	x.Equal("name", row.Get(row.Descriptor().Fields().ByName("name")).String())
	x.Equal("secret", row.Get(row.Descriptor().Fields().ByName("secret")).String())
	x.NotEmpty(row.GetUnknown())
	x.Equal(cell, edges[0].Object, "the Checker changed the caller's edges")
	x.Empty(edges[0].Type, "the caller's edges were written to")
	x.Equal([]string{"cell"}, clears, "the Checker changed what the caller's item clears")
}

// TestAReadSetsNoEdges: a read is decided by its identifier alone; edges a
// caller put in its item, set or cleared, are not handed over.
func TestAReadSetsNoEdges(t *testing.T) {
	var seen relation.Item
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		seen = q.Items[0]
		return []bool{true}, nil
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
	require.NoError(t, err)
	_, err = g.Check(identity(), "/app.RobotService/Get", []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: pdid.New(cellDomain)}}, Cleared: []string{"cell"}}})
	require.NoError(t, err)
	require.Nil(t, seen.Edges)
	require.Nil(t, seen.Cleared)
}

// TestTwoWritesUnderTwoParentsAreTwoQuestions: every row an AddMany mints is
// asked about as one object, pdid.None, each with the parent it is put under.
// One (action, object) is put to the Checker once -- but not when the edges
// differ, or the first item's parent answered for the rest.
func TestTwoWritesUnderTwoParentsAreTwoQuestions(t *testing.T) {
	x := require.New(t)
	allowed, refused := pdid.New(cellDomain), pdid.New(cellDomain)
	var seen relation.Query
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		seen = q
		out := make([]bool, len(q.Items))
		for i, v := range q.Items {
			out[i] = len(v.Edges) == 1 && v.Edges[0].Object == allowed
		}
		return out, nil
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	under := func(cell pdid.Id) relation.Item {
		return relation.Item{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}}
	}

	got, err := g.Check(identity(), "/app.RobotService/AddMany", []relation.Item{under(allowed), under(refused), under(allowed)})
	x.NoError(err)
	x.Equal([]bool{true, false, true}, got)
	x.Len(seen.Items, 2, "the same parent twice is one question, and two parents two")
}

// TestAWriteThatClearsIsAnotherQuestion: a Patch of one row that takes it
// out of its cell and one that does not are two questions -- an adapter asks
// the first more than the second -- and the same clear twice is one.
func TestAWriteThatClearsIsAnotherQuestion(t *testing.T) {
	x := require.New(t)
	var seen relation.Query
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		seen = q
		out := make([]bool, len(q.Items))
		for i, v := range q.Items {
			out[i] = len(v.Cleared) == 0
		}
		return out, nil
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	robot := pdid.New(robotDomain)
	patch := func(clears ...string) relation.Item {
		return relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot, Cleared: clears}
	}

	got, err := g.Check(identity(), "/app.RobotService/Patch", []relation.Item{patch(), patch("cell"), patch(), patch("cell")})
	x.NoError(err)
	x.Equal([]bool{true, false, true, false}, got, "the item that clears nothing answered for the one that clears")
	x.Len(seen.Items, 2, "the same clear twice is one question, and two clears two")
	x.Nil(seen.Items[0].Cleared)
	x.Equal([]string{"cell"}, seen.Items[1].Cleared)
}

// lister is a Checker that is also a Lister.
type lister struct {
	relation.Func
	readable func(context.Context, relation.Listing) ([]pdid.Id, bool, error)
}

func (l lister) Readable(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
	return l.readable(ctx, q)
}

// TestReadableIsAskedAsACheckIs: a Lister is asked inside the protections a
// Checker is, answers ids or all, is held to Most, and is not asked about an
// entity nobody selected or a call Skip says yes to. Without one, a List that
// names no rows is refused the same way for everybody.
func TestReadableIsAskedAsACheckIs(t *testing.T) {
	x := require.New(t)
	robot := pdid.New(robotDomain)
	var seen []relation.Listing
	answer := func(context.Context, relation.Listing) ([]pdid.Id, bool, error) { return []pdid.Id{robot}, false, nil }
	l := lister{Func: relation.Func(allow), readable: func(ctx context.Context, q relation.Listing) ([]pdid.Id, bool, error) {
		seen = append(seen, q)
		if md, ok := metadata.FromIncomingContext(ctx); ok && len(md) > 0 {
			return nil, false, errors.New("credentials leaked")
		}
		return answer(ctx, q)
	}}
	g, err := relation.New(l, relation.Options{Entities: []string{"app.Robot"}, Most: 2, Log: quiet(), Skip: func(m string) bool { return m == "/app.RobotService/Skipped" }}, names(), eligible(), nil)
	x.NoError(err)

	ctx := metadata.NewIncomingContext(identity(), metadata.Pairs("authorization", "Bearer secret"))
	ids, all, err := g.Readable(ctx, "/app.RobotService/List", "app.Robot")
	x.NoError(err)
	x.False(all)
	x.Equal([]pdid.Id{robot}, ids)
	x.Len(seen, 1)
	x.Equal(relation.Listing{Frame: seen[0].Frame, Method: "/app.RobotService/List", By: "/app.RobotService/List", Entity: "app.Robot", Type: "robot_table", Most: 2}, seen[0])

	for _, tt := range []struct{ by, entity string }{{"/app.RobotService/Skipped", "app.Robot"}, {"/app.CellService/List", "app.Cell"}} {
		ids, all, err := g.Readable(context.Background(), tt.by, tt.entity)
		x.NoError(err)
		x.True(all)
		x.Nil(ids)
	}
	x.Len(seen, 1, "asked about what it is not asked about")

	answer = func(context.Context, relation.Listing) ([]pdid.Id, bool, error) {
		return []pdid.Id{pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)}, false, nil
	}
	_, _, err = g.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.Equal(codes.FailedPrecondition, status.Code(err))
	x.Equal(pderr.TooManyReadable, pderr.ReasonOf(err))
	answer = func(context.Context, relation.Listing) ([]pdid.Id, bool, error) { return make([]pdid.Id, 3), true, nil }
	_, all, err = g.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.NoError(err)
	x.True(all, "all is not held to Most")

	for _, fail := range []func(context.Context, relation.Listing) ([]pdid.Id, bool, error){
		func(context.Context, relation.Listing) ([]pdid.Id, bool, error) {
			return nil, true, status.Error(codes.NotFound, "x")
		},
		func(context.Context, relation.Listing) ([]pdid.Id, bool, error) { panic("x") },
	} {
		answer = fail
		ids, all, err := g.Readable(identity(), "/app.RobotService/List", "app.Robot")
		x.Equal(codes.Unavailable, status.Code(err))
		x.False(all)
		x.Nil(ids)
	}
	_, _, err = g.Readable(context.Background(), "/app.RobotService/List", "app.Robot")
	x.Equal(codes.Unauthenticated, status.Code(err))

	plain, err := relation.New(relation.Func(allow), relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	_, _, err = plain.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.Equal(codes.Unimplemented, status.Code(err))
	_, all, err = plain.Readable(identity(), "/app.CellService/List", "app.Cell")
	x.NoError(err)
	x.True(all)
}

func TestReadableTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, err := relation.New(lister{Func: relation.Func(allow), readable: func(ctx context.Context, _ relation.Listing) ([]pdid.Id, bool, error) {
			<-ctx.Done()
			return nil, true, nil
		}}, relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Second, Log: quiet()}, names(), eligible(), nil)
		require.NoError(t, err)
		_, all, err := g.Readable(identity(), "/app.RobotService/List", "app.Robot")
		require.Equal(t, codes.DeadlineExceeded, status.Code(err))
		require.False(t, all)
	})
}

// carrying is a file of two messages named as the table's entities: a robot
// with a single edge to a cell and a list edge to cells.
func carrying(t *testing.T) (robot, cell protoreflect.MessageDescriptor) {
	t.Helper()
	opt := func(name string, n int32, typ descriptorpb.FieldDescriptorProto_Type, msg string, list bool) *descriptorpb.FieldDescriptorProto {
		f := &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(n), Type: typ.Enum()}
		if msg != "" {
			f.TypeName = proto.String(msg)
		}
		if list {
			f.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
		}
		return f
	}
	bytes, str, msg := descriptorpb.FieldDescriptorProto_TYPE_BYTES, descriptorpb.FieldDescriptorProto_TYPE_STRING, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	fd, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{Name: proto.String("carrying.proto"), Package: proto.String("app"), Syntax: proto.String("proto3"), MessageType: []*descriptorpb.DescriptorProto{
		{Name: proto.String("Robot"), Field: []*descriptorpb.FieldDescriptorProto{opt("id", 1, bytes, "", false), opt("name", 2, str, "", false), opt("cell", 3, msg, ".app.Cell", false), opt("cells", 4, msg, ".app.Cell", true)}},
		{Name: proto.String("Cell"), Field: []*descriptorpb.FieldDescriptorProto{opt("id", 1, bytes, "", false), opt("name", 2, str, "", false)}},
	}}, nil)
	require.NoError(t, err)
	return fd.Messages().Get(0), fd.Messages().Get(1)
}

// TestCarriedRowsAreHiddenAsTheWallHidesThem: a refused row of a single edge
// is its reference; a refused row of a list edge is left out, as the server
// behind leaves out a child the wall hides. The top row is not asked about;
// a reference already is not; an entity the call decided is not. One Check.
func TestCarriedRowsAreHiddenAsTheWallHidesThem(t *testing.T) {
	x := require.New(t)
	rd, cd := carrying(t)
	ids := map[string]pdid.Id{"top": pdid.New(robotDomain), "a": pdid.New(cellDomain), "b": pdid.New(cellDomain), "c": pdid.New(cellDomain), "ref": pdid.New(cellDomain)}
	cell := func(id pdid.Id, name string) *dynamicpb.Message {
		m := dynamicpb.NewMessage(cd)
		m.Set(cd.Fields().ByName("id"), protoreflect.ValueOfBytes(id.Bytes()))
		if name != "" {
			m.Set(cd.Fields().ByName("name"), protoreflect.ValueOfString(name))
		}
		return m
	}
	build := func() *dynamicpb.Message {
		m := dynamicpb.NewMessage(rd)
		m.Set(rd.Fields().ByName("id"), protoreflect.ValueOfBytes(ids["top"].Bytes()))
		m.Set(rd.Fields().ByName("cell"), protoreflect.ValueOfMessage(cell(ids["a"], "a")))
		l := m.Mutable(rd.Fields().ByName("cells")).List()
		for _, k := range []string{"b", "c", "ref"} {
			name := k
			if k == "ref" {
				name = ""
			}
			l.Append(protoreflect.ValueOfMessage(cell(ids[k], name)))
		}
		return m
	}

	var calls []relation.Query
	refused := map[pdid.Id]bool{ids["a"]: true, ids["b"]: true}
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
		calls = append(calls, q)
		out := make([]bool, len(q.Items))
		for i, v := range q.Items {
			out[i] = !refused[v.Object]
		}
		return out, nil
	}), relation.Options{Entities: []string{"app.*"}, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)

	m := build()
	x.NoError(g.Carried(identity(), "/app.RobotService/Get", m))
	x.Len(calls, 1)
	asked := []pdid.Id{}
	for _, v := range calls[0].Items {
		asked = append(asked, v.Object)
	}
	x.ElementsMatch([]pdid.Id{ids["a"], ids["b"], ids["c"], ids["ref"]}, asked, "the top row, or the wrong rows, were asked about")

	x.True(proto.Equal(cell(ids["a"], ""), m.Get(rd.Fields().ByName("cell")).Message().Interface()), "a refused single edge is not its reference")
	l := m.Get(rd.Fields().ByName("cells")).List()
	x.Equal(2, l.Len(), "a refused child of a list edge was left in")
	x.Equal(ids["c"].Bytes(), l.Get(0).Message().Get(cd.Fields().ByName("id")).Bytes())
	x.Equal(ids["ref"].Bytes(), l.Get(1).Message().Get(cd.Fields().ByName("id")).Bytes())

	// A row whose key is no identifier of its entity cannot be named to the
	// engine, and is hidden as a refused one is, without asking: a uuid no
	// Minter made, and an identifier of another entity's.
	calls = nil
	refused = map[pdid.Id]bool{}
	m = build()
	plain := uuid.New()
	m.Get(rd.Fields().ByName("cell")).Message().Set(cd.Fields().ByName("id"), protoreflect.ValueOfBytes(plain[:]))
	m.Get(rd.Fields().ByName("cells")).List().Get(0).Message().Set(cd.Fields().ByName("id"), protoreflect.ValueOfBytes(pdid.New(robotDomain).Bytes()))
	x.NoError(g.Carried(identity(), "/app.RobotService/Get", m))
	x.Equal(plain[:], m.Get(rd.Fields().ByName("cell")).Message().Get(cd.Fields().ByName("id")).Bytes())
	x.False(m.Get(rd.Fields().ByName("cell")).Message().Has(cd.Fields().ByName("name")), "a row with no identifier was shown")
	x.Equal(2, m.Get(rd.Fields().ByName("cells")).List().Len(), "a child of another entity's identifier was shown")
	x.Len(calls, 1)
	x.Len(calls[0].Items, 2)

	// A row under the identifier of no row -- written around payday's
	// minter, and loaded by a `with` with no predicate -- is not asked
	// about, and not shown, whatever the engine would say.
	calls = nil
	m = build()
	none := pdid.None(cellDomain)
	m.Get(rd.Fields().ByName("cell")).Message().Set(cd.Fields().ByName("id"), protoreflect.ValueOfBytes(none.Bytes()))
	m.Get(rd.Fields().ByName("cells")).List().Get(1).Message().Set(cd.Fields().ByName("id"), protoreflect.ValueOfBytes(none.Bytes()))
	x.NoError(g.Carried(identity(), "/app.RobotService/Get", m))
	x.False(m.Get(rd.Fields().ByName("cell")).Message().Has(cd.Fields().ByName("name")), "a row under None was shown")
	x.Equal(2, m.Get(rd.Fields().ByName("cells")).List().Len(), "a child under None was shown")
	for _, q := range calls {
		for _, v := range q.Items {
			x.NotEqual(none, v.Object, "None was asked about")
		}
	}

	// And a call Skip says yes to hides nothing.
	skipping, err := relation.New(relation.Func(allow), relation.Options{Entities: []string{"app.*"}, Log: quiet(), Skip: func(string) bool { return true }}, names(), eligible(), nil)
	x.NoError(err)
	m = build()
	x.NoError(skipping.Carried(identity(), "/app.RobotService/Get", m))
	x.Equal(3, m.Get(rd.Fields().ByName("cells")).List().Len())
}

// TestIdentifiesHoldsAKeyToItsEntity: a key is an object of an entity only
// as a payday identifier of that entity's domain; and a Lister's answer is
// held to it, since what the Guard cannot name could not have been asked
// about.
func TestIdentifiesHoldsAKeyToItsEntity(t *testing.T) {
	x := require.New(t)
	robot := pdid.New(robotDomain)
	plain := uuid.New()
	g, err := relation.New(lister{Func: relation.Func(allow), readable: func(context.Context, relation.Listing) ([]pdid.Id, bool, error) {
		return []pdid.Id{robot, pdid.Id(plain), pdid.New(cellDomain)}, false, nil
	}}, relation.Options{Entities: []string{"app.*"}, Log: quiet()}, names(), eligible(), nil)
	x.NoError(err)
	_, ok := g.Identifies("app.Robot", robot.Bytes())
	x.True(ok)
	_, ok = g.Identifies("app.Cell", robot.Bytes())
	x.False(ok, "an identifier of another entity's domain")
	_, ok = g.Identifies("app.Robot", plain[:])
	x.False(ok, "a uuid no Minter made")
	x.True(g.Decides(identity(), "/app.RobotService/Get", "app.Robot"))
	x.False(g.Decides(identity(), "/app.ThingService/Get", "app.Thing"))

	ids, all, err := g.Readable(identity(), "/app.RobotService/List", "app.Robot")
	x.NoError(err)
	x.False(all)
	x.Equal([]pdid.Id{robot}, ids, "a Lister's id the Guard cannot name was kept")
}

func TestDeadlineAndBoundedAbandonedCheckers(t *testing.T) {
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		release := make(chan struct{})
		defer close(release)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { <-release; return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Second, Limit: 1, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)
		start := time.Now()
		_, err = g.Check(identity(), "/app.RobotService/Get", item)
		x.Equal(codes.DeadlineExceeded, status.Code(err))
		x.Equal(time.Second, time.Since(start))
		_, err = g.Check(identity(), "/app.RobotService/Get", item)
		x.Equal(codes.Unavailable, status.Code(err))
	})
	synctest.Test(t, func(t *testing.T) {
		g, err := relation.New(relation.Func(func(ctx context.Context, _ relation.Query) ([]bool, error) { <-ctx.Done(); return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(identity(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err = g.Check(ctx, "/app.RobotService/Get", item)
		require.Equal(t, codes.DeadlineExceeded, status.Code(err))
		require.Equal(t, 50*time.Millisecond, time.Since(start))
	})
}

func TestAFailureIsNeverAnAnswer(t *testing.T) {
	items := []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)},
		{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)},
	}
	for _, tt := range []struct {
		kind string
		want codes.Code
	}{
		// A status is not the call's answer: a NotFound would hide a row
		// rather than fail the call.
		{"status", codes.Unavailable},
		{"not found", codes.Unavailable},
		{"error", codes.Unavailable},
		{"panic", codes.Unavailable},
		{"short", codes.Unavailable},
		{"empty", codes.Unavailable},
		{"long", codes.Unavailable},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			var logs bytes.Buffer
			g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) {
				switch tt.kind {
				case "status":
					return nil, status.Error(codes.PermissionDenied, "private-checker-text")
				case "not found":
					return nil, status.Error(codes.NotFound, "private-checker-text")
				case "panic":
					panic("private-checker-text")
				case "short":
					return []bool{true}, nil
				case "empty":
					return nil, nil
				case "long":
					return []bool{true, true, true}, nil
				default:
					return nil, errors.New("private-checker-text")
				}
			}), relation.Options{Entities: []string{"app.Robot"}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}, names(), eligible(), nil)
			require.NoError(t, err)
			allowed, err := g.Check(identity(), "/app.RobotService/List", items)
			require.Equal(t, tt.want, status.Code(err))
			require.Nil(t, allowed)
			require.Contains(t, logs.String(), "relation check failed")
			require.Contains(t, logs.String(), "/app.RobotService/List")
			require.NotContains(t, logs.String(), "private-checker-text")
		})
	}

	g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) {
		t.Error("unframed checker ran")
		return nil, nil
	}),
		relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
	require.NoError(t, err)
	_, err = g.Check(context.Background(), "/app.RobotService/Get", items)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

// TestOnlyARefusalAnsweredIsWarnedAbout: hiding a row is what a read with
// this on is for, and a Warn per hidden row would be a Warn per page. A write
// Check refuses is not always what the caller is told -- beside a refused
// read it is answered as a refused read -- so Check warns of none, and
// Refused, which is the answer, does.
func TestOnlyARefusalAnsweredIsWarnedAbout(t *testing.T) {
	var logs bytes.Buffer
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) { return make([]bool, len(q.Items)), nil }),
		relation.Options{Entities: []string{"app.Robot"}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}, names(), eligible(), nil)
	require.NoError(t, err)

	robot := pdid.New(robotDomain)
	_, err = g.Check(identity(), "/app.RobotService/Patch", []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}, {Action: relation.Patch, Entity: "app.Robot", Object: robot}})
	require.NoError(t, err)
	require.Empty(t, logs.String())

	err = g.Refused(identity(), "/app.RobotService/Patch", relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: robot})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Equal(t, "relations: this caller may not make this write", status.Convert(err).Message())
	require.Contains(t, logs.String(), "relation refused")
	require.Contains(t, logs.String(), robot.String())
	require.Contains(t, logs.String(), `"action":"patch"`)
}

// TestARefusedReadIsItsOwnAnswerAndIsNotLogged: a refused read is
// PermissionDenied in one message that is not the write's -- a caller told it
// may not write can read the row, one told it may not read learns nothing --
// and nothing is logged of it. IsUnread knows it from every other
// PermissionDenied, the write's included, and from NotFound.
func TestARefusedReadIsItsOwnAnswerAndIsNotLogged(t *testing.T) {
	var logs bytes.Buffer
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) { return make([]bool, len(q.Items)), nil }),
		relation.Options{Entities: []string{"app.Robot"}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}, names(), eligible(), nil)
	require.NoError(t, err)

	err = g.Unread()
	require.True(t, proto.Equal(status.New(codes.PermissionDenied, "relations: this caller may not read this").Proto(), status.Convert(err).Proto()), "%v", err)
	require.True(t, relation.IsUnread(err))
	require.Empty(t, logs.String())

	refused := g.Refused(identity(), "/app.RobotService/Patch", relation.Item{Action: relation.Patch, Entity: "app.Robot", Object: pdid.New(robotDomain)})
	require.NotEqual(t, status.Convert(refused).Message(), status.Convert(err).Message())
	require.False(t, relation.IsUnread(refused))
	require.False(t, relation.IsUnread(status.Error(codes.PermissionDenied, "something else")))
	require.False(t, relation.IsUnread(status.Error(codes.NotFound, "relations: this caller may not read this")))
	require.False(t, relation.IsUnread(nil))
	require.False(t, relation.IsUnread(errors.New("relations: this caller may not read this")))
}

// TestAStreamsChecksHaveSlotsOfTheirOwnAndWait: with every slot of Check
// taken, Streamed is answered, and the reverse; with every slot of its own
// taken, Streamed waits, within the timeout, for a call that finishes and
// gives its slot back.
func TestAStreamsChecksHaveSlotsOfTheirOwnAndWait(t *testing.T) {
	const by = "/app.RobotService/Get"
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		sinks := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
		streams := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
		release, sink := make(chan struct{}), make(chan struct{})
		defer close(sink)
		// The sink's calls are held until the end; the stream's until release.
		held := relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
			if q.Items[0].Object == sinks[0].Object {
				<-sink
			} else {
				<-release
			}
			return []bool{true}, nil
		})
		g, err := relation.New(held, relation.Options{Entities: []string{"app.Robot"}, Timeout: 10 * time.Second, Limit: 1, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)

		// The sink's one slot, taken and kept: Check is abandoned at its
		// timeout, and its Checker keeps the slot until it returns.
		_, err = g.Check(identity(), by, sinks)
		x.Equal(codes.DeadlineExceeded, status.Code(err))
		_, err = g.Check(identity(), by, sinks)
		x.Equal(codes.Unavailable, status.Code(err), "Check fails fast, as it did")

		// The stream's are another pool.
		done := make(chan error, 2)
		go func() { _, err := g.Streamed(identity(), by, streams); done <- err }()
		synctest.Wait()

		// Its one slot taken, the next waits -- within the timeout.
		go func() { _, err := g.Streamed(identity(), by, streams); done <- err }()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("answered while it should wait: %v", err)
		default:
		}

		// A finishing call gives its slot back, and the one waiting is
		// answered.
		close(release)
		x.NoError(<-done)
		x.NoError(<-done)
	})
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
		release := make(chan struct{})
		defer close(release)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { <-release; return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Hour, Limit: 1, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)

		go func() { _, _ = g.Streamed(identity(), by, item) }()
		synctest.Wait()

		// The subscriber goes away while waiting: answered at once.
		ctx, cancel := context.WithCancel(identity())
		waiting := make(chan error, 1)
		go func() { _, err := g.Streamed(ctx, by, item); waiting <- err }()
		synctest.Wait()
		start := time.Now()
		cancel()
		x.Equal(codes.Canceled, status.Code(<-waiting))
		x.Zero(time.Since(start))
	})
}

// TestAWaitAbandonedLeavesNoSlotTaken: a Streamed whose context ended while
// it waited takes nothing, so once the call holding the one slot returns, the
// next is answered.
func TestAWaitAbandonedLeavesNoSlotTaken(t *testing.T) {
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	const by = "/app.RobotService/Get"
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		release := make(chan struct{}, 1)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { <-release; return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Hour, Limit: 1, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)

		first := make(chan error, 1)
		go func() { _, err := g.Streamed(identity(), by, item); first <- err }()
		synctest.Wait()
		for range 3 {
			ctx, cancel := context.WithCancel(identity())
			waiting := make(chan error, 1)
			go func() { _, err := g.Streamed(ctx, by, item); waiting <- err }()
			synctest.Wait()
			cancel()
			x.Equal(codes.Canceled, status.Code(<-waiting))
		}
		release <- struct{}{}
		x.NoError(<-first)

		release <- struct{}{}
		allowed, err := g.Streamed(identity(), by, item)
		x.NoError(err)
		x.Equal([]bool{true}, allowed)
	})
}

// TestAStreamCheckThatCannotGetASlotIsRefusedAfterTheTimeout: a Checker
// that never returns -- one that ignores cancellation keeps its slot until it
// does -- holds every slot of the stream's; the next Streamed waits the
// timeout and is refused Unavailable, rather than waiting for ever. The
// worst case of one call: a timeout waiting, then a timeout asking.
func TestAStreamCheckThatCannotGetASlotIsRefusedAfterTheTimeout(t *testing.T) {
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	const by = "/app.RobotService/Get"
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		never := make(chan struct{})
		defer close(never)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { <-never; return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Second, Limit: 1, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)

		start := time.Now()
		_, err = g.Streamed(identity(), by, item)
		x.Equal(codes.DeadlineExceeded, status.Code(err))
		x.Equal(time.Second, time.Since(start))

		for range 3 {
			start = time.Now()
			_, err = g.Streamed(identity(), by, item)
			x.Equal(codes.Unavailable, status.Code(err))
			x.Equal("relation checker is busy", status.Convert(err).Message())
			x.Equal(time.Second, time.Since(start))
		}
	})
}

// TestACheckerThatEndsWithoutAnsweringIsUnavailable, through Check and
// Streamed: a Checker that ends by runtime.Goexit gave no answer, and the
// call is Unavailable -- where it was read as no error, and the answer it
// never set was indexed, a panic.
func TestACheckerThatEndsWithoutAnsweringIsUnavailable(t *testing.T) {
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { runtime.Goexit(); return nil, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), eligible(), nil)
		x.NoError(err)
		for _, ask := range []func(context.Context, string, []relation.Item) ([]bool, error){g.Check, g.Streamed} {
			allowed, err := ask(identity(), "/app.RobotService/Get", item)
			x.Equal(codes.Unavailable, status.Code(err))
			x.Nil(allowed)
		}
	})
}
