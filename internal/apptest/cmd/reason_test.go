package cmd_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/z"
	"github.com/protobuf-orm/ent/dialect"
	"github.com/protobuf-orm/protoc-gen-orm-ent/runtime/enttx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/access"
	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/trail"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
	entrobot "github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// lineOf is the one line of `action` about one thing, read off the table: the
// column as the database holds it, so that a line that said nothing is told
// from one that said an empty string.
func (b *built) lineOf(t *testing.T, ctx context.Context, id []byte, action string) *ent.Audit {
	t.Helper()

	var out *ent.Audit
	for _, v := range b.trailOf(t, ctx, id) {
		if v.Action == action {
			require.Nil(t, out, "two lines of %s about one thing", action)
			out = v
		}
	}
	require.NotNil(t, out, "no line of %s", action)

	return out
}

// because is a call's context saying why, the way a gRPC client says it: the
// text, which gRPC carries base64 as a `-bin` key and hands over decoded.
func because(ctx context.Context, v string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, access.ReasonKey, v)
}

// explaining is the app with its robots behind a layer that says why a write
// is made, in place of whatever the caller said: what a layer that knows
// better does -- one that takes the reason from a field of its own request, or
// one that takes out what a caller should not have said.
type explaining struct {
	app.Server
	robot explainingRobot
}

func (e explaining) Robot() app.RobotServiceServer { return e.robot }
func (e explaining) Next() app.Server              { return e.Server }

type explainingRobot struct {
	app.RobotServiceServer
	say string
}

func (r explainingRobot) Patch(ctx context.Context, req *app.RobotPatchRequest) (*app.Robot, error) {
	ctx, err := audit.Because(ctx, r.say)
	if err != nil {
		return nil, err
	}

	return r.RobotServiceServer.Patch(ctx, req)
}

// TestAWriteThatSaysWhyKeepsItOnTheTrail is the rule (payday#429): a call that
// says why has what it said on every line of the trail it writes, and a call
// that says nothing leaves the column NULL.
func TestAWriteThatSaysWhyKeepsItOnTheTrail(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	c := app.NewRobotServiceClient(pdtest.Serve(t, b.grpc(t)))
	as := b.travels(ctx)

	v, err := c.Add(as, app.RobotAddRequest_builder{
		Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
		Alias:  "arm-01",
	}.Build())
	x.NoError(err)
	x.Nil(b.lineOf(t, ctx, v.GetId(), app.RobotService_Add_FullMethodName).Reason, "a write that said nothing said an empty string")

	patch := func(ctx context.Context, alias string) error {
		_, err := c.Patch(ctx, app.RobotPatchRequest_builder{
			Ref:              app.RobotRef_builder{Id: v.GetId()}.Build(),
			Alias:            z.Ptr(alias),
			DateUpdatedForce: z.Ptr(true),
		}.Build())
		return err
	}

	x.NoError(patch(because(as, "10월 정기 점검에서 바뀐 이름"), "arm-02"))
	got := b.lineOf(t, ctx, v.GetId(), app.RobotService_Patch_FullMethodName)
	x.NotNil(got.Reason)
	x.Equal("10월 정기 점검에서 바뀐 이름", *got.Reason)

	t.Run("an Erase, which has nothing else to say", func(t *testing.T) {
		x := require.New(t)

		_, err := c.Erase(because(as, "decommissioned after the flood"), app.RobotRef_builder{Id: v.GetId()}.Build())
		x.NoError(err)

		got := b.lineOf(t, ctx, v.GetId(), app.RobotService_Erase_FullMethodName)
		x.Empty(got.Patch, "an erase that wrote a patch")
		x.NotNil(got.Reason)
		x.Equal("decommissioned after the flood", *got.Reason)
	})

	t.Run("on every line of one call", func(t *testing.T) {
		x := require.New(t)

		items := []*app.RobotAddRequest{}
		for _, alias := range []string{"arm-11", "arm-12", "arm-13"} {
			items = append(items, app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
				Alias:  alias,
			}.Build())
		}
		res, err := c.AddMany(because(as, "the second line's arms"), app.RobotAddManyRequest_builder{Items: items}.Build())
		x.NoError(err)
		x.Len(res.GetItems(), 3)

		for _, r := range res.GetItems() {
			got := b.lineOf(t, ctx, r.GetId(), app.RobotService_AddMany_FullMethodName)
			x.NotNil(got.Reason)
			x.Equal("the second line's arms", *got.Reason)
		}
	})

	t.Run("and refused whole when it cannot be kept", func(t *testing.T) {
		x := require.New(t)

		before, err := b.Ent.Audit.Query().Count(ctx)
		x.NoError(err)

		for i, bad := range []string{"\xff\xfe", strings.Repeat("가", access.MaxReason/3+1)} {
			alias := []string{"arm-not-text", "arm-too-long"}[i]
			_, err := c.Add(because(as, bad), app.RobotAddRequest_builder{
				Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
				Alias:  alias,
			}.Build())
			x.Equal(codes.InvalidArgument, status.Code(err))

			n, err := b.Ent.Robot.Query().Where(entrobot.Alias(alias)).Count(ctx)
			x.NoError(err)
			x.Zero(n, "the write was made")
		}

		after, err := b.Ent.Audit.Query().Count(ctx)
		x.NoError(err)
		x.Equal(before, after, "a line was written")

		// One at the limit is kept whole.
		at := strings.Repeat("a", access.MaxReason)
		v, err := c.Add(because(as, at), app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  "arm-at-the-limit",
		}.Build())
		x.NoError(err)
		got := b.lineOf(t, ctx, v.GetId(), app.RobotService_Add_FullMethodName)
		x.NotNil(got.Reason)
		x.Equal(at, *got.Reason)
	})
}

