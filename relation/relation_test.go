package relation_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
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
	} {
		_, err := relation.New(relation.Func(allow), o, names(), nil)
		require.Error(t, err, "%+v", o)
	}
	_, err := relation.New(nil, relation.Options{Entities: []string{"app.Robot"}}, names(), nil)
	require.Error(t, err)

	g, err := relation.New(relation.Func(allow), relation.Options{Entities: []string{"app.*"}}, names(), nil)
	require.NoError(t, err)
	require.True(t, g.Asks("app.Robot"))
	require.True(t, g.Asks("app.Cell"))
	require.False(t, g.Asks("shared.Thing"))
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
	}), relation.Options{Entities: []string{"app.Robot"}, Log: quiet(), Skip: func(m string) bool { return m == "/app.RobotService/Skipped" }}, names(), nil)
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
	x.Equal("/app.RobotService/Get", calls[0].Method)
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
	hidden, err := anypb.New(wrapperspb.String("secret"))
	x.NoError(err)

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
		for _, v := range []proto.Message{q.Frame.Row, q.Frame.Caller.Row, q.Items[0].Previous, q.Items[0].Value} {
			m := v.ProtoReflect()
			if m.Has(m.Descriptor().Fields().ByName("secret")) || len(m.GetUnknown()) != 0 {
				return nil, errors.New("secret leaked")
			}
		}
		if len(q.Items[1].Value.(*anypb.Any).GetValue()) != 0 {
			return nil, errors.New("an encoded value was handed over")
		}
		q.Frame.Scope.Ids()[0] = pdid.Nil
		q.Frame.Grant.TenantIds()[0] = pdid.Nil
		q.Frame.Grant.Actions()[0] = "*"
		q.Items[0].Value.ProtoReflect().Set(row.Descriptor().Fields().ByName("name"), protoreflect.ValueOfString("changed"))
		return []bool{true, true}, nil
	}), relation.Options{Entities: []string{"*.*"}, Log: quiet()}, names(), map[protoreflect.FullName][]protoreflect.FieldNumber{"test.Row": {2}})
	x.NoError(err)

	_, err = g.Check(ctx, "/app.RobotService/Patch", []relation.Item{
		{Action: relation.Patch, Entity: "app.Robot", Object: pdid.New(robotDomain), Previous: row, Value: row},
		{Action: relation.Add, Entity: "app.Cell", Object: pdid.New(cellDomain), Value: hidden},
	})
	x.NoError(err)
	x.NotNil(seen.Frame.Caller)
	x.Equal(f.Tenant, f.Scope.Ids()[0])
	x.Equal(f.Tenant, f.Grant.TenantIds()[0])
	x.Equal("/app.Robot/Patch", f.Grant.Actions()[0])
	x.Equal("name", row.Get(row.Descriptor().Fields().ByName("name")).String())
	x.Equal("secret", row.Get(row.Descriptor().Fields().ByName("secret")).String())
	x.NotEmpty(row.GetUnknown())
	x.NotEmpty(hidden.GetValue())
}

func TestAReadCarriesItsRowOnlyWhenAskedTo(t *testing.T) {
	for _, values := range []bool{false, true} {
		var seen relation.Item
		g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) {
			seen = q.Items[0]
			return []bool{true}, nil
		}), relation.Options{Entities: []string{"app.Robot"}, Values: values, Log: quiet()}, names(), nil)
		require.NoError(t, err)
		row := wrapperspb.String("row")
		_, err = g.Check(identity(), "/app.RobotService/Get", []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain), Value: row, Previous: row}})
		require.NoError(t, err)
		require.Nil(t, seen.Previous, "a read has no previous row")
		if values {
			require.True(t, proto.Equal(row, seen.Value))
			require.NotSame(t, row, seen.Value)
		} else {
			require.Nil(t, seen.Value)
		}
	}
}

func TestDeadlineAndBoundedAbandonedCheckers(t *testing.T) {
	item := []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: pdid.New(robotDomain)}}
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		release := make(chan struct{})
		defer close(release)
		g, err := relation.New(relation.Func(func(context.Context, relation.Query) ([]bool, error) { <-release; return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Timeout: time.Second, Limit: 1, Log: quiet()}, names(), nil)
		x.NoError(err)
		start := time.Now()
		_, err = g.Check(identity(), "/app.RobotService/Get", item)
		x.Equal(codes.DeadlineExceeded, status.Code(err))
		x.Equal(time.Second, time.Since(start))
		_, err = g.Check(identity(), "/app.RobotService/Get", item)
		x.Equal(codes.ResourceExhausted, status.Code(err))
	})
	synctest.Test(t, func(t *testing.T) {
		g, err := relation.New(relation.Func(func(ctx context.Context, _ relation.Query) ([]bool, error) { <-ctx.Done(); return []bool{true}, nil }),
			relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), nil)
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
		{"status", codes.PermissionDenied},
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
			}), relation.Options{Entities: []string{"app.Robot"}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}, names(), nil)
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
		relation.Options{Entities: []string{"app.Robot"}, Log: quiet()}, names(), nil)
	require.NoError(t, err)
	_, err = g.Check(context.Background(), "/app.RobotService/Get", items)
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

// TestARefusedReadIsNotWarnedAbout: hiding a row is what a read with this
// on is for, and a Warn per hidden row would be a Warn per page.
func TestARefusedReadIsNotWarnedAbout(t *testing.T) {
	var logs bytes.Buffer
	g, err := relation.New(relation.Func(func(_ context.Context, q relation.Query) ([]bool, error) { return make([]bool, len(q.Items)), nil }),
		relation.Options{Entities: []string{"app.Robot"}, Log: slog.New(slog.NewJSONHandler(&logs, nil))}, names(), nil)
	require.NoError(t, err)

	robot := pdid.New(robotDomain)
	_, err = g.Check(identity(), "/app.RobotService/Get", []relation.Item{{Action: relation.Read, Entity: "app.Robot", Object: robot}})
	require.NoError(t, err)
	require.Empty(t, logs.String())

	_, err = g.Check(identity(), "/app.RobotService/Patch", []relation.Item{{Action: relation.Patch, Entity: "app.Robot", Object: robot, Value: wrapperspb.String("private-row-value")}})
	require.NoError(t, err)
	require.Contains(t, logs.String(), "relation refused")
	require.Contains(t, logs.String(), robot.String())
	require.Contains(t, logs.String(), `"action":"patch"`)
	require.NotContains(t, logs.String(), "private-row-value")
}
