//go:build !js

package cmd_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/z"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/brokernats"
	"github.com/lesomnus/payday/config/brokerpg"
	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/spin"
	"github.com/lesomnus/payday/watch"
)

// eachBroker runs `f` on every broker this process can have, with the outbox
// on: `memory`, an embedded NATS server, and PostgreSQL where the tests have
// one.
func eachBroker(t *testing.T, f func(t *testing.T, w config.WatchConfig)) {
	t.Run("memory", func(t *testing.T) {
		f(t, config.WatchConfig{Broker: config.BrokerMemory, Outbox: true})
	})
	t.Run("nats", func(t *testing.T) {
		s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
		require.NoError(t, err)
		go s.Start()
		require.True(t, s.ReadyForConnections(5*time.Second))
		t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
		f(t, config.WatchConfig{Broker: brokernats.Name, Dsn: s.ClientURL(), Namespace: "backlog", Outbox: true})
	})
	t.Run("postgres", func(t *testing.T) {
		if os.Getenv(pdtest.Postgres) == "" {
			t.Skipf("%s is not set", pdtest.Postgres)
		}
		f(t, config.WatchConfig{Broker: brokerpg.Name, Outbox: true})
	})
}

// drains publishes what the queue holds, and stops with the test.
func drains(t *testing.T, b *built) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- pd.Drain(b.Ent, b.Watch.Broker(), 10*time.Millisecond).Spin(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
}

func emptied(t *testing.T, b *built) {
	t.Helper()
	require.NoError(t, drainOnce(t, b))
}

// everything opens the resource stream over the robots.
func everything(t *testing.T, ctx context.Context, conn grpc.ClientConnInterface) grpc.ServerStreamingClient[pdpb.WatchEvent] {
	t.Helper()
	stream, err := pdpb.NewResourceServiceClient(conn).Watch(ctx, pdpb.WatchRequest_builder{
		Filter: `has(event.value) && type(event.value) == app.Robot`,
	}.Build())
	require.NoError(t, err)
	_, err = stream.Header()
	require.NoError(t, err)
	return stream
}

// hears reads the stream until it has carried `n` different events.
func hears(t *testing.T, stream grpc.ServerStreamingClient[pdpb.WatchEvent], n int) {
	t.Helper()
	began := time.Now()
	ids, all := map[string]bool{}, 0
	for len(ids) < n {
		event, err := stream.Recv()
		require.NoError(t, err, "after %d messages, %d of the %d changes", all, len(ids), n)
		ids[string(event.GetId())] = true
		all++
	}
	t.Logf("%d changes in %d messages, %v", n, all, time.Since(began).Round(time.Millisecond))
}

// TestAResourceStreamHearsWholeCatchUp: the drain publishes everything that was
// queued, and a subscriber that only reads is sent all of it.
func TestAResourceStreamHearsWholeCatchUp(t *testing.T) {
	eachBroker(t, func(t *testing.T, w config.WatchConfig) {
		for _, n := range []int{50, 100, 250, 1000} {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				b, ctx := buildWith(t, w)
				ctx, cancel := context.WithTimeout(b.travels(ctx), time.Minute)
				defer cancel()
				emptied(t, b)

				// Past the interceptor, so nothing is announced as it is made.
				_, err := b.Walled.Robot().AddMany(b.as(t.Context()), many(b, "queued", n))
				require.NoError(t, err)

				stream := everything(t, ctx, pdtest.Serve(t, b.grpc(t)))
				drains(t, b)
				hears(t, stream, n)
			})
		}
	})
}

// TestAResourceStreamHearsAWholeCall: one call that writes as many rows as a
// call may is not more than a subscriber may have waiting.
func TestAResourceStreamHearsAWholeCall(t *testing.T) {
	eachBroker(t, func(t *testing.T, w config.WatchConfig) {
		for _, n := range []int{100, 250, bare.RobotAddManyMax} {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				b, ctx := buildWith(t, w)
				ctx, cancel := context.WithTimeout(b.travels(ctx), time.Minute)
				defer cancel()
				emptied(t, b)

				conn := pdtest.Serve(t, b.grpc(t))
				stream := everything(t, ctx, conn)
				// The drain runs beside it, as it does in a server, so what
				// the call wrote is published twice.
				drains(t, b)
				_, err := app.NewRobotServiceClient(conn).AddMany(ctx, many(b, "one-call", n))
				require.NoError(t, err)
				hears(t, stream, n)
			})
		}
	})
}

