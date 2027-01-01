package config_test

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/lesomnus/xli/cfg"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/brokerpg"
	"github.com/lesomnus/payday/watch"
)

// Every block that checks a value of its own is one the loader asks.
var (
	_ cfg.Validator = config.ServerConfig{}
	_ cfg.Validator = config.DbConfig{}
	_ cfg.Validator = config.WatchConfig{}
	_ cfg.Validator = config.SpinConfig{}
	_ cfg.Validator = config.AuditConfig{}
	_ cfg.Validator = config.AssetsConfig{}
)

// blocks is each of them as an app embeds it, and built is what builds
// something from one.
type blocks struct {
	Server config.ServerConfig `yaml:"server"`
	Db     config.DbConfig     `yaml:"db"`
	Watch  config.WatchConfig  `yaml:"watch"`
	Spin   config.SpinConfig   `yaml:"spin"`
	Audit  config.AuditConfig  `yaml:"audit"`
	Assets config.AssetsConfig `yaml:"assets"`
}

var built = map[string]func(ctx context.Context, c blocks) error{
	"server": func(_ context.Context, c blocks) error { _, err := c.Server.GrpcOptions(); return err },
	"db":     func(ctx context.Context, c blocks) error { _, _, err := c.Db.Open(ctx); return err },
	"watch":  func(ctx context.Context, c blocks) error { _, err := c.Watch.Build(ctx, c.Db); return err },
	"spin":   func(ctx context.Context, c blocks) error { _, err := c.Spin.Build(ctx, c.Db); return err },
	"audit":  func(_ context.Context, c blocks) error { _, err := c.Audit.Policy(); return err },
	"assets": func(_ context.Context, c blocks) error { _, err := c.Assets.Store(); return err },
}

