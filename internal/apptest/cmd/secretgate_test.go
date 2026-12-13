package cmd_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/core"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// A stack with a gate answers no secret, and nothing in its list of layers has
// to say so: the gate stacks the Secret layer directly beneath itself. The
// tests of secret_test.go run on the stack `cmd.Build` makes, which names no
// Secret layer either; this one is the smallest stack a caller is served
// through -- the sink, the app's own layer and the gate -- with a layer of a
// test's between them that reads what it is answered.

// TestAGatedStackAnswersNoSecretWithNoLayerNamingIt: a Get that asks for the
// secret by name, a List, a row an edge was read with, an RPC of the app's
// own, and the same stack put on a transaction answer none. A layer beneath
// the gate reads it as stored, and so does the stack with no gate.
func TestAGatedStackAnswersNoSecretWithNoLayerNamingIt(t *testing.T) {
	b, ctx := build(t)

	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(b.Contents)), bare.WithScope(pd.Wall()))
	require.NoError(t, err)

	beneath := &[]byte{}
	stack, err := app.Build(sink.WithWatch(b.Watch),
		core.Build(b.Drv, b.Contents),
		app.BuilderFunc(func(next app.Server) (app.Server, error) {
			return secretReader{app.NewOverlay(next), beneath}, nil
		}),
		gateBuild())
	require.NoError(t, err)

	secret := []byte("hunter2")
	var refs []*app.RobotRef
	for _, alias := range []string{"arm-01", "arm-02"} {
		v, err := stack.Robot().Add(b.as(ctx), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant[:]}.Build(),
			Alias:  alias,
			Secret: secret,
		}.Build())
		require.NoError(t, err)
		require.Empty(t, v.GetSecret(), "an Add echoed the secret back")
		refs = append(refs, v.Ref())
	}

	every := app.RobotSelect_builder{All: z.Ptr(true), Secret: z.Ptr(true)}.Build()
	get := app.RobotGetRequest_builder{Ref: refs[0], Select: every}.Build()

	t.Run("a Get, and the layer beneath the gate", func(t *testing.T) {
		x := require.New(t)
		*beneath = nil
		got, err := stack.Robot().Get(b.as(ctx), get)
		x.NoError(err)
		x.Equal("arm-01", got.GetAlias(), "the rest of the row came back")
		x.Empty(got.GetSecret(), "a Get answered with the secret")
		x.Equal(secret, *beneath, "a layer beneath the gate did not read the secret as stored")
	})
	t.Run("a List", func(t *testing.T) {
		x := require.New(t)
		vs, err := stack.Robot().List(b.as(ctx), app.RobotListRequest_builder{}.Build())
		x.NoError(err)
		x.Len(vs.GetItems(), 2)
		for _, v := range vs.GetItems() {
			x.Empty(v.GetSecret(), "a List item carried the secret")
		}
	})
	t.Run("a row an edge was read with", func(t *testing.T) {
		x := require.New(t)
		v, err := stack.Pairing().Add(b.as(ctx), app.PairingAddRequest_builder{Lead: refs[0], Follow: refs[1]}.Build())
		x.NoError(err)
		got, err := stack.Pairing().Get(b.as(ctx), app.PairingGetRequest_builder{
			Ref:    app.PairingRef_builder{Id: v.GetId()}.Build(),
			Select: app.PairingSelect_builder{All: z.Ptr(true), Lead: every, Follow: every}.Build(),
		}.Build())
		x.NoError(err)
		x.Equal("arm-01", got.GetLead().GetAlias(), "the edge was not read, so this proves nothing")
		x.Empty(got.GetLead().GetSecret())
		x.Empty(got.GetFollow().GetSecret())
	})
	t.Run("an RPC of the app's own", func(t *testing.T) {
		x := require.New(t)
		got, err := stack.Robot().Survey(b.as(ctx), refs[0])
		x.NoError(err)
		x.Equal("arm-01", got.GetFirst().GetRobot().GetAlias(), "the robot is not in the answer, so this proves nothing")
		x.Empty(got.GetFirst().GetRobot().GetSecret(), "the app's own RPC answered with the secret")
	})
	t.Run("on a transaction", func(t *testing.T) {
		x := require.New(t)
		drv, tx, err := dialect.BeginTx(ctx, b.Drv)
		x.NoError(err)
		defer tx.Rollback()
		s, err := enttx.Rebind(stack, drv)
		x.NoError(err)

		*beneath = nil
		got, err := s.Robot().Get(b.as(ctx), get)
		x.NoError(err)
		x.Equal("arm-01", got.GetAlias())
		x.Empty(got.GetSecret(), "a Get on a transaction answered with the secret")
		x.Equal(secret, *beneath, "the layer beneath the gate was not on the transaction")
	})
	t.Run("the stack with no gate", func(t *testing.T) {
		x := require.New(t)
		got, err := b.Ungated.Robot().Get(ctx, get)
		x.NoError(err)
		x.Equal(secret, got.GetSecret(), "the deployment's own stack did not read the secret")
	})
}

// secretReader is a layer of a test's, stacked beneath the gate: it keeps
// the secret of each robot a Get answers it with, as one that verifies a
// secret would read it.
type secretReader struct {
	app.Overlay
	read *[]byte
}

func (s secretReader) Robot() app.RobotServiceServer {
	return secretReaderRobot{s.Next().Robot(), s.read}
}

func (s secretReader) WithDriver(drv dialect.Driver) (app.Server, error) {
	next, err := enttx.Rebind(s.Next(), drv)
	if err != nil {
		return nil, err
	}

	return secretReader{app.NewOverlay(next), s.read}, nil
}

type secretReaderRobot struct {
	app.RobotServiceServer
	read *[]byte
}

func (s secretReaderRobot) Get(ctx context.Context, req *app.RobotGetRequest) (*app.Robot, error) {
	v, err := s.RobotServiceServer.Get(ctx, req)
	*s.read = bytes.Clone(v.GetSecret())
	return v, err
}
