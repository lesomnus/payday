package cmd_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/asset"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The files a row lets go of (payday#416), through the app: written on rows by
// the gate's claim, read back off the rows by the generated `pd.AssetRefs`, and
// compared with the store by `pd.AssetTidy` -- one pass of the loop
// `pd.AssetSweeping` that `serve.go` puts on the spin list -- on a store of the
// test's over the same files, whose clock the test sets. A file's times are the
// store's own, taken by the wall's clock as it claims or moves one, so the
// clock is set against them: [keep.aHoldAfter].

// keep is an app whose files are in memory -- or in its database, with
// `PDTEST_ASSETS=database` ([assetsIn]) -- and a store over them whose clock
// the test sets.
type keep struct {
	*built
	ctx    context.Context
	stores flob.Stores
	hold   time.Duration
	now    time.Time

	// clocked is the store the passes are run on.
	clocked *asset.Store
}

func keeping416(t *testing.T) *keep {
	t.Helper()
	if !assetsInDatabase(t) {
		return keepingOn(t, flob.NewMemStores())
	}

	// The app's own, from its configuration, and the test's a second handle
	// on the same tables.
	b, ctx := buildFrom(t, cmd.Config{
		Db:     dbOf(t),
		Watch:  config.WatchConfig{Broker: config.BrokerMemory},
		Assets: config.AssetsConfig{Database: true},
	})
	return keepingBy(t, b, ctx, sqlStoresOf(t, b.Server))
}

func keepingOn(t *testing.T, stores flob.Stores) *keep {
	t.Helper()

	b, ctx := buildFrom(t, cmd.Config{
		Db:          dbOf(t),
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		AssetStores: stores,
	})
	return keepingBy(t, b, ctx, stores)
}

// keepingBy is the test's store over `stores`, which are where `b` keeps its
// files.
func keepingBy(t *testing.T, b *built, ctx context.Context, stores flob.Stores) *keep {
	t.Helper()

	k := &keep{built: b, ctx: ctx, stores: stores, hold: time.Hour}
	var err error
	k.clocked, err = asset.New(stores, asset.Options{Hold: k.hold, Now: func() time.Time { return k.now }})
	require.NoError(t, err)

	return k
}

// aHoldAfter sets the clock a little more than a hold after `at`, and waits on
// the wall's clock until whatever a pass takes from now on is taken after the
// clock's cut: a file moved by the pass is not old by the time the same pass
// sweeps the inboxes.
func (k *keep) aHoldAfter(at time.Time) {
	time.Sleep(time.Until(at.Add(50 * time.Millisecond)))
	k.now = at.Add(k.hold).Add(25 * time.Millisecond)
}

// pass is one pass of the loop, as this build runs it.
func (k *keep) pass(t *testing.T, opts ...pd.AssetOption) asset.Tidied {
	t.Helper()
	v, err := pd.AssetTidy(k.ctx, k.Ent, k.clocked, opts...)
	require.NoError(t, err)
	return v
}

// added is when the namespace `ns` of `tenant` last took `digest`.
func (k *keep) added(t *testing.T, inbox bool, tenant pdid.Id, digest string) time.Time {
	t.Helper()
	ns := "asset-"
	if inbox {
		ns = "inbox-"
	}
	info, err := k.stores.Use(ns+tenant.String()).Stat(k.ctx, flob.Digest(digest))
	require.NoError(t, err)
	at, err := info.Added(k.ctx)
	require.NoError(t, err)
	return at
}

// where is whether the file is downloaded, and whether the tenant's inbox
// holds it.
func (k *keep) where(t *testing.T, tenant pdid.Id, digest string) (downloaded bool, inbox bool) {
	t.Helper()
	r, _, _, err := k.Assets.Open(k.ctx, tenant, digest)
	switch {
	case err == nil:
		r.Close()
		downloaded = true
	case status.Code(err) != codes.NotFound:
		require.NoError(t, err)
	}

	_, err = k.stores.Use("inbox-"+tenant.String()).Stat(k.ctx, flob.Digest(digest))
	if !errors.Is(err, flob.ErrNotExist) {
		require.NoError(t, err)
		inbox = true
	}

	return downloaded, inbox
}

