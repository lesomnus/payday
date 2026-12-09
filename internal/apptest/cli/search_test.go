package cli_test

import (
	"bytes"
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/search"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// `search reindex`, `search status` and `search remove` (payday#379), run as an
// operator runs them: from the deployment's configuration, on a database a
// server made, with pdtest's engine named in it.

// deployed is the configuration of a deployment whose engine is `e`, on a
// database with its tables and one robot.
func deployed(t *testing.T, e search.Engine) cmd.Config {
	t.Helper()
	x := require.New(t)
	ctx := t.Context()
	drv, dsn := pdtest.DB(t)
	c := cmd.Config{
		Db:    config.DbConfig{Driver: drv, Dsn: dsn},
		Watch: config.WatchConfig{Broker: config.BrokerMemory},

		AssetStores: flob.NewMemStores(),
	}
	if e != nil {
		c.Search = searchtest.Named(t, e)
	}

	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	defer s.Close()
	x.NoError(cli.Migrate(ctx, s))
	tenant, err := s.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "acme"}.Build())
	x.NoError(err)
	_, err = s.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: tenant.GetId()}.Build(), Alias: "arm-01",
	}.Build())
	x.NoError(err)
	return c
}

// run is `<app> search <args>` on `c`, and what it printed.
func run(t *testing.T, c cmd.Config, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	v := cli.NewCmdSearch(&c)
	v.Writer, v.ErrWriter = &out, &out
	err := v.Run(t.Context(), args)
	return out.String(), err
}

func TestTheSearchCommands(t *testing.T) {
	x := require.New(t)
	e := pdtest.NewSearchEngine(t)
	c := deployed(t, e)
	shape := search.ShapeOf(pd.SearchNames)

	out, err := run(t, c, "status")
	x.NoError(err)
	x.Contains(out, "index: shape ; this build's is "+shape)
	x.Regexp(`robot\s+1\s+0\n`, out)
	x.Contains(out, "queue: 2 lines due")

	out, err = run(t, c, "reindex")
	x.NoError(err)
	x.Contains(out, "swapped in an index of shape "+shape)
	x.Regexp(`robot\s+1\n`, out)
	x.Regexp(`tenant\s+1\n`, out)

	out, err = run(t, c, "status")
	x.NoError(err)
	x.Contains(out, "index: shape "+shape+", this build's")
	x.Regexp(`robot\s+1\s+1\n`, out)
	x.NotContains(out, "reindex:")

	_, err = run(t, c, "remove")
	x.ErrorContains(err, "say --yes")
	x.Len(e.Docs(), 2, "nothing removed without it")

	out, err = run(t, c, "remove", "--yes")
	x.NoError(err)
	x.Contains(out, "removed every index")
	out, err = run(t, c, "status")
	x.NoError(err)
	x.Contains(out, "index: none")
	x.Regexp(`robot\s+1\s+\?\n`, out)
}

func TestTheSearchCommandsWithAnEngineThatCannot(t *testing.T) {
	x := require.New(t)
	e := pdtest.NewSearchEngine(t)
	c := deployed(t, struct{ search.Engine }{e})

	_, err := run(t, c, "reindex")
	x.ErrorIs(err, search.ErrUnsupported)
	x.ErrorContains(err, "it is no search.Reindexer")
	_, err = run(t, c, "remove", "--yes")
	x.ErrorContains(err, "it is no search.IndexRemover")

	out, err := run(t, c, "status")
	x.NoError(err)
	x.Contains(out, "index: the engine cannot say what it was made for")
	x.Regexp(`robot\s+1\s+\?\n`, out)
	x.Contains(out, "documents: the engine cannot say")
}

func TestTheSearchCommandsWithNoEngine(t *testing.T) {
	c := deployed(t, nil)
	_, err := run(t, c, "status")
	require.ErrorContains(t, err, "this deployment names no search engine")
}
