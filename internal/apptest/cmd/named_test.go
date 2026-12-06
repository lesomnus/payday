package cmd_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/admission"
	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// stepsRead counts the gate's reads of a tenant a name goes through, read off
// the driver: a statement of its own that selects a tenant, which a name the
// server behind matches in its own query never is.
//
// Quotes are taken out first, so that SQLite's and PostgreSQL's spellings of
// it are one.
type stepsRead struct {
	mu sync.Mutex
	n  int
}

func (r *stepsRead) on(drv dialect.Driver) dialect.Driver {
	unquote := strings.NewReplacer("`", "", `"`, "")
	return dialect.DebugWithContext(drv, func(_ context.Context, vs ...any) {
		q := unquote.Replace(fmt.Sprint(vs...))
		if !strings.Contains(q, "query=SELECT tenant.id,") || !strings.Contains(q, "FROM tenant WHERE") {
			return
		}

		r.mu.Lock()
		defer r.mu.Unlock()
		r.n++
	})
}

func (r *stepsRead) take() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.n
	r.n = 0
	return n
}

// wholeAnswer is the whole of what a caller is answered: the status, code,
// message and details, or the response, as bytes.
func wholeAnswer(t *testing.T) func(v proto.Message, err error) []byte {
	return func(v proto.Message, err error) []byte {
		t.Helper()
		if err != nil {
			v = status.Convert(err).Proto()
		}
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(v)
		require.NoError(t, err)

		return b
	}
}

// namedThroughStacks are the stacks a name through another tenant is tried
// on, each with the gate in front: what is behind it decides how much of a
// write it does before it looks for the row, and every one of them answers
// alike.
func namedThroughStacks(t *testing.T) map[string]func(b *built) app.Server {
	return map[string]func(b *built) app.Server{
		"walled, with the trail and the watch recording": func(b *built) app.Server {
			return walledRecording(t, b, nil, bare.Recorders{pd.Recorder(audit.Contents{}), pd.WatchRecorder(b.Watch)})
		},
		"walled, with a recorder that takes a row's previous image": func(b *built) app.Server {
			return walledRecording(t, b, nil, bare.Recorders{
				pd.Recorder(audit.Contents{}),
				pd.ResourceRecorder(b.Watch, false, nil, resource.RecorderOptions{Previous: true}),
			})
		},
		"walled, with an admission policy": func(b *built) app.Server {
			return admitted(t, b, admission.Func(func(context.Context, admission.Call) error { return nil }),
				admission.Options{Entities: []string{"app.Robot", "app.Holder"}})
		},
		"the app's own": func(b *built) app.Server { return b.Walled },
	}
}

// namesThrough are references by name to a row of `b`'s tenant's entity, by
// `slug`: through another tenant that has the name, through it without, through
// a tenant there is none of, and by those tenants' aliases -- and last, a name
// nobody has in the caller's own tenant, by its key and by its alias, which is
// what every other is answered as.
func namesThrough[R any](b *built, other *app.Tenant, alias string, slug func(*app.TenantRef, string) R) map[string]R {
	byId := func(id []byte) *app.TenantRef { return app.TenantRef_builder{Id: id}.Build() }
	byAlias := func(v string) *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr(v)}.Build() }
	return map[string]R{
		"a name another tenant has":                  slug(byId(other.GetId()), alias),
		"a name another tenant does not have":        slug(byId(other.GetId()), "nobody"),
		"a name through a tenant there is none of":   slug(byId(pdid.New(pd.TenantDomain).Bytes()), alias),
		"a name another tenant has, by its alias":    slug(byAlias(other.GetAlias()), alias),
		"a name through a tenant alias nobody has":   slug(byAlias("nowhere"), alias),
		"a name nobody has in the caller's tenant":   slug(byId(b.Tenant.Bytes()), "nobody"),
		"the same, the caller's tenant by its alias": slug(byAlias("acme"), "nobody"),
	}
}

const nobodyHere = "a name nobody has in the caller's tenant"