// robot is a robot of the test's tenant with `content` as its manual, written
// through the gate, and the digest the row holds. Its upload is swept, as a
// day's sweep would: what is left is the file the row claimed.
func (k *keep) robot(t *testing.T, alias string, content string) (*app.Robot, string) {
	t.Helper()
	v, err := k.Walled.Robot().Add(k.as(k.ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: k.Tenant.Bytes()}.Build(),
		Alias:  alias,
		Manual: uploadedFor(t, k.built, k.ctx, k.Tenant, content),
	}.Build())
	require.NoError(t, err)
	d := v.GetManual().GetRef().GetDigest()
	k.swept(t, k.Tenant, d)
	return v, d
}

// swept is the inbox's upload of each of `digests` taken away, as a sweep
// takes an upload a day old: what is left is what the claims linked.
func (k *keep) swept(t *testing.T, tenant pdid.Id, digests ...string) {
	t.Helper()
	for _, d := range digests {
		require.NoError(t, k.stores.Use("inbox-"+tenant.String()).Erase(k.ctx, flob.Digest(d)))
	}
}

// TestAFileARowLetGoOfLeavesAHoldOnAndIsGoneAHoldAfter: a row erased for
// good, a field changed to another file, and a field cleared each let go of
// a file. Before the hold the file is downloaded; a pass after it, it is not,
// and waits in the inbox; and a pass a hold after that, it is in neither.
func TestAFileARowLetGoOfLeavesAHoldOnAndIsGoneAHoldAfter(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)
	as := k.as(k.ctx)

	lead, _ := k.robot(t, "lead", "the lead's manual")
	follow, _ := k.robot(t, "follow", "the follower's manual")
	pairing, err := k.Walled.Pairing().Add(as, app.PairingAddRequest_builder{
		Lead:   app.RobotRef_builder{Id: lead.GetId()}.Build(),
		Follow: app.RobotRef_builder{Id: follow.GetId()}.Build(),
		Plan:   uploadedFor(t, k.built, k.ctx, k.Tenant, "a plan erased with its pairing"),
	}.Build())
	x.NoError(err)
	erased := pairing.GetPlan().GetRef().GetDigest()

	changed, was := k.robot(t, "changed", "a manual replaced")
	cleared, gone := k.robot(t, "cleared", "a manual cleared")
	k.swept(t, k.Tenant, erased, was, gone)

	_, err = k.Walled.Pairing().Erase(as, app.PairingRef_builder{Id: pairing.GetId()}.Build())
	x.NoError(err)
	replaced := uploadedFor(t, k.built, k.ctx, k.Tenant, "the manual that replaced it")
	_, err = k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: changed.GetId()}.Build(),
		Manual:           replaced,
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	k.swept(t, k.Tenant, replaced.GetRef().GetDigest())
	_, err = k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: cleared.GetId()}.Build(),
		ManualNull:       z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	files := []string{erased, was, gone}

	// Not yet: each was claimed less than a hold ago.
	k.now = k.added(t, false, k.Tenant, gone).Add(k.hold).Add(-time.Minute)
	v := k.pass(t)
	x.True(v.Compares)
	x.Zero(v.Moved)
	for _, d := range files {
		down, _ := k.where(t, k.Tenant, d)
		x.True(down, "%s was taken before the hold", d)
	}

	k.aHoldAfter(k.added(t, false, k.Tenant, gone))
	v = k.pass(t)
	x.Equal(3, v.Moved)
	x.Zero(v.Swept)
	for _, d := range files {
		down, inbox := k.where(t, k.Tenant, d)
		x.False(down, "%s is downloaded a hold after its row let go of it", d)
		x.True(inbox, "%s is not waiting in the inbox", d)
	}

	// What the rows still refer to is downloaded, the manual that replaced
	// one among it.
	got, err := k.Ungated.Robot().Get(k.ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: changed.GetId()}.Build()}.Build())
	x.NoError(err)
	down, _ := k.where(t, k.Tenant, got.GetManual().GetRef().GetDigest())
	x.True(down)

	k.aHoldAfter(k.added(t, true, k.Tenant, gone))
	v = k.pass(t)
	x.Equal(3, v.Swept)
	for _, d := range files {
		down, inbox := k.where(t, k.Tenant, d)
		x.False(down)
		x.False(inbox, "%s is in the store a hold after it was moved", d)
	}
}