// TestALayerSaysWhyOverTheCaller: a layer that knows why says it with
// [audit.Because], and what it says is what the line says -- over what the
// caller said, and, with nothing, in place of it.
func TestALayerSaysWhyOverTheCaller(t *testing.T) {
	for name, say := range map[string]string{
		"with words of its own": "a correction the tenant's operator asked for",
		"with none":             "",
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)
			b, ctx := build(t)
			id := b.robot(t, ctx, b.Tenant, "arm-01")

			b.Walled = explaining{Server: b.Walled, robot: explainingRobot{RobotServiceServer: b.Walled.Robot(), say: say}}
			c := app.NewRobotServiceClient(pdtest.Serve(t, b.grpc(t)))

			_, err := c.Patch(because(b.travels(ctx), "what the caller said"), app.RobotPatchRequest_builder{
				Ref:              app.RobotRef_builder{Id: id}.Build(),
				Alias:            z.Ptr("arm-02"),
				DateUpdatedForce: z.Ptr(true),
			}.Build())
			x.NoError(err)

			got := b.lineOf(t, ctx, id, app.RobotService_Patch_FullMethodName)
			if say == "" {
				x.Nil(got.Reason, "a layer took it out, and the line kept it")
				return
			}
			x.NotNil(got.Reason)
			x.Equal(say, *got.Reason)
		})
	}
}

// TestBothOfTheRecordersPathsSayWhy: a write in a transaction that keeps its
// trail for the commit has its line written there, composed by the recorder
// column by column, and a write in none has it added through the trail's own
// server -- two places a column is set, and a column one of them forgets is
// one only half the trail has.
func TestBothOfTheRecordersPathsSayWhy(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	robot := b.robot(t, ctx, b.Tenant, "arm")

	said, err := audit.Because(b.as(ctx), "the sensor was recalibrated")
	x.NoError(err)

	t.Run("kept for the commit", func(t *testing.T) {
		x := require.New(t)

		drv, tx, err := dialect.BeginTx(ctx, b.Drv)
		x.NoError(err)
		defer tx.Rollback()
		_, ok := dialect.KeepOf(drv)
		x.True(ok, "not the path this is about")
		s, err := enttx.Rebind(b.Walled, drv)
		x.NoError(err)

		ks := readings(t, said, s, robot, 3)
		x.NoError(tx.Commit())

		for _, k := range ks {
			got := b.lineOf(t, ctx, k.Bytes(), app.ReadingService_Add_FullMethodName)
			x.NotNil(got.Reason)
			x.Equal("the sensor was recalibrated", *got.Reason)
		}
	})

	t.Run("written as it is made", func(t *testing.T) {
		x := require.New(t)

		ks := readings(t, said, b.Walled, robot, 1)
		got := b.lineOf(t, ctx, ks[0].Bytes(), app.ReadingService_Add_FullMethodName)
		x.NotNil(got.Reason)
		x.Equal("the sensor was recalibrated", *got.Reason)

		ks = readings(t, b.as(ctx), b.Walled, robot, 1)
		x.Nil(b.lineOf(t, ctx, ks[0].Bytes(), app.ReadingService_Add_FullMethodName).Reason)
	})
}