// TestAValueABlockCannotDoIsRefused: each is refused as the configuration is
// loaded, and by what is built from the block when nothing loaded it, in the
// same words -- the key, the value and what to write instead.
func TestAValueABlockCannotDoIsRefused(t *testing.T) {
	for _, c := range []struct {
		block, body string

		// says is the refusal from the key within the block on.
		says string
	}{
		{"server", "max_recv_msg_size: -1", "max_recv_msg_size: -1 is less than nothing; say zero, which is gRPC's own limit, 4 MiB, or more"},
		{"server", "max_send_msg_size: -1", "max_send_msg_size: -1 is less than nothing; say zero"},
		{"server", "limit: {rate: -5}", "limit.rate: -5 is no number of calls a second; say zero, which is no limit, or more"},
		{"server", "limit: {rate: .nan}", "limit.rate: NaN is no number of calls a second"},
		{"server", "limit: {rate: .inf}", "limit.rate: +Inf is no number of calls a second"},
		{"server", "limit: {rate: 5, burst: -1}", "limit.burst: -1 is less than nothing; say zero"},
		{"server", "limit: {burst: 10}", "limit.burst: 10 with no limit.rate limits nothing; say a rate above zero"},
		{"server", "http: {origins: ['*']}", `http.origins: "*" would let every page on the internet call`},
		{"server", "http: {origins: ['http://localhost:5173', '*']}", `http.origins: "*" would let every page on the internet call`},
		{"server", "http: {origins: ['null']}", `http.origins: "null" is what a browser says for any page that has no origin to say`},
		{"server", "http: {origins: ['']}", `http.origins: "" names no page`},
		{"server", "http: {origins: [app.example.com]}", `http.origins: "app.example.com" has no scheme; write "https://app.example.com", or "http://app.example.com"`},
		{"server", "http: {origins: ['localhost:5173']}", `http.origins: "localhost:5173" has no scheme; write "https://localhost:5173", or "http://localhost:5173"`},
		{"server", "http: {origins: ['app.example.com:443']}", `http.origins: "app.example.com:443" has no scheme; write "https://app.example.com", or "http://app.example.com:443"`},
		{"server", "http: {origins: ['app:hunter2@app.example.com']}", `http.origins: "...@app.example.com" has no scheme; write "https://app.example.com"`},
		{"server", "http: {origins: [//app.example.com]}", `http.origins: "//app.example.com" is not an origin; write one as https://app.example.com`},
		{"server", "http: {origins: ['http://localhost:5173/']}", `http.origins: "http://localhost:5173/" is not an origin as a browser sends it; write "http://localhost:5173"`},
		{"server", "http: {origins: [https://app.example.com/login]}", `http.origins: "https://app.example.com/login" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['https://app.example.com?a=b']}", `http.origins: "https://app.example.com?a=b" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['https://app.example.com#top']}", `http.origins: "https://app.example.com#top" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['https://app:hunter2@app.example.com']}", `http.origins: "https://...@app.example.com" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['https://app:hunter2@*.example.com']}", `http.origins: "https://...@*.example.com": an origin is compared whole`},
		{"server", "http: {origins: [https://App.Example.com]}", `http.origins: "https://App.Example.com" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: [HTTPS://app.example.com]}", `http.origins: "HTTPS://app.example.com" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['https://app.example.com:443']}", `http.origins: "https://app.example.com:443" is not an origin as a browser sends it; write "https://app.example.com"`},
		{"server", "http: {origins: ['http://app.example.com:80']}", `http.origins: "http://app.example.com:80" is not an origin as a browser sends it; write "http://app.example.com"`},
		{"server", "http: {origins: ['http://app.example.com:99999']}", `http.origins: "http://app.example.com:99999": 99999 is not a port`},
		{"server", "http: {origins: ['https://*.example.com']}", `http.origins: "https://*.example.com": an origin is compared whole, and a * in it stands for nothing`},
		{"server", "http: {origins: ['http://[0:0:0:0:0:0:0:1]:5173']}", `http.origins: "http://[0:0:0:0:0:0:0:1]:5173" is not an origin as a browser sends it; write "http://[::1]:5173"`},
		{"server", "http: {origins: ['https://a.example.com,https://b.example.com']}", `http.origins: "https://a.example.com,https://b.example.com": "a.example.com,https" is not a host a browser sends`},
		{"server", "http: {origins: [https://앱.example.com]}", `http.origins: "https://앱.example.com": a browser sends a host in ASCII; write it in its xn-- form`},
		{"server", "http: {origins: ['file://']}", `http.origins: "file://" is not an origin`},
		{"server", "keepalive: {max_connection_idle: -1s}", "keepalive.max_connection_idle: -1s is less than nothing; say zero"},
		{"server", "keepalive: {max_connection_age: -1s}", "keepalive.max_connection_age: -1s is less than nothing; say zero"},
		{"server", "keepalive: {max_connection_age: 1h, max_connection_age_grace: -1s}", "keepalive.max_connection_age_grace: -1s is less than nothing; say zero"},
		{"server", "keepalive: {max_connection_age_grace: 5s}", "keepalive.max_connection_age_grace: 5s with no keepalive.max_connection_age"},
		{"server", "keepalive: {time: -1s}", "keepalive.time: -1s is less than nothing; say zero"},
		{"server", "keepalive: {timeout: -1s}", "keepalive.timeout: -1s is less than nothing; say zero"},
		{"server", "keepalive: {min_time: -1s}", "keepalive.min_time: -1s is less than nothing; say zero"},

		{"db", "max_open_conns: -3", "max_open_conns: -3 is less than nothing; say zero, which is no limit, or more"},
		{"db", "max_idle_conns: -1", "max_idle_conns: -1 is less than nothing; say zero"},
		{"db", "dialect: postgresql", `dialect: "postgresql" is not one there is; say one of mysql, postgres, sqlite3`},

		{"watch", "{broker: memory, outbox: true, drain_every: -1s}", "drain_every: -1s is less than nothing; say zero, which is the default, 1s, or more"},
		{"watch", "{broker: memory, drain_every: 5s}", "drain_every: 5s with no outbox drains nothing; say outbox: true"},
		{"watch", "{broker: memory, dsn: 'nats://app:hunter2@bus'}", "dsn: names where a broker connects, and broker: memory connects to nothing"},
		{"watch", "{broker: none, dsn: 'nats://app:hunter2@bus'}", "dsn: names where a broker connects, and broker: none connects to nothing"},
		{"watch", "{broker: memory, namespace: prod}", `namespace: "prod" separates deployments that share a broker, and broker: memory shares nothing`},
		{"watch", "{broker: none, namespace: prod}", `namespace: "prod" separates deployments that share a broker, and broker: none shares nothing`},

		{"spin", "{lease: local, dsn: 'postgres://app:hunter2@db/app'}", "dsn: names where a lease is held, and lease: local is held in this process alone"},

		{"audit", "retain: -2160h", "retain: -2160h0m0s is less than nothing; say zero, which is the profile's, or forever, or more"},
		{"audit", "{profile: pci, destroy: -1h}", "destroy: -1h0m0s is less than nothing; say zero"},
		{"audit", "every: -1h", "every: -1h0m0s is less than nothing; say zero, which is the default, 24h0m0s, or more"},
		{"audit", "min: {retain: -1h}", "min.retain: -1h0m0s is less than nothing; say zero, which is the profile's, or no floor, or more"},
		{"audit", "min: {destroy: -1h}", "min.destroy: -1h0m0s is less than nothing; say zero"},
		{"audit", "by: {audit: {retain: -1h}}", "by.audit.retain: -1h0m0s is less than nothing; say zero"},
		{"audit", "by: {audit: {destroy: -1h}}", "by.audit.destroy: -1h0m0s is less than nothing; say zero"},
		{"audit", "by: {audit: {min: {retain: -1h}}}", "by.audit.min.retain: -1h0m0s is less than nothing; say zero"},
		{"audit", "by: {audit: {min: {destroy: -1h}}}", "by.audit.min.destroy: -1h0m0s is less than nothing; say zero"},
		{"audit", "checkpoints: {hear_within: -1h}", "checkpoints.hear_within: -1h0m0s is less than nothing; say zero"},

		{"assets", "max_upload_size: -1", "max_upload_size: -1 is less than nothing; say zero, which is the default, 67108864, or more"},
		{"assets", "max_embedded_size: -1", "max_embedded_size: -1 is less than nothing; say zero"},
		{"assets", "redirect_ttl: -1s", "redirect_ttl: -1s is less than nothing; say zero"},
		{"assets", "upload_ttl: -1s", "upload_ttl: -1s is less than nothing; say zero"},
	} {
		t.Run(c.block+" "+c.body, func(t *testing.T) {
			x := require.New(t)

			body := c.body
			if !strings.HasPrefix(body, "{") {
				body = "\n  " + body
			}
			p := write(t, t.TempDir(), "acme.yaml", c.block+": "+body+"\n")

			_, err := cfg.New("acme", &blocks{}).Load(p, nil)
			x.ErrorContains(err, c.block+": "+c.says)
			x.NotContains(err.Error(), "hunter2")

			// The same configuration, made in code: `plain` is read by a type
			// that checks nothing.
			x.ErrorContains(built[c.block](t.Context(), plain(t, p)), c.block+"."+c.says)
		})
	}
}