// TestAFileAnotherRowRefersToStays: a file two rows of a tenant share stays
// when one lets go of it. And a tenant's file is its own: the same bytes
// held by another tenant's row are no reason to keep this tenant's.
func TestAFileAnotherRowRefersToStays(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)
	as := k.as(k.ctx)
	other := k.another(t, k.ctx, "other")

	one, shared := k.robot(t, "one", "a manual two robots share")
	_, again := k.robot(t, "two", "a manual two robots share")
	x.Equal(shared, again)

	_, err := k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: one.GetId()}.Build(),
		ManualNull:       z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)

	// The same bytes claimed for the other tenant, by a row of its own; and
	// this tenant holds them with no row of its referring to them.
	only := "bytes this tenant holds and only the other refers to"
	theirs := uploadedFor(t, k.built, k.ctx, other, only)
	_, err = k.Ungated.Robot().Add(k.ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.Bytes()}.Build(),
		Alias:  "theirs",
		Manual: must(k.Assets.Claim(k.ctx, other, theirs)),
	}.Build())
	x.NoError(err)
	mine := uploadedFor(t, k.built, k.ctx, k.Tenant, only)
	_, err = k.Assets.Claim(k.ctx, k.Tenant, mine)
	x.NoError(err)
	k.swept(t, k.Tenant, shared, mine.GetRef().GetDigest())
	k.swept(t, other, theirs.GetRef().GetDigest())

	k.aHoldAfter(k.added(t, false, k.Tenant, mine.GetRef().GetDigest()))
	v := k.pass(t)
	x.Equal(1, v.Moved)

	down, _ := k.where(t, k.Tenant, shared)
	x.True(down, "a file another row of the tenant refers to was taken")
	down, inbox := k.where(t, k.Tenant, mine.GetRef().GetDigest())
	x.False(down, "a file only another tenant's row refers to was kept in this one")
	x.True(inbox)
	down, _ = k.where(t, other, theirs.GetRef().GetDigest())
	x.True(down, "the other tenant's file was taken")
}

// TestARowErasedByAStampHoldsItsFile: a robot is erased softly -- stamped,
// and kept, so that it can come back -- and its file stays with it.
func TestARowErasedByAStampHoldsItsFile(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	v, d := k.robot(t, "stamped", "the manual of a robot erased softly")
	k.swept(t, k.Tenant, d)
	_, err := k.Walled.Robot().Erase(k.as(k.ctx), app.RobotRef_builder{Id: v.GetId()}.Build())
	x.NoError(err)
	_, err = k.Walled.Robot().Get(k.as(k.ctx), app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: v.GetId()}.Build()}.Build())
	x.Equal(codes.NotFound, status.Code(err), "the robot was not erased")

	k.aHoldAfter(k.added(t, false, k.Tenant, d))
	w := k.pass(t)
	x.Zero(w.Moved)
	down, _ := k.where(t, k.Tenant, d)
	x.True(down, "the file of a row erased by a stamp was taken")
}

