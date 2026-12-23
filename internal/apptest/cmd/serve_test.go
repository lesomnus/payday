package cmd_test

import (
	"testing"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/lesomnus/payday/auth"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// TestTheAppIsWhatTheAppWrote is the CP2 checkpoint: the whole of this app's
// own wiring is cmd/config.go and cmd/serve.go, and this is it running.
//
// The question it answers is not "does it work" but "did anything actually
// move". An extraction that only turned code into configuration would show up
// here as a test that has to say as much as the code it replaced.
func TestTheAppIsWhatTheAppWrote(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()

	c := cmd.Config{
		Db: dbOf(t),
		// Named rather than defaulted, which is the one thing this app's
		// configuration is refused for saying nothing about; see
		// `config.WatchConfig`.
		Watch: config.WatchConfig{Broker: config.BrokerMemory},

		// Files kept in memory, which only code says; see `cmd.Config`.
		AssetStores: flob.NewMemStores(),
	}

	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })

	x.NoError(cli.Migrate(ctx, s))

	// The deployment puts the first tenant there, through the server the wall
	// was never installed on -- there is nobody to be inside a tenant yet.
	tenant, err := s.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "acme"}.Build())
	x.NoError(err)

	k, err := pdid.From(tenant.GetId())
	x.NoError(err)
	x.Equal(pd.TenantDomain, k.Domain(),
		"the minter came from the schema and nothing in this app wrote it")
}

// TestServes travels the whole path a request travels: the chain payday
// assembles, the codec, the status code turned into an error and back.
func TestServes(t *testing.T) {
	x := pdtest.NewX(t)
	ctx := t.Context()

	c := cmd.Config{
		Db: dbOf(t),
		// Named rather than defaulted, which is the one thing this app's
		// configuration is refused for saying nothing about; see
		// `config.WatchConfig`.
		Watch: config.WatchConfig{Broker: config.BrokerMemory},

		// Files kept in memory, which only code says; see `cmd.Config`.
		AssetStores: flob.NewMemStores(),
	}

	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NoError(cli.Migrate(ctx, s))
	s.Auth = auth.Plain()

	g, err := s.Grpc(ctx, c, pdtest.Logging(t))
	x.NoError(err)

	conn := pdtest.Serve(t, g)
	client := app.NewClient(conn)

	// Nobody vouched for this call, so the wall refuses it rather than serving
	// it as everybody. That it comes back through a real connection is the
	// point: an interceptor chain is not something a direct call travels.
	_, err = client.Tenant().Get(ctx, app.TenantGetByAlias("acme"))
	x.ErrCode(codes.Unauthenticated, err)
}

// TestAnAppThatNamesNoAuthenticatorIsNotServed: with nothing on [cmd.Server.Auth]
// there is no server, and what comes back says what to write.
func TestAnAppThatNamesNoAuthenticatorIsNotServed(t *testing.T) {
	x := pdtest.NewX(t)
	ctx := t.Context()

	c := cmd.Config{Db: dbOf(t), Watch: config.WatchConfig{Broker: config.BrokerMemory}, AssetStores: flob.NewMemStores()}
	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })

	g, err := s.Grpc(ctx, c)
	x.ErrorIs(err, auth.ErrNoHandler)
	x.Nil(g)
	x.Contains(err.Error(), "s.Auth = auth.Plain()")
}