// plain reads p into blocks without asking any of them.
func plain(t *testing.T, p string) blocks {
	t.Helper()

	type (
		server config.ServerConfig
		db     config.DbConfig
		watch  config.WatchConfig
		spin   config.SpinConfig
		audit  config.AuditConfig
		assets config.AssetsConfig
	)
	var c struct {
		Server server `yaml:"server"`
		Db     db     `yaml:"db"`
		Watch  watch  `yaml:"watch"`
		Spin   spin   `yaml:"spin"`
		Audit  audit  `yaml:"audit"`
		Assets assets `yaml:"assets"`
	}
	_, err := cfg.New("acme", &c).Load(p, nil)
	require.NoError(t, err)

	return blocks{
		Server: config.ServerConfig(c.Server),
		Db:     config.DbConfig(c.Db),
		Watch:  config.WatchConfig(c.Watch),
		Spin:   config.SpinConfig(c.Spin),
		Audit:  config.AuditConfig(c.Audit),
		Assets: config.AssetsConfig(c.Assets),
	}
}

// TestWhatABlockCanDoIsTaken: the values beside the refused ones, which mean
// what they always did.
func TestWhatABlockCanDoIsTaken(t *testing.T) {
	for _, body := range []string{
		// Zero is the default of each, and as good as unwritten.
		"server: {max_recv_msg_size: 0, limit: {rate: 0, burst: 0}, keepalive: {time: 0s}}",
		"db: {max_open_conns: 0, max_idle_conns: 0}",
		"watch: {broker: memory, drain_every: 0s}",
		"audit: {retain: 0s, every: 0s}",
		"assets: {max_upload_size: 0}",

		// The one negative that is said on purpose: no cap at all.
		"server: {timeout: -1s}",

		"server: {limit: {rate: 0.5}}",
		"server: {limit: {rate: 5, burst: 10}, keepalive: {max_connection_age: 1h, max_connection_age_grace: 5s}}",
		"server: {http: {origins: []}}",
		"server: {http: {origins: ['http://localhost:5173', 'https://app.example.com', 'https://app.example.com:8443', 'http://127.0.0.1:5173']}}",
		"server: {http: {origins: ['http://[::1]:5173', 'https://[2001:db8::1]', 'https://[::ffff:102:304]']}}",
		// A page in a webview. A port is a custom scheme's default only where
		// that scheme has one, and a browser knows of none.
		"server: {http: {origins: ['capacitor://localhost', 'app://ui:80']}}",
		"db: {dialect: postgres}",
		"watch: {broker: memory, outbox: true, drain_every: 5s}",
		"watch: {broker: nats, dsn: 'nats://bus', namespace: prod}",
		"spin: {lease: postgres, dsn: 'postgres://db/app'}",
		// One process of a deployment that runs no loops, over the file the
		// others read.
		"spin: {lease: none, dsn: 'postgres://db/app'}",
	} {
		p := write(t, t.TempDir(), "acme.yaml", body+"\n")
		_, err := cfg.New("acme", &blocks{}).Load(p, nil)
		require.NoError(t, err, body)
	}

	require.Error(t, config.ServerConfig{Limit: config.LimitConfig{Rate: math.Inf(-1)}}.Validate())
}