// TestANameThroughARowTheCallerCannotSeeIsANameOfNoRow: a reference by name
// is a path -- a robot's slug goes through its tenant -- and a name whose
// path goes through a tenant the caller cannot see names no row the caller
// can reach. Every verb that takes the entity's reference answers it as it
// answers a name nobody has in the caller's own tenant, the same bytes --
// code, message and details, or an Erase's response -- whether the other
// tenant has that name, has not, or is not there at all, and however the
// tenant is named; on every stack the gate is in front of, whatever it does
// before it looks for the row. And the row behind the wall is not touched.
//
// A robot and a holder, the two entities of this app named by a slug: each
// is named through its tenant.
func TestANameThroughARowTheCallerCannotSeeIsANameOfNoRow(t *testing.T) {
	for stack, stackOf := range namedThroughStacks(t) {
		t.Run(stack, func(t *testing.T) {
			// A database of its own: an admission policy hooks the client it
			// is built on.
			b, ctx := build(t)
			other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
			require.NoError(t, err)
			robot, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
				Alias:  "x",
			}.Build())
			require.NoError(t, err)
			holder, err := b.Ungated.Holder().Add(ctx, app.HolderAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
				Alias:  "x",
			}.Build())
			require.NoError(t, err)

			s := stackOf(b)
			in := b.as(ctx)

			robots := namesThrough(b, other, "x", func(tenant *app.TenantRef, alias string) *app.RobotRef {
				return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
			})
			holders := namesThrough(b, other, "x", func(tenant *app.TenantRef, alias string) *app.HolderRef {
				return app.HolderRef_builder{Slug: app.HolderRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
			})

			verbs := map[string]func(name string) (proto.Message, error){
				"Robot.Get": func(name string) (proto.Message, error) {
					return s.Robot().Get(in, app.RobotGetRequest_builder{Ref: robots[name]}.Build())
				},
				"Robot.Patch": func(name string) (proto.Message, error) {
					return s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: robots[name], DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
				},
				// A second fault, which the server behind finds before it
				// looks for the row: answered for it, whatever the name.
				"Robot.Patch with no version": func(name string) (proto.Message, error) {
					return s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: robots[name], Keeper: z.Ptr("k")}.Build())
				},
				"Robot.Apply that writes": func(name string) (proto.Message, error) {
					return s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: robots[name],
						Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k")))}.Build())
				},
				"Robot.Apply that only tests": func(name string) (proto.Message, error) {
					return s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: robots[name],
						Patch: patch.MustNewUntyped(patch.Target(patch.Name("alias")).Test(patch.Str("x")))}.Build())
				},
				"Robot.Erase": func(name string) (proto.Message, error) {
					return s.Robot().Erase(in, robots[name])
				},
				"Holder.Get": func(name string) (proto.Message, error) {
					return s.Holder().Get(in, app.HolderGetRequest_builder{Ref: holders[name]}.Build())
				},
				"Holder.Patch": func(name string) (proto.Message, error) {
					return s.Holder().Patch(in, app.HolderPatchRequest_builder{Ref: holders[name], DateUpdatedForce: z.Ptr(true), Name: z.Ptr("n")}.Build())
				},
				"Holder.Apply": func(name string) (proto.Message, error) {
					return s.Holder().Apply(in, app.HolderApplyRequest_builder{Ref: holders[name],
						Patch: patch.MustNewUntyped(patch.Target(patch.Name("name")).Assign(patch.Str("n")))}.Build())
				},
				"Holder.Erase": func(name string) (proto.Message, error) {
					return s.Holder().Erase(in, holders[name])
				},
			}
			for verb, call := range verbs {
				t.Run(verb, func(t *testing.T) {
					want := wholeAnswer(t)(call(nobodyHere))
					for name := range robots {
						require.Equal(t, want, wholeAnswer(t)(call(name)), "%s, answered otherwise than %s", name, nobodyHere)
					}
				})
			}

			// What a name nobody has is answered is NotFound, or an Erase
			// that erased nothing, as it is with nothing in front.
			_, err = s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: robots[nobodyHere], DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
			require.Equal(t, codes.NotFound, status.Code(err), "%v", err)
			erased, err := s.Robot().Erase(in, robots[nobodyHere])
			require.NoError(t, err)
			require.False(t, erased.GetErased())

			got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: robot.GetId()}.Build()}.Build())
			require.NoError(t, err)
			require.Empty(t, got.GetKeeper(), "the robot behind the wall was written")
			require.False(t, got.HasDateErased(), "the robot behind the wall was erased")
			theirs, err := b.Ungated.Holder().Get(ctx, app.HolderGetRequest_builder{Ref: app.HolderRef_builder{Id: holder.GetId()}.Build()}.Build())
			require.NoError(t, err)
			require.Empty(t, theirs.GetName(), "the holder behind the wall was written")
			require.False(t, theirs.HasDateErased(), "the holder behind the wall was erased")
		})
	}
}

