package second_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/watch"

	"github.com/lesomnus/payday/internal/apptest/second"
	"github.com/lesomnus/payday/internal/apptest/second/internal/ent"
	entmigrate "github.com/lesomnus/payday/internal/apptest/second/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/second/server/bare"
	"github.com/lesomnus/payday/internal/apptest/second/server/pd"
)

// openingBroker does something as a stream subscribes, which is after its
// filters are resolved and before its snapshot is read.
type openingBroker struct {
	watch.Broker
	opening func()
}

func (b *openingBroker) Open(ctx context.Context, i watch.Interest) (*watch.Subscription, error) {
	b.opening()
	return b.Broker.(watch.ScopedBroker).Open(ctx, i)
}

// holderStream keeps what it is sent, and leaves once that is `until` rows.
type holderStream struct {
	grpc.ServerStream
	ctx   context.Context
	leave context.CancelFunc
	until int

	pages int
	rows  []string
}

func (s *holderStream) Context() context.Context { return s.ctx }
func (s *holderStream) Send(res *second.HolderWatchResponse) error {
	s.pages++
	for _, v := range res.GetItems() {
		s.rows = append(s.rows, string(v.GetId()))
	}
	if len(s.rows) >= s.until {
		s.leave()
	}
	return nil
}

// TestEveryPageAWatchBeginsWithIsOfTheRowsItFollows is here and not in the test
// app because a snapshot has a second page only where the entity's List has
// fewer rows to a page than a request may have filters, as this Holder's does
// and nothing watched in the test app does.
func TestEveryPageAWatchBeginsWithIsOfTheRowsItFollows(t *testing.T) {
	const n = pd.HolderPageSize + 5
	x := require.New(t)
	require.LessOrEqual(t, n, pd.HolderFilterLimit)

	d, _ := db(t)
	c := ent.NewClient(ent.Driver(d))
	t.Cleanup(func() { c.Close() })
	x.NoError(entmigrate.NewSchema(d).Create(t.Context()))
	sink, err := pd.NewSink(c, bare.WithMinter(pd.Minter()))
	x.NoError(err)
	walled, err := pd.NewSink(c, bare.WithMinter(pd.Minter()), bare.WithScope(pd.Wall()))
	x.NoError(err)

	tenant := pdid.New(pd.TenantDomain)
	at := second.TenantRef_builder{Id: tenant.Bytes()}.Build()
	_, err = sink.Tenant().Add(t.Context(), second.TenantAddRequest_builder{Id: tenant.Bytes(), Alias: "acme"}.Build())
	x.NoError(err)
	add := func(alias string) ([]byte, error) {
		v, err := sink.Holder().Add(t.Context(), second.HolderAddRequest_builder{Tenant: at, Alias: alias}.Build())
		return v.GetId(), err
	}

	var want []string
	var filters []*second.HolderFilter
	for i := range n {
		alias := fmt.Sprintf("op-%02d", i)
		k, err := add(alias)
		x.NoError(err)
		want = append(want, string(k))
		filters = append(filters, second.HolderFilter_builder{Ref: second.HolderRef_builder{
			Slug: second.HolderRefBySlug_builder{Alias: z.Ptr(alias), Tenant: at}.Build(),
		}.Build()}.Build())
	}

	// Every name goes to another row.
	var moved error
	w := watch.New(&openingBroker{Broker: watch.Memory(), opening: func() {
		for i, k := range want {
			if _, moved = sink.Holder().Patch(t.Context(), second.HolderPatchRequest_builder{
				Ref:              second.HolderRef_builder{Id: []byte(k)}.Build(),
				Alias:            z.Ptr(fmt.Sprintf("was-%02d", i)),
				DateUpdatedForce: z.Ptr(true),
			}.Build()); moved != nil {
				return
			}
			if _, moved = add(fmt.Sprintf("op-%02d", i)); moved != nil {
				return
			}
		}
	}})
	t.Cleanup(func() { w.Close() })

	f := frame.New(pdid.New(pd.HolderDomain), tenant, frame.Whole()).WithScope(frame.Only(tenant))
	// The time is only so that a stream sent too little fails this test.
	ctx, leave := context.WithTimeout(frame.Into(t.Context(), f), time.Minute)
	defer leave()
	s := &holderStream{ctx: ctx, leave: leave, until: n}
	err = walled.WithWatch(w).Holder().Watch(second.HolderWatchRequest_builder{Filters: filters}.Build(), s)
	x.NoError(moved)
	x.ErrorIs(err, context.Canceled)
	x.Equal(2, s.pages)
	x.ElementsMatch(want, s.rows)
}
