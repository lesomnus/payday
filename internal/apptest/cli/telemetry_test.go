package cli_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/lesomnus/flob"
	_ "github.com/lesomnus/mkot/otlp"
	"github.com/lesomnus/otx"
	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/xli"
	"github.com/stretchr/testify/require"
	logspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/serve"
	"github.com/lesomnus/payday/watch"

	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// collector is an OTLP receiver, keeping what each record says and what each
// span is called.
type collector struct {
	logspb.UnimplementedLogsServiceServer
	at string

	mu   sync.Mutex
	logs []string
	span []string
}

type spans struct {
	tracepb.UnimplementedTraceServiceServer
	*collector
}

func (c *collector) Export(_ context.Context, req *logspb.ExportLogsServiceRequest) (*logspb.ExportLogsServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range req.GetResourceLogs() {
		for _, s := range r.GetScopeLogs() {
			for _, v := range s.GetLogRecords() {
				c.logs = append(c.logs, v.GetBody().GetStringValue())
			}
		}
	}

	return &logspb.ExportLogsServiceResponse{}, nil
}

func (c spans) Export(_ context.Context, req *tracepb.ExportTraceServiceRequest) (*tracepb.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range req.GetResourceSpans() {
		for _, s := range r.GetScopeSpans() {
			for _, v := range s.GetSpans() {
				c.span = append(c.span, v.GetName())
			}
		}
	}

	return &tracepb.ExportTraceServiceResponse{}, nil
}

// got is what has arrived.
func (c *collector) got() (logs []string, span []string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.logs), slices.Clone(c.span)
}

func collect(t *testing.T) *collector {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	c := &collector{at: l.Addr().String()}
	g := grpc.NewServer()
	logspb.RegisterLogsServiceServer(g, c)
	tracepb.RegisterTraceServiceServer(g, spans{collector: c})
	go g.Serve(l)
	t.Cleanup(g.Stop)

	return c
}

// sending is the app's telemetry sent to `addr`, as a deployment with a
// collector configures it.
func sending(t *testing.T, addr string, queue string) cmd.Config {
	t.Helper()

	var c cmd.Config
	require.NoError(t, yaml.Unmarshal([]byte(`
exporters:
  otlp:
    endpoint: http://`+addr+`
    sending_queue: `+queue+`
providers:
  logger:
    exporters: [otlp]
  tracer:
    exporters: [otlp]
  meter:
    exporters: [otlp]
`), &c.Otel))

	return c
}

// TestWhatWasSaidLastReachesTheCollector: a record and a span made just before
// the app was told to stop are with the collector once what shuts the
// telemetry down has run -- which it does with the context the signal ended,
// since that is the one the app was started with.
//
// Many times over, because giving a done context to the exporters loses the
// batch or does not by which of two goroutines comes first.
func TestWhatWasSaidLastReachesTheCollector(t *testing.T) {
	for range 20 {
		x := require.New(t)
		at := collect(t)
		c := sending(t, at.at, "{}")

		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		ctx, done, err := cli.Telemetry(ctx, &c)
		x.NoError(err)

		log.From(ctx).InfoContext(ctx, "the last word")
		_, span := otx.From(ctx).Tracer().Start(ctx, "the last call")
		span.End()

		stop()
		done()

		logs, spans := at.got()
		x.Equal([]string{"the last word"}, logs, "the last records were lost")
		x.Equal([]string{"the last call"}, spans, "the last spans were lost")
	}
}

// TestEveryCommandLogsWhereServeDoes: what a command that is not `serve` logs is
// with the collector once it has returned, a command below another's too.
func TestEveryCommandLogsWhereServeDoes(t *testing.T) {
	at := collect(t)
	file := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, os.WriteFile(file, []byte(`
otel:
  exporters:
    otlp:
      endpoint: http://`+at.at+`
  providers:
    logger:
      exporters: [otlp]
`), 0o644))

	says := func(name string) *xli.Command {
		return &xli.Command{Name: name, Handler: xli.OnRun(func(ctx context.Context, _ *xli.Command, _ xli.Next) error {
			log.From(ctx).InfoContext(ctx, "said by "+name)
			return nil
		})}
	}

	for _, args := range [][]string{{"one"}, {"group", "two"}} {
		var c cmd.Config
		root := cli.Cmd(&c)
		root.Commands = append(root.Commands, says("one"),
			&xli.Command{Name: "group", Commands: []*xli.Command{says("two")}})
		require.NoError(t, root.Run(t.Context(), append([]string{"--config", file}, args...)))
	}

	logs, _ := at.got()
	require.Equal(t, []string{"said by one", "said by two"}, logs)
}