// TestAnEntityWatchSurvivesCatchUpAndAWholeCall is the same of an entity's own
// Watch, whose subscription is the rows it names: what is queued, and then what
// one call writes, is `n` changes of the row it watches. It sends the row and
// not each change, so what is asked is that it ends on the last one, open.
func TestAnEntityWatchSurvivesCatchUpAndAWholeCall(t *testing.T) {
	eachBroker(t, func(t *testing.T, w config.WatchConfig) {
		for _, n := range []int{100, 250, 1000} {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				x := require.New(t)
				b, ctx := buildWith(t, w)
				ctx, cancel := context.WithTimeout(b.travels(ctx), time.Minute)
				defer cancel()

				v, err := b.Walled.Robot().Add(b.as(t.Context()), app.RobotAddRequest_builder{
					Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "watched",
				}.Build())
				x.NoError(err)
				emptied(t, b)

				// Past the interceptor, as above.
				renames := func(ctx context.Context, prefix string) error {
					for i := range n {
						u, err := b.Walled.Robot().Patch(ctx, app.RobotPatchRequest_builder{
							Ref: v.Ref(), Alias: z.Ptr(fmt.Sprintf("%s-%04d", prefix, i)), DateUpdated: v.GetDateUpdated(),
						}.Build())
						if err != nil {
							return err
						}
						v = u
					}
					return nil
				}
				x.NoError(renames(b.as(t.Context()), "queued"))

				stream, err := app.NewRobotServiceClient(pdtest.Serve(t, b.grpc(t))).Watch(ctx, app.RobotWatchRequest_builder{
					Filters: []*app.RobotFilter{app.RobotFilter_builder{Ref: v.Ref()}.Build()},
				}.Build())
				x.NoError(err)
				ends := func(alias string) {
					t.Helper()
					for {
						res, err := stream.Recv()
						x.NoError(err)
						if vs := res.GetItems(); vs[len(vs)-1].GetValue().GetAlias() == alias {
							return
						}
					}
				}
				ends(fmt.Sprintf("queued-%04d", n-1))

				drains(t, b)
				x.Eventually(func() bool {
					left, err := b.Ent.Outbox.Query().Count(t.Context())
					return err == nil && left == 0
				}, 30*time.Second, 10*time.Millisecond)

				x.NoError(b.Watch.Transaction(b.as(t.Context()), "/jobs/rename", func(ctx context.Context) error {
					return renames(ctx, "one-call")
				}))
				ends(fmt.Sprintf("one-call-%04d", n-1))

				// And is still there for what comes after.
				n = 1
				x.NoError(b.Watch.Transaction(b.as(t.Context()), "/jobs/rename", func(ctx context.Context) error {
					return renames(ctx, "after")
				}))
				ends("after-0000")
			})
		}
	})
}

// TestTheDrainPublishesAtARate, so that a queue of any length is one the
// subscribers can take. Only the least time is asked: a slow machine takes more.
func TestTheDrainPublishesAtARate(t *testing.T) {
	x := require.New(t)
	b, _ := queued(t)
	const n = 1000
	_, err := b.Walled.Robot().AddMany(b.as(t.Context()), many(b, "queued", n))
	x.NoError(err)

	began := time.Now()
	emptied(t, b)
	x.GreaterOrEqual(time.Since(began), (n-100)*time.Second/watch.DrainRate)
}

// TestAQueueNoProcessDrainsIsSaidInTheLog: every process of the deployment says
// `spin.lease: none`, which each of them may, and nothing drains what they
// queue. It is the drain that says so, in a process that never runs it.
func TestAQueueNoProcessDrainsIsSaidInTheLog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := require.New(t)
		// On SQLite whatever the tests run on: time here is the test's, and a
		// database across a socket is not.
		t.Setenv(pdtest.Postgres, "")
		b, _ := queued(t)
		_, err := b.Walled.Robot().Add(b.as(t.Context()), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), Alias: "arm-01",
		}.Build())
		x.NoError(err)

		lease, err := config.SpinConfig{Lease: config.LeaseNone}.Build(t.Context(), config.DbConfig{})
		x.NoError(err)
		var out bytes.Buffer
		ctx, cancel := context.WithCancel(log.Into(t.Context(), slog.New(slog.NewTextHandler(&out, nil))))
		done := make(chan error, 1)
		go func() {
			done <- spin.Run(ctx, slices.Values([]any{pd.Drain(b.Ent, b.Watch.Broker(), time.Second)}), spin.WithLease(lease))
		}()
		time.Sleep(2*watch.Late + time.Second)
		cancel()
		x.NoError(<-done)

		x.Equal(1, strings.Count(out.String(), "queued changes are not being published"), out.String())
		x.Contains(out.String(), "spin=payday.outbox")
		n, err := b.Ent.Outbox.Query().Count(t.Context())
		x.NoError(err)
		x.Equal(1, n)
	})
}