// TestAFilterOrAWatchByANameThroughAnotherTenantIsANameOfNoRow: a List's
// filter by `ref`, and a Watch, which opens on the rows its filters name, take
// a name as a Get does -- the name and the wall in one query -- and answer
// one through a tenant the caller cannot see as one nobody has: the same
// empty page, the same refusal. And so do the RPCs of this app's own that
// take a robot's reference, which read it with that Get.
func TestAFilterOrAWatchByANameThroughAnotherTenantIsANameOfNoRow(t *testing.T) {
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	_, err = b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "x",
	}.Build())
	require.NoError(t, err)
	in := b.as(ctx)
	s := b.Walled

	robots := namesThrough(b, other, "x", func(tenant *app.TenantRef, alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
	})
	filtered := func(ref *app.RobotRef) []*app.RobotFilter {
		return []*app.RobotFilter{app.RobotFilter_builder{Ref: ref}.Build()}
	}
	verbs := map[string]func(name string) (proto.Message, error){
		"List": func(name string) (proto.Message, error) {
			return s.Robot().List(in, app.RobotListRequest_builder{Filters: filtered(robots[name])}.Build())
		},
		"Watch": func(name string) (proto.Message, error) {
			return nil, s.Robot().Watch(app.RobotWatchRequest_builder{Filters: filtered(robots[name])}.Build(), newFakeStream(in))
		},
		"Seal": func(name string) (proto.Message, error) { return s.Robot().Seal(in, robots[name]) },
		"Survey": func(name string) (proto.Message, error) {
			return s.Robot().Survey(in, robots[name])
		},
		"TokenScope": func(name string) (proto.Message, error) {
			return s.Robot().TokenScope(in, robots[name])
		},
	}
	for verb, call := range verbs {
		t.Run(verb, func(t *testing.T) {
			want := wholeAnswer(t)(call(nobodyHere))
			for name := range robots {
				require.Equal(t, want, wholeAnswer(t)(call(name)), "%s, answered otherwise than %s", name, nobodyHere)
			}
		})
	}

	res, err := s.Robot().List(in, app.RobotListRequest_builder{Filters: filtered(robots[nobodyHere])}.Build())
	require.NoError(t, err)
	require.Empty(t, res.GetItems())
}