// TestWhatSaysWhatIsConfiguredNeedsNoTelemetry: `config` and `version` answer
// where the telemetry the file describes cannot be built, which is what they
// are run to find out. Another command says so.
func TestWhatSaysWhatIsConfiguredNeedsNoTelemetry(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.yaml")
	require.NoError(t, os.WriteFile(file, []byte("otel:\n  providers:\n    logger:\n      exporters: [pretty/nowhere]\n"), 0o644))

	run := func(args ...string) error {
		var c cmd.Config
		root := cli.Cmd(&c)
		root.Writer = io.Discard
		return root.Run(t.Context(), append([]string{"--config", file}, args...))
	}

	require.NoError(t, run("version"))
	require.NoError(t, run("config"))
	require.NoError(t, run("config", "env"))
	require.ErrorContains(t, run("migrate"), "telemetry")
}

// closing is a broker, for what its `Close` does.
type closing struct {
	watch.Broker
	close func() error
}

func (b closing) Close() error { return b.close() }

// TestWhatIsNotGivenBackHoldsNoStop: what the server was built on is given back
// as the process goes, for [serve.CloseGrace] at most, and the telemetry goes
// after it -- so that what was not given back is said, and what says it is sent.
func TestWhatIsNotGivenBackHoldsNoStop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue string
		close func(never <-chan struct{}) error
		said  []string
	}{
		{"given back", "{}", func(<-chan struct{}) error { return nil }, nil},
		{"refused", "{}", func(<-chan struct{}) error { return errors.New("no") }, []string{
			"stopping: what the server was built on was not all given back",
		}},
		{"not answered", "{}", func(never <-chan struct{}) error { <-never; return nil }, []string{
			"stopping: what the server was built on is not given back yet, and is not waited for",
		}},
		// An exporter that sends each record as it is made refuses one with a
		// context that is done, which the stop's is.
		{"not answered, with no batch", "{enabled: false}", func(never <-chan struct{}) error { <-never; return nil }, []string{
			"stopping: what the server was built on is not given back yet, and is not waited for",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)
			at := collect(t)
			c := sending(t, at.at, tc.queue)
			c.Db.Driver, c.Db.Dsn = pdtest.DB(t)
			c.Watch.Broker = config.BrokerMemory
			c.AssetStores = flob.NewMemStores()

			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			ctx, done, err := cli.Telemetry(ctx, &c)
			x.NoError(err)
			s, err := cmd.Build(ctx, c)
			x.NoError(err)
			before, _ := at.got()
			x.Empty(before)

			own := s.Watch
			t.Cleanup(func() { own.Close() })
			never := make(chan struct{})
			t.Cleanup(func() { close(never) })
			s.Watch = watch.New(closing{Broker: own.Broker(), close: func() error { return tc.close(never) }})

			stop()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				cmd.Stop.Close(ctx, s.Close)
			}()
			select {
			case <-ended:
			// Beside the grace, a busy machine's.
			case <-time.After(serve.CloseGrace + 2*time.Second):
				x.FailNow("the exit waits on what is not given back")
			}
			done()

			logs, _ := at.got()
			logs = slices.DeleteFunc(logs, func(v string) bool { return !strings.HasPrefix(v, "stopping:") })
			x.ElementsMatch(tc.said, logs)
		})
	}
}

// TestACollectorThatDoesNotAnswerHoldsNoStop: what a collector never answers is
// given up, by when the app says it is.
func TestACollectorThatDoesNotAnswerHoldsNoStop(t *testing.T) {
	x := require.New(t)

	// It takes a connection and says nothing on it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	x.NoError(err)
	defer l.Close()

	// Sent at once, so that one batch is on its way when the stop comes and the
	// other is waiting behind it.
	c := sending(t, l.Addr().String(), "{batch: {flush_timeout: 1ms}}")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ctx, done, err := cli.Telemetry(ctx, &c)
	x.NoError(err)
	log.From(ctx).InfoContext(ctx, "nobody is listening")
	_, span := otx.From(ctx).Tracer().Start(ctx, "nobody is listening")
	span.End()
	n, err := otx.From(ctx).Meter().Int64Counter("nobody.is.listening")
	x.NoError(err)
	n.Add(ctx, 1)
	conn, err := l.Accept()
	x.NoError(err)
	defer conn.Close()
	log.From(ctx).InfoContext(ctx, "nor to this")
	stop()

	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done()
	}()
	select {
	case <-ended:
	// The five seconds are a busy machine's, and are under the ten that the
	// exporter waits by itself.
	case <-time.After(5 * time.Second):
		x.FailNow("the stop waits on a collector that does not answer")
	}
}