// TestADialectARegisteredDriverSpeaksIsOne, though payday has no name for it.
func TestADialectARegisteredDriverSpeaksIsOne(t *testing.T) {
	require.Error(t, config.DbConfig{Dialect: "test-dialect"}.Validate())
	config.RegisterDriver("test-dialect-driver", "test-dialect")
	require.NoError(t, config.DbConfig{Dialect: "test-dialect"}.Validate())
}

// TestAPostgresBrokerRefusesANamespace, which it would otherwise be one of
// two deployments sharing a database believing it has.
func TestAPostgresBrokerRefusesANamespace(t *testing.T) {
	_, err := config.WatchConfig{Broker: brokerpg.Name, Namespace: "prod"}.
		Build(t.Context(), config.DbConfig{Dialect: config.DialectPostgres, Dsn: "postgres://127.0.0.1:1/app"})
	require.ErrorContains(t, err, `watch.namespace: "prod" separates deployments`)
}

// TestARegisteredBrokerReadsWhatItIsTold: only a broker knows what it reads,
// so what payday refuses beside its own two is passed on to any other.
func TestARegisteredBrokerReadsWhatItIsTold(t *testing.T) {
	var told config.WatchConfig
	config.RegisterBroker("test-told", func(_ context.Context, c config.WatchConfig, _ config.DbConfig) (watch.Broker, error) {
		told = c
		return watch.Memory(), nil
	})

	_, err := config.WatchConfig{Broker: "test-told", Dsn: "somewhere", Namespace: "prod"}.Build(t.Context(), config.DbConfig{})
	require.NoError(t, err)
	require.Equal(t, "somewhere", told.Dsn)
	require.Equal(t, "prod", told.Namespace)
}

// TestATlsKeyThatDoesNothingIsRefused: each leaves a connection that verifies
// nobody under a setting that says somebody is.
func TestATlsKeyThatDoesNothingIsRefused(t *testing.T) {
	x := require.New(t)

	_, err := config.ServerConfig{Tls: config.TlsConfig{ClientCertOptional: true}}.GrpcOptions()
	x.ErrorContains(err, "tls.client_cert_optional: true with no tls.client_ca")

	_, err = config.DialConfig{ServerName: "acme.example"}.Credentials()
	x.ErrorContains(err, `tls.server_name: "acme.example"`)
	x.ErrorContains(err, "uses no TLS")

	_, err = config.DialConfig{Enabled: true, ServerName: "acme.example"}.Credentials()
	x.NoError(err)
}