// TestARowANameGoesThroughIsReadOnceATransaction: what the gate reads of a
// write by name is one read for each row the name goes through -- a robot's
// slug, its tenant -- and nothing for a write by key, which names nothing it
// could be read through. Remembered as an edge's read is, for the rest of a
// transaction begun with `dialect.BeginTx`, of a tenant named by key; read
// every time otherwise, and of a tenant named by its alias, which may be
// another tenant's by the next write.
//
// A Get and an Erase are not read for: their own query is the name and the
// wall together.
func TestARowANameGoesThroughIsReadOnceATransaction(t *testing.T) {
	b, ctx := build(t)
	robot := b.robot(t, ctx, b.Tenant, "arm")
	in := b.as(ctx)
	byKey := app.RobotRef_builder{Id: robot}.Build()
	slug := func(tenant *app.TenantRef) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr("arm")}.Build()}.Build()
	}
	bySlug := slug(app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build())
	byAlias := slug(app.TenantRef_builder{Alias: z.Ptr("acme")}.Build())
	patch := func(s app.Server, ref *app.RobotRef) {
		t.Helper()
		_, err := s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
		require.NoError(t, err)
	}

	for _, tc := range []struct {
		what  string
		begun bool
		ref   *app.RobotRef
		want  int
	}{
		{"by key, in no transaction", false, byKey, 0},
		{"by key, in a transaction", true, byKey, 0},
		{"by a slug, its tenant by key, in no transaction", false, bySlug, 3},
		{"by a slug, its tenant by key, in a transaction", true, bySlug, 1},
		{"by a slug, its tenant by alias, in a transaction", true, byAlias, 3},
	} {
		t.Run(tc.what, func(t *testing.T) {
			x := require.New(t)
			r := &stepsRead{}
			drv := r.on(b.Drv)
			if tc.begun {
				v, tx, err := dialect.BeginTx(ctx, drv)
				x.NoError(err)
				defer tx.Commit()
				drv = v
			}
			s, err := enttx.Rebind(b.Walled, drv)
			x.NoError(err)

			for range 3 {
				patch(s, tc.ref)
			}
			x.Equal(tc.want, r.take(), "the gate's reads of the tenant")
		})
	}

	t.Run("a Get and an Erase by a slug", func(t *testing.T) {
		x := require.New(t)
		r := &stepsRead{}
		s, err := enttx.Rebind(b.Walled, r.on(b.Drv))
		x.NoError(err)

		_, err = s.Robot().Get(in, app.RobotGetRequest_builder{Ref: bySlug}.Build())
		x.NoError(err)
		_, err = s.Robot().Erase(in, bySlug)
		x.NoError(err)
		x.Equal(0, r.take())
	})
}

// TestASinkWithNoGateInFrontDoesNotReadWhatANameGoesThrough is the limit the
// permissions guide gives a stack with no gate in front: it is the gate that
// reads the rows a write's own reference is named through, so the walled sink
// alone reads none of them, and what a write by name through a row the caller
// cannot see is answered there is the server's. What it writes is still the
// wall's: the row behind it is not touched.
func TestASinkWithNoGateInFrontDoesNotReadWhatANameGoesThrough(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "x",
	}.Build())
	x.NoError(err)

	r := &stepsRead{}
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
	x.NoError(err)
	ungated, err := enttx.Rebind[app.Server](sink, r.on(b.Drv))
	x.NoError(err)
	gated, err := app.Build(sink, pd.GateBuild())
	x.NoError(err)
	gated, err = enttx.Rebind(gated, r.on(b.Drv))
	x.NoError(err)

	for _, tenant := range [][]byte{other.GetId(), b.Tenant.Bytes()} {
		ref := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
			Tenant: app.TenantRef_builder{Id: tenant}.Build(),
			Alias:  z.Ptr("x"),
		}.Build()}.Build()
		req := app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build()

		_, err = ungated.Robot().Patch(b.as(ctx), req)
		x.Equal(codes.NotFound, status.Code(err), "%v", err)
		x.Equal(0, r.take(), "the sink alone read what the name goes through")

		_, err = gated.Robot().Patch(b.as(ctx), req)
		x.Equal(codes.NotFound, status.Code(err), "%v", err)
		x.Equal(1, r.take(), "the gate read what the name goes through")
	}

	got, err := b.Ungated.Robot().Get(ctx, app.RobotGetRequest_builder{Ref: app.RobotRef_builder{Id: theirs.GetId()}.Build()}.Build())
	x.NoError(err)
	x.Empty(got.GetKeeper(), "the row behind the wall was written")
}

// TestAStepThatNamesNothingIsRefusedAsTheServerRefusesIt: a slug whose tenant
// names nothing -- no key at all, or a key that is no key -- is no name to
// read a row of, and the gate passes it on: the server behind refuses it in
// its own words and field path, as it does with nothing in front, rather than
// in the words of a read of a tenant.
func TestAStepThatNamesNothingIsRefusedAsTheServerRefusesIt(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "x")

	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
	x.NoError(err)
	gated, err := app.Build(sink, pd.GateBuild())
	x.NoError(err)

	for _, tenant := range []*app.TenantRef{
		app.TenantRef_builder{}.Build(),
		app.TenantRef_builder{Id: []byte("no key")}.Build(),
	} {
		req := app.RobotPatchRequest_builder{
			Ref:              app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr("x")}.Build()}.Build(),
			DateUpdatedForce: z.Ptr(true),
			Keeper:           z.Ptr("k"),
		}.Build()

		_, want := sink.Robot().Patch(b.as(ctx), req)
		x.Equal(codes.InvalidArgument, status.Code(want), "%v", want)
		x.Contains(status.Convert(want).Message(), "slug.tenant")

		_, err := gated.Robot().Patch(b.as(ctx), req)
		sameAnswer(t, want, err)
	}
}