// TestAFileClaimedForAWriteThatFailedLeaves: the gate claims before the write,
// and a write refused behind it -- an alias taken -- leaves a file no row
// refers to, which goes a hold after the claim.
func TestAFileClaimedForAWriteThatFailedLeaves(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	k.robot(t, "taken", "the first robot's manual")
	a := uploadedFor(t, k.built, k.ctx, k.Tenant, "a manual whose robot was never written")
	_, err := k.Walled.Robot().Add(k.as(k.ctx), app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: k.Tenant.Bytes()}.Build(),
		Alias:  "taken",
		Manual: a,
	}.Build())
	x.Equal(codes.AlreadyExists, status.Code(err), err)
	d := a.GetRef().GetDigest()
	down, _ := k.where(t, k.Tenant, d)
	x.True(down, "the claim made before the write did not happen: nothing to try")
	k.swept(t, k.Tenant, d)

	k.aHoldAfter(k.added(t, false, k.Tenant, d))
	v := k.pass(t)
	x.Equal(1, v.Moved)
	down, inbox := k.where(t, k.Tenant, d)
	x.False(down)
	x.True(inbox)
}

// TestAFileJustClaimedIsNotTaken: a file claimed a moment ago, whose row is
// not written yet, stays however old its upload; and a file claimed long ago
// and claimed again counts its hold from the second claim.
func TestAFileJustClaimedIsNotTaken(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	old, d := k.robot(t, "old", "a manual claimed long ago, and again")
	k.swept(t, k.Tenant, d)
	_, err := k.Walled.Robot().Patch(k.as(k.ctx), app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: old.GetId()}.Build(),
		ManualNull:       z.Ptr(true),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)
	first := k.added(t, false, k.Tenant, d)

	// Its next write has claimed it, and not yet committed.
	time.Sleep(50 * time.Millisecond)
	_, err = k.Assets.Claim(k.ctx, k.Tenant, pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: d}.Build()}.Build())
	x.NoError(err)
	fresh := uploadedFor(t, k.built, k.ctx, k.Tenant, "a manual claimed a moment ago")
	_, err = k.Assets.Claim(k.ctx, k.Tenant, fresh)
	x.NoError(err)

	// A hold after the first claim, and not after the second.
	k.now = first.Add(k.hold).Add(25 * time.Millisecond)
	v := k.pass(t)
	x.Zero(v.Moved)
	for _, f := range []string{d, fresh.GetRef().GetDigest()} {
		down, _ := k.where(t, k.Tenant, f)
		x.True(down, "%s was taken while a write that claimed it may still commit", f)
	}
}

// overlapping is memory stores where the erase of one file from a tenant's
// namespace runs `hook` first: what a write that claims the file in the
// moment a pass moves it looks like, the claim landing between the pass's
// last look at the file and its erase.
type overlapping struct {
	*flob.MemStores
	digest string
	hook   func()
}

func (s *overlapping) Use(id string) flob.Store {
	return overlapped{Store: s.MemStores.Use(id), id: id, s: s}
}

type overlapped struct {
	flob.Store
	id string
	s  *overlapping
}

func (o overlapped) Unwrap() flob.Store { return o.Store }

func (o overlapped) Erase(ctx context.Context, d flob.Digest) error {
	if h := o.s.hook; h != nil && strings.HasPrefix(o.id, "asset-") && string(d) == o.s.digest {
		o.s.hook = nil
		h()
	}
	return o.Store.Erase(ctx, d)
}

