package cmd_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/internal/s3test"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The files a row lets go of (payday#416), through the app: written on rows by
// the gate's claim, read back off the rows by the generated `pd.AssetRefs`,
// and erased now by `pd.AssetErase` or `Store.Empty`. Nothing else removes a
// file: one no row refers to any more stays.

// keep is an app whose files are in memory -- or in its database, with
// `PDTEST_ASSETS=database` ([assetsIn]) -- and the stores they are in.
type keep struct {
	*built
	ctx    context.Context
	stores flob.Stores
}

func keeping416(t *testing.T) *keep {
	t.Helper()
	if !assetsInDatabase(t) {
		stores := flob.NewMemStores()
		b, ctx := buildFrom(t, cmd.Config{
			Db:          dbOf(t),
			Watch:       config.WatchConfig{Broker: config.BrokerMemory},
			AssetStores: stores,
		})
		return &keep{built: b, ctx: ctx, stores: stores}
	}

	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Database: true},
	})
	return &keep{built: b, ctx: ctx, stores: sqlStoresOf(t, b.Server)}
}

// downloaded is whether the file `digest` of `tenant` is there to download.
func (k *keep) downloaded(t *testing.T, tenant pdid.Id, digest string) bool {
	t.Helper()
	r, _, _, err := k.Assets.Open(k.ctx, tenant, digest)
	if status.Code(err) == codes.NotFound {
		return false
	}
	require.NoError(t, err)
	r.Close()
	return true
}

// robot is a robot of the test's tenant with `content` as its manual, written
// through the gate, and the digest the row holds.
func (k *keep) robot(t *testing.T, alias string, content string) (*app.Robot, string) {
	t.Helper()
	v, err := k.Walled.Robot().Add(k.as(k.ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: k.Tenant.Bytes()}.Build(),
		Alias:  alias,
		Manual: uploadedFor(t, k.built, k.ctx, k.Tenant, content),
	}.Build())
	require.NoError(t, err)
	return v, v.GetManual().GetRef().GetDigest()
}

// TestAFileARowLetGoOfStays: a row erased for good lets go of its file, and
// the file is downloaded all the same. payday does not remove a file nothing
// refers to, and the store's own reclaim does not either: the file is in the
// tenant's namespace, and a reclaim takes only bytes no namespace holds.
func TestAFileARowLetGoOfStays(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	v, d := k.robot(t, "arm", "a manual of a robot about to go")
	_, err := k.Ungated.Robot().Erase(k.ctx, app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)

	x.True(k.downloaded(t, k.Tenant, d))
	for _, s := range k.Spin {
		if n, ok := s.(interface{ SpinName() string }); ok {
			x.NotEqual("payday.asset", n.SpinName(), "a loop of the files is on the spin list")
		}
	}
}

// TestEraseNowPassesOverWhatARowRefersTo: what an app that forgets a person
// erases now goes from the tenant's namespace at once, and a file a row still
// refers to is passed over and said to be.
func TestEraseNowPassesOverWhatARowRefersTo(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	_, held := k.robot(t, "arm", "a manual a robot refers to")
	gone := uploadedFor(t, k.built, k.ctx, k.Tenant, "a portrait of a person forgotten")
	_, err := k.Assets.Claim(k.ctx, k.Tenant, gone)
	x.NoError(err)

	erased, kept, err := pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{held, gone.GetRef().GetDigest()})
	x.NoError(err)
	x.Equal([]string{gone.GetRef().GetDigest()}, erased)
	x.Equal([]string{held}, kept)

	x.False(k.downloaded(t, k.Tenant, gone.GetRef().GetDigest()))
	x.True(k.downloaded(t, k.Tenant, held), "erased while a row refers to it")
}