// guardedAlone is a walled Sink with a Guard of `entities` installed and
// asking `d`, and the same Sink with the gate in front.
func guardedAlone(t *testing.T, b *built, d relation.Checker, entities ...string) (sink, gated app.Server) {
	t.Helper()
	g, err := pd.NewRelations(d, relation.Options{Entities: entities})
	require.NoError(t, err)
	s, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
	require.NoError(t, err)
	s = s.WithRelations(g)
	gated, err = app.Build(s, pd.GateBuild())
	require.NoError(t, err)
	return s, gated
}

// checksOf is what the engine was asked, each Check as its method and items.
func checksOf(qs []relation.Query) []string {
	vs := make([]string, len(qs))
	for i, q := range qs {
		vs[i] = fmt.Sprintf("%s %s %v", q.Method, q.By, q.Items)
	}
	return vs
}

// TestTheGateAsksTheRelationsNothingAboutAStep: the gate reads a row a
// write's own name goes through with the caller's scope alone. The relations
// decide the rows of the entity a call is about, and what they do with the
// names a request carries is theirs: with a Guard that decides the write's
// entity, the step's, both or neither, a Patch and an Apply by a name ask the
// engine what they ask with no gate in front -- through the caller's tenant by
// key and by alias, through another tenant by key, with and without the name
// -- and nothing is ever asked under the step's own Get. A tenant the caller
// cannot see, by its alias, is no tenant at all, and the engine is asked no
// more about it than with no gate in front.
func TestTheGateAsksTheRelationsNothingAboutAStep(t *testing.T) {
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	require.NoError(t, err)
	b.robot(t, ctx, idOf(t, other.GetId()), "x")
	b.robot(t, ctx, b.Tenant, "arm")
	in := b.as(ctx)

	byId := func(id []byte) *app.TenantRef { return app.TenantRef_builder{Id: id}.Build() }
	byAlias := func(v string) *app.TenantRef { return app.TenantRef_builder{Alias: z.Ptr(v)}.Build() }
	slug := func(tenant *app.TenantRef, alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
	}
	writes := map[string]func(s app.Server, ref *app.RobotRef) error{
		"Patch": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true)}.Build())
			return err
		},
		"Apply": func(s app.Server, ref *app.RobotRef) error {
			_, err := s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: ref,
				Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k")))}.Build())
			return err
		},
	}
	alike := map[string]*app.RobotRef{
		"through the caller's tenant by key":       slug(byId(b.Tenant.Bytes()), "arm"),
		"through the caller's tenant by alias":     slug(byAlias("acme"), "arm"),
		"a name nobody has in the caller's tenant": slug(byId(b.Tenant.Bytes()), "nobody"),
		"through another tenant that has it":       slug(byId(other.GetId()), "x"),
		"through another tenant without it":        slug(byId(other.GetId()), "nobody"),
	}
	hidden := map[string]*app.RobotRef{
		"through another tenant by alias":   slug(byAlias("other"), "x"),
		"through a tenant alias nobody has": slug(byAlias("nowhere"), "x"),
		"through a tenant there is none of": slug(byId(pdid.New(pd.TenantDomain).Bytes()), "x"),
	}

	for _, entities := range [][]string{{"app.Robot"}, {"app.Tenant"}, {"app.Robot", "app.Tenant"}, {"app.Cell"}, {"*.*"}} {
		d := pdtest.NewEngine(t)
		sink, gated := guardedAlone(t, b, d, entities...)
		for verb, write := range writes {
			for what, ref := range alike {
				t.Run(fmt.Sprint(entities, verb, what), func(t *testing.T) {
					x := require.New(t)
					d.Take()
					want := write(sink, ref)
					alone := checksOf(d.Take())
					got := write(gated, ref)
					x.Equal(alone, checksOf(d.Take()), "what the engine was asked")
					sameAnswer(t, want, got)
				})
			}
			for what, ref := range hidden {
				t.Run(fmt.Sprint(entities, verb, what), func(t *testing.T) {
					x := require.New(t)
					d.Take()
					_ = write(sink, ref)
					alone := d.Take()
					err := write(gated, ref)
					x.Equal(codes.NotFound, status.Code(err), "%v", err)
					qs := d.Take()
					x.LessOrEqual(len(qs), len(alone), "what the engine was asked: %v, and with no gate in front %v", checksOf(qs), checksOf(alone))
					for _, q := range qs {
						x.NotEqual(app.TenantService_Get_FullMethodName, q.By, "the engine was asked about the step: %v", checksOf(qs))
					}
				})
			}
		}
	}

	// A Guard of every entity: a write by a name through a tenant given by
	// key -- the caller's or another's -- is one Check, about the robot, and
	// none about a tenant.
	d := pdtest.NewEngine(t)
	_, gated := guardedAlone(t, b, d, "*.*")
	for what, ref := range alike {
		if ref.GetSlug().GetTenant().HasAlias() {
			continue
		}
		d.Take()
		_ = writes["Patch"](gated, ref)
		qs := d.Take()
		require.Len(t, qs, 1, "%s: %v", what, checksOf(qs))
		for _, it := range qs[0].Items {
			require.Equal(t, "app.Robot", it.Entity, "%s: %v", what, checksOf(qs))
		}
	}
}

