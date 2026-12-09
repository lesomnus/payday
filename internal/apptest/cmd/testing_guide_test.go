package cmd_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The Go docs/guide/testing.md gives of relationships: its engine, run, and
// its walk, compiled. The walk is run by relation_coverage_test.go, which is
// this app's own spelling of the same thing.

// TestTheTestingGuidesEngine: the guide's first lines with pdtest.Engine, as
// it writes them -- a robot refused, its Get PermissionDenied, asked once.
func TestTheTestingGuidesEngine(t *testing.T) {
	x := pdtest.NewX(t)
	b, ctx := build(t)
	cell := b.cellIn(t, ctx, b.Tenant, "bay", nil)
	arm := pdid.Id(b.robotIn(t, ctx, "arm", cell.GetId()).GetId())
	walled, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)
	ctx = b.as(ctx)

	e := pdtest.NewEngine(t).Refuse(arm) // everything else is allowed
	g, err := pd.NewRelations(e, relation.Options{Entities: []string{"app.Robot", "app.Cell"}})
	x.NoError(err)
	walled = walled.WithRelations(g)

	_, err = walled.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: arm.Bytes()}.Build()}.Build())
	x.ErrCode(codes.PermissionDenied, err)
	x.Len(e.Items("app.Robot"), 1) // asked once, by key, before the row was looked for
}

// guideApp is the harness of the guide's section 1 under the names its walk
// is written with, over this app's: what an app has whatever it calls it.
type guideApp struct {
	*built
	WalledSink pd.Sink
}

// NewApp is the guide's harness: a database of this test's own, with the
// tenant and holder a caller needs, and the walled sink a stack stands on.
func NewApp(t *testing.T) guideApp {
	b, _ := build(t)
	rec := bare.Recorders{pd.Recorder(b.Contents), pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{}), pd.AccessRecorder()}
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(rec), bare.WithScope(pd.Wall()))
	require.NoError(t, err)
	return guideApp{built: b, WalledSink: sink.WithWatch(b.Watch)}
}

// Grpc is the server the app's serve.go builds, with its interceptors, the
// stack `stack` registered on it.
func (a guideApp) Grpc(t *testing.T, stack app.Server) *grpc.Server {
	a.Walled = stack
	return a.grpc(t)
}

func (a guideApp) As(ctx context.Context) context.Context { return a.travels(ctx) }

func (a guideApp) CountRows(ctx context.Context) (int, error) {
	return rowsIn(ctx, a.Db, a.Dialect)
}

func (a guideApp) RowOf(ctx context.Context, entity string) (pdtest.Row, bool, error) {
	return a.rowOf(ctx, entity)
}

// TestTheTestingGuidesWalk: the guide's walk, run as it is written. The
// stack is the guide's -- the gate on the walled sink and no layer of this
// app's -- so it is relation_coverage_test.go's walk with less in front.
func TestTheTestingGuidesWalk(t *testing.T) { coveredAsTheGuideWritesIt(t) }

// coveredAsTheGuideWritesIt is the guide's walk, word for word but for its
// name.

func coveredAsTheGuideWritesIt(t *testing.T) {
	pdtest.Covered(t, pdtest.Coverage{
		Engine: pdtest.NewEngine(t).RefuseAll(),
		Serve: func(t *testing.T, engine relation.Checker) pdtest.Served {
			a := NewApp(t)
			guard, err := pd.NewRelations(engine, relation.Options{Entities: []string{"*.*"}})
			require.NoError(t, err)
			stack, err := app.Build(a.WalledSink.WithRelations(guard) /* your layers, as serve.go stacks them */, pd.GateBuild(pd.GateAssets(a.Assets)))
			require.NoError(t, err)
			return pdtest.Served{
				Server: a.Grpc(t, stack), // the *grpc.Server serve.go builds, interceptors and all
				Guard:  guard,
				Caller: a.As,        // ctx -> ctx carrying an ordinary caller's credential
				Tenant: a.Tenant,    // that caller's tenant
				Rows:   a.CountRows, // every row of every table, the trail's too
				Row:    a.RowOf,     // optional: a row of an entity the caller can see, from your fixtures
			}
		},
		Except: except,
	})
}

// except is the guide's name for this app's exceptions.
var except = unwalked
