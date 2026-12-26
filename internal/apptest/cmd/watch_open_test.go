package cmd_test

import (
	"context"
	"testing"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/watch"

	app "github.com/lesomnus/payday/internal/apptest"
)

// openingBroker is the memory broker with a say in the moment a stream
// subscribes: by then its filters are resolved, and its snapshot is not read.
type openingBroker struct {
	watch.Broker
	opening func()
}

func (b *openingBroker) Open(ctx context.Context, i watch.Interest) (*watch.Subscription, error) {
	if b.opening != nil {
		b.opening()
	}
	return b.Broker.(watch.ScopedBroker).Open(ctx, i)
}

// buildOpening is [build] on that broker.
func buildOpening(t *testing.T) (*built, context.Context, *openingBroker) {
	t.Helper()
	config.RegisterBroker("apptest-opening", func(context.Context, config.WatchConfig, config.DbConfig) (watch.Broker, error) {
		return &openingBroker{Broker: watch.Memory()}, nil
	})
	b, ctx := buildWith(t, config.WatchConfig{Broker: "apptest-opening"})
	return b, ctx, b.Watch.Broker().(*openingBroker)
}

// TestAWatchBeginsWithTheRowsItFollows whatever becomes of their names between
// the stream resolving them and its subscription.
func TestAWatchBeginsWithTheRowsItFollows(t *testing.T) {
	named := func(b *built, alias string) *app.RobotFilter {
		return app.RobotFilter_builder{Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
			Alias:  z.Ptr(alias),
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		}.Build()}.Build()}.Build()
	}
	renamed := func(v *app.Robot, alias string) *app.RobotPatchRequest {
		return app.RobotPatchRequest_builder{
			Ref: v.Ref(), Alias: z.Ptr(alias), DateUpdatedForce: z.Ptr(true),
		}.Build()
	}
	rename := func(ctx context.Context, b *built, v *app.Robot, alias string) error {
		_, err := b.Ungated.Robot().Patch(ctx, renamed(v, alias))
		return err
	}
	// begun is the alias each row was first sent with, by its identifier.
	begun := func(t *testing.T, c <-chan *app.RobotWatchResponse) map[string]string {
		t.Helper()
		got := map[string]string{}
		for _, v := range next(t, c).GetItems() {
			require.Empty(t, v.GetAction(), "not what was there as it opened")
			got[string(v.GetId())] = v.GetValue().GetAlias()
		}
		return got
	}

	t.Run("a name that another row took", func(t *testing.T) {
		x := require.New(t)
		b, ctx, broker := buildOpening(t)
		vs := b.sow(ctx, x, b.Tenant, 2, "arm-")
		var moved error
		broker.opening = func() {
			if moved = rename(ctx, b, vs[0], "was-a"); moved == nil {
				moved = rename(ctx, b, vs[1], "arm-a")
			}
		}

		c0, c, stop := b.watching(t, app.RobotWatchRequest_builder{
			Filters: []*app.RobotFilter{named(b, "arm-a")},
		}.Build())
		defer stop()
		got := begun(t, c)
		x.NoError(moved)
		x.Equal(map[string]string{string(vs[0].GetId()): "was-a"}, got)

		// The row that has the name now is written first, so that the other's
		// being the next message says this one's was not sent.
		_, err := c0.Robot().Patch(b.travels(ctx), renamed(vs[1], "arm-b"))
		x.NoError(err)
		_, err = c0.Robot().Patch(b.travels(ctx), renamed(vs[0], "arm-a"))
		x.NoError(err)
		res := next(t, c)
		x.Len(res.GetItems(), 1)
		x.Equal(vs[0].GetId(), res.GetItems()[0].GetId())
		x.Equal("arm-a", res.GetItems()[0].GetValue().GetAlias())
	})

	t.Run("a name that nothing has any more", func(t *testing.T) {
		x := require.New(t)
		b, ctx, broker := buildOpening(t)
		vs := b.sow(ctx, x, b.Tenant, 1, "arm-")
		var moved error
		broker.opening = func() { moved = rename(ctx, b, vs[0], "was-a") }

		_, c, stop := b.watching(t, app.RobotWatchRequest_builder{
			Filters: []*app.RobotFilter{named(b, "arm-a")},
		}.Build())
		defer stop()
		got := begun(t, c)
		x.NoError(moved)
		x.Equal(map[string]string{string(vs[0].GetId()): "was-a"}, got)
	})

	t.Run("one of several", func(t *testing.T) {
		x := require.New(t)
		b, ctx, broker := buildOpening(t)
		vs := b.sow(ctx, x, b.Tenant, 4, "arm-")
		var moved error
		broker.opening = func() {
			if moved = rename(ctx, b, vs[0], "was-a"); moved == nil {
				moved = rename(ctx, b, vs[3], "arm-a")
			}
		}

		// The second row twice, by its name and by its identifier.
		_, c, stop := b.watching(t, app.RobotWatchRequest_builder{
			Filters: []*app.RobotFilter{
				named(b, "arm-a"),
				named(b, "arm-b"),
				app.RobotFilter_builder{Ref: vs[1].Ref()}.Build(),
				app.RobotFilter_builder{Ref: vs[2].Ref()}.Build(),
			},
		}.Build())
		defer stop()
		got := begun(t, c)
		x.NoError(moved)
		x.Equal(map[string]string{
			string(vs[0].GetId()): "was-a",
			string(vs[1].GetId()): "arm-b",
			string(vs[2].GetId()): "arm-c",
		}, got)
	})
}