// TestACallerRefusedItsTenantsRowWritesItsRobotsByName: an engine may let a
// caller read and write its robots and not read its own tenant's row. The
// gate's read of the tenant a robot's slug goes through is the scope's, so a
// Get, a Patch and an Apply of the robot by its slug -- the tenant by key --
// are made, as they are with no gate in front.
func TestACallerRefusedItsTenantsRowWritesItsRobotsByName(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "arm")
	d := pdtest.NewEngine(t)
	d.Refuse(b.Tenant)
	s := guarded(t, b, d, relation.Options{Entities: []string{"*.*"}})
	in := b.as(ctx)
	ref := app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  z.Ptr("arm"),
	}.Build()}.Build()

	_, err := s.Robot().Get(in, app.RobotGetRequest_builder{Ref: ref}.Build())
	x.NoError(err, "Get")
	_, err = s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
	x.NoError(err, "Patch")
	v, err := s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: ref,
		Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k2")))}.Build())
	x.NoError(err, "Apply")
	x.Equal("k2", v.GetKeeper())

	// And the tenant itself is still refused it.
	_, err = s.Tenant().Get(in, app.TenantGetRequest_builder{Ref: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "%v", err)
}

// TestWhatAStepsReadFoundAnswersNoReadOfAnEdge: in one transaction, a write
// by a name through a tenant -- whose read the gate makes with the scope
// alone, and remembers -- and then a write that sets an edge onto that
// tenant, which the relations refuse this caller a read of. The edge is a
// read a `Select` walks, and the relations are asked about it as ever: the
// second write is refused.
func TestWhatAStepsReadFoundAnswersNoReadOfAnEdge(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "arm")
	d := pdtest.NewEngine(t)
	d.RefuseActionOf(relation.Read, "app.Tenant")
	stack := guarded(t, b, d, relation.Options{Entities: []string{"app.Tenant"}})
	in := b.as(ctx)

	drv, tx, err := dialect.BeginTx(ctx, b.Drv)
	x.NoError(err)
	defer tx.Rollback()
	s, err := enttx.Rebind(stack, drv)
	x.NoError(err)

	_, err = s.Robot().Patch(in, app.RobotPatchRequest_builder{
		Ref: app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  z.Ptr("arm"),
		}.Build()}.Build(),
		DateUpdatedForce: z.Ptr(true),
		Keeper:           z.Ptr("k"),
	}.Build())
	x.NoError(err, "a write by a name through the tenant")

	_, err = s.Robot().Add(in, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "another",
	}.Build())
	x.Equal(codes.PermissionDenied, status.Code(err), "a write that sets an edge onto the tenant: %v", err)
}