// TestEraseNowOnABucket: the same where the files are in a bucket a client
// uploads straight to. What goes is gone for a claim too, though the same
// bytes were sent again and wait in the bucket for a row, or never had one.
func TestEraseNowOnABucket(t *testing.T) {
	x := require.New(t)
	stores := s3test.Stores(t)
	b, ctx := buildFrom(t, cmd.Config{
		Db:          dbOf(t),
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		AssetStores: stores,
	})
	k := &keep{built: b, ctx: ctx, stores: stores}
	at, ok := flob.AsNamespaceUploader(stores.Use(asset.NamespaceOf(k.Tenant)))
	x.True(ok)

	// sign is a request that sends `content` straight to the bucket for the
	// tenant, as an ask answers one, and what sends it.
	sign := func(content string) (d string, send func()) {
		digest := flob.DigestFromBytes([]byte(content))
		up, err := at.PresignUpload(ctx, digest, int64(len(content)), time.Minute)
		x.NoError(err)
		return string(digest), func() {
			req, err := http.NewRequestWithContext(ctx, up.Method, up.URL, strings.NewReader(content))
			x.NoError(err)
			for n, v := range up.Header {
				if n != "Content-Length" {
					req.Header[n] = v
				}
			}
			res, err := http.DefaultClient.Do(req)
			x.NoError(err)
			defer res.Body.Close()
			said, _ := io.ReadAll(res.Body)
			x.Equal(2, res.StatusCode/100, string(said))
		}
	}
	claim := func(d string) error {
		_, err := k.Assets.Claim(ctx, k.Tenant, pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: d}.Build()}.Build())
		return err
	}

	_, held := k.robot(t, "arm", "a manual a robot refers to")
	gone, sendGone := sign("a portrait of a person forgotten")
	sendGone()
	x.NoError(claim(gone))
	sendGone()
	never, sendNever := sign("a portrait no row was written for")
	sendNever()

	erased, kept, err := pd.AssetErase(ctx, k.Ent, k.Assets, k.Tenant, []string{held, gone, never})
	x.NoError(err)
	x.ElementsMatch([]string{gone, never}, erased)
	x.Equal([]string{held}, kept)
	x.Equal(codes.FailedPrecondition, status.Code(claim(gone)))
	x.Equal(codes.FailedPrecondition, status.Code(claim(never)))
	x.NoError(claim(held))
}

// TestATenantEmptiedIsNotListed: a tenant that leaves is emptied, and its
// namespace is no more.
func TestATenantEmptiedIsNotListed(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	k.robot(t, "arm", "a manual of a tenant that leaves")
	uploadedFor(t, k.built, k.ctx, k.Tenant, "an upload of a tenant that leaves")

	n, err := k.Assets.Empty(k.ctx, k.Tenant)
	x.NoError(err)
	x.Equal(2, n, "the manual and the upload no row refers to")

	ns, ok := flob.AsNamespacer(k.stores)
	x.True(ok)
	for v, err := range ns.Namespaces(k.ctx) {
		x.NoError(err)
		x.NotContains(v, k.Tenant.String())
	}
}

// TestTheReadOfTheRowsIsEveryRowInPages: the read of the columns is below the
// wall and of every tenant, and reaches past a page: more rows than a page,
// each with a file of its own, and every one is read.
func TestTheReadOfTheRowsIsEveryRowInPages(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)
	other := k.another(t, k.ctx, "other")

	const n = 1003
	want := map[asset.Ref]bool{}
	for i := range n {
		tenant := k.Tenant
		if i%2 == 1 {
			tenant = other
		}
		a, err := k.Assets.Claim(k.ctx, tenant, pdpb.Asset_builder{Embedded: []byte(fmt.Sprintf("manual %d", i))}.Build())
		x.NoError(err)
		_, err = k.Ungated.Robot().Add(k.ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: tenant.Bytes()}.Build(),
			Alias:  fmt.Sprintf("arm-%04d", i),
			Manual: a,
		}.Build())
		x.NoError(err)
		want[asset.Ref{Tenant: tenant, Digest: a.GetRef().GetDigest()}] = true
	}

	got := map[asset.Ref]int{}
	for r, err := range pd.AssetRefs(k.ctx, k.Ent) {
		x.NoError(err)
		got[r]++
	}
	x.Len(got, n)
	for r := range want {
		x.Equal(1, got[r], "%v", r)
	}
}