// TestWhatIsRecordedBeneathTheServersSaysWhy: the lines `pd.Record` and
// `pd.RecordErased` write for what was done past the servers are made as the
// recorder's are, and say why the context says.
func TestWhatIsRecordedBeneathTheServersSaysWhy(t *testing.T) {
	x := require.New(t)
	b, ctx, d := digesting(t)

	said, err := audit.Because(ctx, "restored from the export of 1 December")
	x.NoError(err)

	id := b.unrecorded(t, ctx)
	_, err = pd.Record(said, b.Ent, audit.Contents{Digest: d}, "/test/Restore", []pdid.Id{id})
	x.NoError(err)
	got := b.lineOf(t, ctx, id.Bytes(), "/test/Restore")
	x.NotNil(got.Reason)
	x.Equal("restored from the export of 1 December", *got.Reason)

	x.NoError(b.Ent.Robot.DeleteOneId(id.Uuid()).Exec(ctx))
	_, err = pd.RecordErased(said, b.Ent, audit.Contents{Digest: d}, "/test/Purge", []pdid.Id{id})
	x.NoError(err)
	got = b.lineOf(t, ctx, id.Bytes(), "/test/Purge")
	x.NotNil(got.Reason)
	x.Equal("restored from the export of 1 December", *got.Reason)
}

// TestForgettingTakesWhatALineSaidWhy: a reason may name the person a line is
// about as well as anything, so it goes with the rest of what the line said
// when they are forgotten -- in the database's rows, NULL again, and in the
// archive's -- and the record that something happened stays.
func TestForgettingTakesWhatALineSaidWhy(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	said, err := audit.Because(ctx, "Kim Minji asked for her arm back")
	x.NoError(err)

	add := func(alias string) pdid.Id {
		v, err := b.Ungated.Robot().Add(said, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  alias,
		}.Build())
		x.NoError(err)

		return must(pdid.From(v.GetId()))
	}
	who, other := add("hers"), add("theirs")

	a := flob.NewMemStores()
	key := pdtest.Signer(t)
	_, err = trail.Archive(ctx, pd.TrailStore(b.Ent), trail.Policy{Archive: a, Signer: key}, trail.Kinds{}, time.Now().Add(time.Hour))
	x.NoError(err)

	// And a line the database still holds.
	_, err = b.Ungated.Robot().Patch(said, app.RobotPatchRequest_builder{
		Ref:              app.RobotRef_builder{Id: who.Bytes()}.Build(),
		Alias:            z.Ptr("hers-2"),
		DateUpdatedForce: z.Ptr(true),
	}.Build())
	x.NoError(err)

	reasons := func(id pdid.Id) (archived, held []string) {
		x.NoError(trail.Read(ctx, a, pd.TrailOf(func(u *app.Audit) error {
			if string(u.GetObjectId()) == string(id.Bytes()) {
				archived = append(archived, u.GetReason())
			}
			return nil
		})))
		for _, v := range b.trailOf(t, ctx, id.Bytes()) {
			if v.Reason != nil {
				held = append(held, *v.Reason)
			}
		}
		return archived, held
	}
	archived, held := reasons(who)
	x.Equal([]string{"Kim Minji asked for her arm back"}, archived, "the archive holds no reason about them, so this proves nothing")
	x.Contains(held, "Kim Minji asked for her arm back", "the database holds no reason about them, so this proves nothing")

	got, err := trail.Policy{Archive: a, Signer: key}.Forget(ctx, pd.TrailStore(b.Ent), []pdid.Id{who})
	x.NoError(err)
	x.NotZero(got.Archived)
	x.NotZero(got.Rows)

	for _, v := range b.trailOf(t, ctx, who.Bytes()) {
		x.Nil(v.Reason, "a line in the database kept its reason")
		x.NotEmpty(v.Action, "the record of what happened went with the reason")
	}
	archived, _ = reasons(who)
	x.Equal([]string{""}, archived, "a line in the archive kept its reason, or went")

	archived, _ = reasons(other)
	x.Equal([]string{"Kim Minji asked for her arm back"}, archived, "somebody else's line was blanked")
}