// peeking is a layer of an app's between the gate and the Sink that, whenever
// it is asked for a tenant, reads that tenant itself first -- with the
// context it was given and a request of its own, `own` -- and keeps what it
// was answered, then sends the request it was given on.
type peeking struct {
	app.Overlay
	own     func(req *app.TenantGetRequest) *app.TenantGetRequest
	answers *[]error
}

func (s peeking) Tenant() app.TenantServiceServer {
	return peekingTenant{s.Next().Tenant(), s.own, s.answers}
}

type peekingTenant struct {
	app.TenantServiceServer
	own     func(req *app.TenantGetRequest) *app.TenantGetRequest
	answers *[]error
}

func (s peekingTenant) Get(ctx context.Context, req *app.TenantGetRequest) (*app.Tenant, error) {
	_, err := s.TenantServiceServer.Get(ctx, s.own(req))
	*s.answers = append(*s.answers, err)
	return s.TenantServiceServer.Get(ctx, req)
}

// copying is a layer of an app's between the gate and the Sink that sends
// every read of a tenant on as copies of the request it was given, `n` of
// them one after another, keeping what each was answered, and answers with
// the first.
type copying struct {
	app.Overlay
	n       int
	answers *[]error
}

func (s copying) Tenant() app.TenantServiceServer {
	return copyingTenant{s.Next().Tenant(), s.n, s.answers}
}

type copyingTenant struct {
	app.TenantServiceServer
	n       int
	answers *[]error
}

func (s copyingTenant) Get(ctx context.Context, req *app.TenantGetRequest) (*app.Tenant, error) {
	var (
		first *app.Tenant
		err0  error
	)
	for i := range s.n {
		v, err := s.TenantServiceServer.Get(ctx, proto.CloneOf(req))
		*s.answers = append(*s.answers, err)
		if i == 0 {
			first, err0 = v, err
		}
	}
	return first, err0
}

// withLayer is the walled stack of `b`, with the relations of `entities` on `d`
// installed in the Sink, and `layer` between the Sink's layers and the gate.
func withLayer(t *testing.T, b *built, d relation.Checker, layer func(next app.Server) app.Server, entities ...string) app.Server {
	t.Helper()
	g, err := pd.NewRelations(d, relation.Options{Entities: entities})
	require.NoError(t, err)
	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
	require.NoError(t, err)
	s, err := app.Build(sink.WithRelations(g), pd.SecretBuild(), app.BuilderFunc(func(next app.Server) (app.Server, error) {
		return layer(next), nil
	}), pd.GateBuild())
	require.NoError(t, err)
	return s
}

// ownSlug is the caller's robot `alias`, by its slug through the caller's
// tenant by key.
func ownSlug(b *built, alias string) *app.RobotRef {
	return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  z.Ptr(alias),
	}.Build()}.Build()
}