// TestAFileMovedAsARowReferredToItComesBack: a pass moves a file in the
// moment a write claims it and commits, so the row refers to a file that is
// not downloaded; the next pass of the loop finds it in the inbox, links it
// back, and says so in the log by tenant and digest.
func TestAFileMovedAsARowReferredToItComesBack(t *testing.T) {
	x := require.New(t)
	stores := &overlapping{MemStores: flob.NewMemStores()}
	k := keepingOn(t, stores)
	as := k.as(k.ctx)

	v, d := k.robot(t, "arm", "a manual let go of, and written again")
	k.swept(t, k.Tenant, d)
	ref := app.RobotRef_builder{Id: v.GetId()}.Build()
	_, err := k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{Ref: ref, ManualNull: z.Ptr(true), DateUpdatedForce: z.Ptr(true)}.Build())
	x.NoError(err)

	stores.digest = d
	stores.hook = func() {
		_, err := k.Walled.Robot().Patch(as, app.RobotPatchRequest_builder{
			Ref:              ref,
			Manual:           pdpb.Asset_builder{Ref: pdpb.Asset_Ref_builder{Digest: d}.Build()}.Build(),
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		x.NoError(err)
	}
	k.aHoldAfter(k.added(t, false, k.Tenant, d))
	w := k.pass(t)
	x.Nil(stores.hook, "the write did not meet the move")
	x.Equal(1, w.Moved)
	got, err := k.Walled.Robot().Get(as, app.RobotGetRequest_builder{Ref: ref}.Build())
	x.NoError(err)
	x.Equal(d, got.GetManual().GetRef().GetDigest())
	down, inbox := k.where(t, k.Tenant, d)
	x.False(down, "the overlap did not happen: nothing to try")
	x.True(inbox)

	// The loop as `serve.go` builds it, for one pass, with its log read.
	l := &said{}
	ctx, cancel := context.WithCancel(log.Into(k.ctx, slog.New(slog.NewTextHandler(l, nil))))
	done := make(chan error, 1)
	go func() { done <- pd.AssetSweeping(k.Ent, k.clocked, time.Hour).Spin(ctx) }()
	x.Eventually(func() bool { return strings.Contains(l.String(), "linked them back") }, 10*time.Second, 10*time.Millisecond)
	cancel()
	x.NoError(<-done)

	x.Contains(l.String(), k.Tenant.String()+"/"+d)
	down, _ = k.where(t, k.Tenant, d)
	x.True(down, "the row's file was not linked back")
}

// TestAPassOfABuildThatDoesNotKnowAColumnIsUndone: while a deploy rolls, a
// process of the build before may run the pass, and that build knew nothing of
// a column the new one added. What only that column refers to is moved, and
// comes back when the new build passes within the hold. After the hold it is
// gone -- which is why two builds must not run side by side for longer.
//
// The old build is this one's read of the rows without the robots' manuals:
// the files every other column refers to, and none of that one's.
func TestAPassOfABuildThatDoesNotKnowAColumnIsUndone(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	_, d := k.robot(t, "arm", "a manual in a column the old build does not know")
	k.swept(t, k.Tenant, d)
	oldBuild := func(yield func(asset.Ref, error) bool) {
		for r, err := range pd.AssetRefs(k.ctx, k.Ent) {
			if err == nil && r.Digest == d {
				continue
			}
			if !yield(r, err) {
				return
			}
		}
	}

	k.aHoldAfter(k.added(t, false, k.Tenant, d))
	v, err := k.clocked.Tidy(k.ctx, oldBuild)
	x.NoError(err)
	x.Equal(1, v.Moved)
	down, _ := k.where(t, k.Tenant, d)
	x.False(down)

	v = k.pass(t)
	x.Equal([]asset.Ref{{Tenant: k.Tenant, Digest: d}}, v.Healed)
	down, _ = k.where(t, k.Tenant, d)
	x.True(down, "the new build did not put back what the old one moved")

	// And once more, with the new build away for longer than the hold.
	k.aHoldAfter(k.added(t, false, k.Tenant, d))
	_, err = k.clocked.Tidy(k.ctx, oldBuild)
	x.NoError(err)
	k.aHoldAfter(k.added(t, true, k.Tenant, d))
	_, err = k.clocked.Tidy(k.ctx, oldBuild)
	x.NoError(err)
	v = k.pass(t)
	x.Equal([]asset.Ref{{Tenant: k.Tenant, Digest: d}}, v.Lost)
}

// TestEraseNowPassesOverWhatARowRefersTo: what an app that forgets a person
// erases now goes from both namespaces at once, and a file a row still refers
// to is passed over and said to be. A digest the app keeps elsewhere and
// says so is passed over too.
func TestEraseNowPassesOverWhatARowRefersTo(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	_, held := k.robot(t, "arm", "a manual a robot refers to")
	uploadedFor(t, k.built, k.ctx, k.Tenant, "a manual a robot refers to")
	gone := uploadedFor(t, k.built, k.ctx, k.Tenant, "a portrait of a person forgotten")
	_, err := k.Assets.Claim(k.ctx, k.Tenant, gone)
	x.NoError(err)
	elsewhere := uploadedFor(t, k.built, k.ctx, k.Tenant, "a file the app refers to from a column of its own")
	_, err = k.Assets.Claim(k.ctx, k.Tenant, elsewhere)
	x.NoError(err)
	also := pd.AssetsReferredBy(func(context.Context) iter.Seq2[asset.Ref, error] {
		return func(yield func(asset.Ref, error) bool) {
			yield(asset.Ref{Tenant: k.Tenant, Digest: elsewhere.GetRef().GetDigest()}, nil)
		}
	})

	erased, kept, err := pd.AssetErase(k.ctx, k.Ent, k.Assets, k.Tenant, []string{held, gone.GetRef().GetDigest(), elsewhere.GetRef().GetDigest()}, also)
	x.NoError(err)
	x.Equal([]string{gone.GetRef().GetDigest()}, erased)
	x.Equal([]string{held, elsewhere.GetRef().GetDigest()}, kept)

	down, inbox := k.where(t, k.Tenant, gone.GetRef().GetDigest())
	x.False(down)
	x.False(inbox, "erased now, and still waiting in the inbox")
	for _, d := range []string{held, elsewhere.GetRef().GetDigest()} {
		down, inbox := k.where(t, k.Tenant, d)
		x.True(down, "%s was erased while a row refers to it", d)
		x.True(inbox, "%s was erased from the inbox", d)
	}
}

// TestATenantEmptiedIsNotListed: a tenant that leaves is emptied, and its
// namespaces are no more.
func TestATenantEmptiedIsNotListed(t *testing.T) {
	x := require.New(t)
	k := keeping416(t)

	k.robot(t, "arm", "a manual of a tenant that leaves")
	uploadedFor(t, k.built, k.ctx, k.Tenant, "an upload of a tenant that leaves")

	n, err := k.Assets.Empty(k.ctx, k.Tenant)
	x.NoError(err)
	x.Equal(2, n, "the manual in the namespace, and the upload in the inbox")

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

// TestServeRunsTheLoopThatCompares: the loop `cmd.Build` puts on the spin list
// as `payday.asset` is the one that compares, and not only the inboxes'
// sweep: run for a pass, on a hold short enough to wait out, a file no row
// refers to stops being downloaded.
func TestServeRunsTheLoopThatCompares(t *testing.T) {
	x := require.New(t)
	hold := 50 * time.Millisecond
	b, ctx := buildFrom(t, cmd.Config{
		Db:          dbOf(t),
		Watch:       config.WatchConfig{Broker: config.BrokerMemory},
		Assets:      config.AssetsConfig{Hold: hold},
		AssetStores: flob.NewMemStores(),
	})

	a := uploadedFor(t, b, ctx, b.Tenant, "claimed, and no row ever written")
	_, err := b.Assets.Claim(ctx, b.Tenant, a)
	x.NoError(err)
	time.Sleep(3 * hold)

	var loop interface{ Spin(context.Context) error }
	for _, v := range b.Spin {
		if n, ok := v.(interface {
			SpinName() string
			Spin(context.Context) error
		}); ok && n.SpinName() == "payday.asset" {
			loop = n
		}
	}
	x.NotNil(loop, "no loop of the files on the spin list")

	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- loop.Spin(run) }()
	x.Eventually(func() bool {
		_, _, _, err := b.Assets.Open(ctx, b.Tenant, a.GetRef().GetDigest())
		return status.Code(err) == codes.NotFound
	}, 10*time.Second, 10*time.Millisecond, "the loop on the spin list does not take a file no row refers to")
	cancel()
	x.NoError(<-done)
}
