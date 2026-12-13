package cmd_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/lesomnus/protobuf-patch/patch"
	"github.com/lesomnus/z"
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
// on: what is in them decides how much of a write they do before they look
// for the row, and every one of them answers alike -- the walled sink with
// nothing in front among them, since the name is resolved within the wall by
// the server behind.
func namedThroughStacks(t *testing.T) map[string]func(b *built) app.Server {
	return map[string]func(b *built) app.Server{
		"the walled sink alone": func(b *built) app.Server {
			sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
			require.NoError(t, err)
			return sink
		},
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
// tenant is named; on every stack, whatever it does before it looks for the
// row. And the row behind the wall is not touched.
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

// TestAWalledSinkWithNoGateAnswersANameThroughAnotherTenantAsNoRow: a name is
// resolved within the scope by the server behind, every row it goes through
// narrowed by the wall as the row is, so the walled sink with nothing in front
// answers a write by a name through a tenant the caller cannot see as it
// answers one nobody has -- the same bytes as with the gate in front -- whether
// the tenant is named by key or by its own name, its alias; and so it answers a
// write of that tenant's robot by key. The row behind the wall is not touched.
func TestAWalledSinkWithNoGateAnswersANameThroughAnotherTenantAsNoRow(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	other, err := b.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "other"}.Build())
	x.NoError(err)
	theirs, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: other.GetId()}.Build(),
		Alias:  "x",
	}.Build())
	x.NoError(err)

	sink, err := pd.NewSink(b.Ent, bare.WithMinter(pd.Minter()), bare.WithRecorder(pd.Recorder(audit.Contents{})), bare.WithScope(pd.Wall()))
	x.NoError(err)
	gated, err := app.Build(sink, gateBuild())
	x.NoError(err)
	in := b.as(ctx)

	slug := func(tenant *app.TenantRef, alias string) *app.RobotRef {
		return app.RobotRef_builder{Slug: app.RobotRefBySlug_builder{Tenant: tenant, Alias: z.Ptr(alias)}.Build()}.Build()
	}
	nobody := slug(app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(), "nobody")
	refs := map[string]*app.RobotRef{
		"through the tenant by key":   slug(app.TenantRef_builder{Id: other.GetId()}.Build(), "x"),
		"through the tenant by alias": slug(app.TenantRef_builder{Alias: z.Ptr("other")}.Build(), "x"),
		"its robot by key":            app.RobotRef_builder{Id: theirs.GetId()}.Build(),
	}
	writes := map[string]func(s app.Server, ref *app.RobotRef) (proto.Message, error){
		"Patch": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Patch(in, app.RobotPatchRequest_builder{Ref: ref, DateUpdatedForce: z.Ptr(true), Keeper: z.Ptr("k")}.Build())
		},
		"Apply": func(s app.Server, ref *app.RobotRef) (proto.Message, error) {
			return s.Robot().Apply(in, app.RobotApplyRequest_builder{Ref: ref,
				Patch: patch.MustNewUntyped(patch.Target(patch.Name("keeper")).Assign(patch.Str("k")))}.Build())
		},
	}
	for verb, write := range writes {
		want := wholeAnswer(t)(write(sink, nobody))
		_, err := write(sink, nobody)
		x.Equal(codes.NotFound, status.Code(err), "%s: %v", verb, err)

		for what, ref := range refs {
			x.Equal(want, wholeAnswer(t)(write(sink, ref)), "%s %s, by the sink alone", verb, what)
			x.Equal(want, wholeAnswer(t)(write(gated, ref)), "%s %s, through the gate", verb, what)
		}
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
	gated, err := app.Build(sink, gateBuild())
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
	gated, err = app.Build(s, gateBuild())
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