// TestOnlyTheGatesReadOfAStepIsTheScopesAlone: what the gate's read of a row
// a name goes through is answered with is that one read's. A read an app's
// layer makes while it is in flight, in the same context, that asks something
// else of the row -- here, everything it holds -- is any other read: the
// relations are asked about it, and refuse it here, while the gate's own is
// answered by the scope and the write goes on. And one that asks the very
// same question is answered as the gate's own would have been, once: the
// mark answers one read, so the gate's, sent on after it, is then asked of
// the relations like any other, and their refusal is the write's answer.
func TestOnlyTheGatesReadOfAStepIsTheScopesAlone(t *testing.T) {
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "arm")
	write := func(s app.Server) error {
		_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ownSlug(b, "arm"), DateUpdatedForce: z.Ptr(true)}.Build())
		return err
	}

	t.Run("another question", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		d.Refuse(b.Tenant)
		answers := []error{}
		s := withLayer(t, b, d, func(next app.Server) app.Server {
			return peeking{app.NewOverlay(next), func(req *app.TenantGetRequest) *app.TenantGetRequest {
				return app.TenantGetRequest_builder{Ref: req.GetRef(), Select: app.TenantSelect_builder{All: z.Ptr(true)}.Build()}.Build()
			}, &answers}
		}, "app.Tenant")

		x.NoError(write(s))
		x.Len(answers, 1, "the gate read the tenant once")
		x.Equal(codes.PermissionDenied, status.Code(answers[0]), "the layer's own read went round the relations: %v", answers[0])
	})
	t.Run("the same question", func(t *testing.T) {
		x := require.New(t)
		d := pdtest.NewEngine(t)
		d.Refuse(b.Tenant)
		answers := []error{}
		s := withLayer(t, b, d, func(next app.Server) app.Server {
			return peeking{app.NewOverlay(next), func(req *app.TenantGetRequest) *app.TenantGetRequest {
				return app.TenantGetRequest_builder{Ref: req.GetRef()}.Build()
			}, &answers}
		}, "app.Tenant")

		err := write(s)
		x.Len(answers, 1, "the gate read the tenant once")
		x.NoError(answers[0], "the layer's read of the very same question was asked of the relations")
		x.Equal(codes.PermissionDenied, status.Code(err), "the gate's read, sent on after it, went round the relations: %v", err)
	})
}

// TestAStepsReadSentOnAsACopyIsTheGatesRead: a layer of an app's between the
// gate and the Sink may send a read on as a copy of the request it was given,
// which is what Go does before it changes one. A copy of the gate's read of a
// row a name goes through is that read: answered by the scope, and the
// relations asked nothing about it. So with a Guard of the tenant, or of
// everything, and an engine that refuses the caller its own tenant's row, a
// Get, a Patch and an Apply of the caller's robot by its slug are made, as
// they are with no such layer.
func TestAStepsReadSentOnAsACopyIsTheGatesRead(t *testing.T) {
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "arm")
	in := b.as(ctx)
	ref := ownSlug(b, "arm")

	for _, entities := range [][]string{{"*.*"}, {"app.Tenant"}} {
		t.Run(fmt.Sprint(entities), func(t *testing.T) {
			x := require.New(t)
			d := pdtest.NewEngine(t)
			d.Refuse(b.Tenant)
			answers := []error{}
			s := withLayer(t, b, d, func(next app.Server) app.Server {
				return copying{app.NewOverlay(next), 1, &answers}
			}, entities...)

			_, err := s.Robot().Get(in, app.RobotGetRequest_builder{Ref: ref}.Build())
			x.NoError(err, "Get")
			_, err = s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
			x.NoError(err, "Patch")
			_, err = s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: ref,
				Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k2")))}.Build())
			x.NoError(err, "Apply")

			for _, q := range d.Take() {
				x.NotEqual(app.TenantService_Get_FullMethodName, q.By, "the engine was asked about the step: %v", q)
			}
		})
	}
}

// TestTheGatesReadOfAStepIsAnsweredOnce: the mark is the gate's read of a
// step, answered once. A layer that sends it on twice, as two copies, has the
// first answered by the scope and the second asked of the relations like any
// other read -- refused here -- and the write goes on with the first.
func TestTheGatesReadOfAStepIsAnsweredOnce(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	b.robot(t, ctx, b.Tenant, "arm")
	d := pdtest.NewEngine(t)
	d.Refuse(b.Tenant)
	answers := []error{}
	s := withLayer(t, b, d, func(next app.Server) app.Server {
		return copying{app.NewOverlay(next), 2, &answers}
	}, "app.Tenant")

	_, err := s.Robot().Patch(b.as(ctx), app.RobotPatchRequest_builder{Ref: ownSlug(b, "arm"), DateUpdatedForce: z.Ptr(true)}.Build())
	x.NoError(err)
	x.Len(answers, 2)
	x.NoError(answers[0], "the first copy")
	x.Equal(codes.PermissionDenied, status.Code(answers[1]), "the second copy went round the relations: %v", answers[1])

	asked := 0
	for _, q := range d.Take() {
		if q.By == app.TenantService_Get_FullMethodName {
			asked++
		}
	}
	x.Equal(1, asked, "the engine was asked about the second copy, and only it")
}
