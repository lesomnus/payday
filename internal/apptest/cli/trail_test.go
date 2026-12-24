package cli_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/xli"
	"github.com/protobuf-orm/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/trail"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cli"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/internal/ent"
	entaudit "github.com/lesomnus/payday/internal/apptest/internal/ent/audit"
	"github.com/lesomnus/payday/internal/apptest/internal/ent/robot"
	"github.com/lesomnus/payday/internal/apptest/server/bare"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// `trail verify`, `accept`, `rows` and `owed`, run as an operator runs them:
// from the deployment's configuration, on a database and an archive a server
// made, beside that server.

type trailed struct {
	*cmd.Server
	c      cmd.Config
	robots []pdid.Id
}

// trailing is a deployment that keeps digests and an archive, with some
// robots in it.
func trailing(t *testing.T, robots ...string) *trailed {
	t.Helper()
	x := require.New(t)
	ctx := t.Context()

	drv, dsn := pdtest.DB(t)
	c := cmd.Config{
		Db:    config.DbConfig{Driver: drv, Dsn: dsn},
		Watch: config.WatchConfig{Broker: config.BrokerMemory},
		Audit: config.AuditConfig{
			Archive:     t.TempDir(),
			Checkpoints: config.AuditCheckpointsConfig{Key: pdtest.Key(t)},
			Digest:      config.AuditDigestConfig{Key: digestKey("a key of thirty-two bytes, or so")},
		},
		AssetStores: flob.NewMemStores(),
	}

	s, err := cmd.Build(ctx, c)
	x.NoError(err)
	t.Cleanup(func() { s.Close() })
	x.NoError(cli.Migrate(ctx, s))

	tenant, err := s.Ungated.Tenant().Add(ctx, app.TenantAddRequest_builder{Alias: "acme"}.Build())
	x.NoError(err)

	out := &trailed{Server: s, c: c}
	for _, alias := range robots {
		v, err := s.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: tenant.GetId()}.Build(),
			Alias:  alias,
			Keeper: "somebody@example.com",
		}.Build())
		x.NoError(err)
		id, err := pdid.From(v.GetId())
		x.NoError(err)
		out.robots = append(out.robots, id)
	}

	return out
}

func digestKey(v string) string { return "base64:" + base64.StdEncoding.EncodeToString([]byte(v)) }

// run is `<app> trail <args>`, and what it printed.
func (d *trailed) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, said bytes.Buffer
	v := cli.NewCmdTrail(&d.c)
	v.Writer, v.ErrWriter = &out, &said
	err := v.Run(t.Context(), args)

	return out.String(), err
}

// read is `run` with `-o json`, read into `v`.
func (d *trailed) read(t *testing.T, v any, args ...string) error {
	t.Helper()
	out, err := d.run(t, append(args, "-o", "json")...)
	require.NoError(t, json.Unmarshal([]byte(out), v), "%s\n%v", out, err)

	return err
}

// newest is the newest line of the trail about `id`.
func (d *trailed) newest(t *testing.T, id pdid.Id) *ent.Audit {
	t.Helper()
	v, err := d.Ent.Audit.Query().
		Where(entaudit.ObjectId(id.Uuid())).
		Order(entaudit.ByDateCreated(sql.OrderDesc()), entaudit.ById(sql.OrderDesc())).
		First(t.Context())
	require.NoError(t, err)

	return v
}

// foundSome is that `err` is of a check that ran and found something.
func foundSome(t *testing.T, err error) {
	t.Helper()
	var v interface{ ExitCode() int }
	require.ErrorAs(t, err, &v)
	require.Equal(t, 3, v.ExitCode())
}

// failed is that `err` is of a command that did not do what it was asked, and
// not of a check that found something.
func failed(t *testing.T, err error) {
	t.Helper()
	var v interface{ ExitCode() int }
	require.Error(t, err)
	require.False(t, errors.As(err, &v), "%v", err)
}

func TestTrailVerifyFindsAndAcceptTakesInWhatWasLookedAt(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	d := trailing(t, "arm-01", "arm-02")

	n, err := trail.Archive(ctx, pd.TrailStore(d.Ent), d.Trail, trail.Kinds{}, time.Now().Add(time.Hour))
	x.NoError(err)
	x.NotZero(n)

	out, err := d.run(t, "verify")
	x.NoError(err)
	x.Contains(out, "; compared with checkpoint 1\n")

	var clean trail.Verified
	x.NoError(d.read(t, &clean, "verify", "--full"))
	x.Empty(clean.Findings)
	x.NotZero(clean.Hashed)

	// Two chunks taken out of the archive past payday, one after the operator
	// looked.
	stores := flob.NewOsStores(d.c.Audit.Archive)
	chunks, err := trail.Chunks(ctx, stores)
	x.NoError(err)
	x.Greater(len(chunks), 1)
	x.NoError(stores.Use(chunks[0].Namespace).Erase(ctx, chunks[0].Digest))

	var looked trail.Verified
	err = d.read(t, &looked, "verify")
	foundSome(t, err)
	x.ErrorContains(err, "trail accept --of "+string(looked.Digest)+" --by ... --why ...")
	x.Len(looked.Findings, 1)
	x.Equal("missing", looked.Findings[0].Kind)
	x.Equal(chunks[0].Digest, looked.Findings[0].Digest)

	out, err = d.run(t, "verify")
	foundSome(t, err)
	x.Contains(out, "missing "+chunks[0].Namespace+" "+string(chunks[0].Digest)+"\n")
	x.Contains(out, "digest: "+string(looked.Digest)+"\n")

	x.NoError(stores.Use(chunks[1].Namespace).Erase(ctx, chunks[1].Digest))
	accept := func(of flob.Digest, args ...string) (string, error) {
		return d.run(t, append([]string{"accept", "--of", string(of), "--by", "somebody", "--why", "the disk lost it"}, args...)...)
	}
	_, err = accept(looked.Digest)
	x.ErrorIs(err, trail.ErrUnreviewed)
	failed(t, err)

	foundSome(t, d.read(t, &looked, "verify"))
	x.Len(looked.Findings, 2, "the refused acceptance took something in")

	out, err = accept(looked.Digest, "-o", "json")
	x.NoError(err)
	var accepted struct {
		By, Why  string
		Of       flob.Digest
		Findings []trail.Finding
	}
	x.NoError(json.Unmarshal([]byte(out), &accepted))
	x.Equal("somebody", accepted.By)
	x.Equal("the disk lost it", accepted.Why)
	x.Equal(looked.Digest, accepted.Of)
	x.Len(accepted.Findings, 2)

	out, err = d.run(t, "verify")
	x.NoError(err)
	x.Contains(out, "by somebody: the disk lost it (2 missing)\n")
}

func TestAnAcceptanceSaysWhatItIsOfWhoAndWhy(t *testing.T) {
	d := trailing(t)

	for _, args := range [][]string{
		{"accept", "--by", "somebody", "--why", "looked"},
		{"accept", "--of", "sha256:00", "--why", "looked"},
		{"accept", "--of", "sha256:00", "--by", "somebody", "--why", " "},
		{"rows", "--accept", "--by", "somebody", "--why", "looked"},
		{"rows", "--accept", "--of", "sha256:00", "--why", "looked"},
		{"rows", "--accept", "--of", "sha256:00", "--by", "somebody"},
		{"rows", "-o", "yaml"},
	} {
		_, err := d.run(t, args...)
		var usage *xli.UsageError
		require.ErrorAs(t, err, &usage, "%v", args)
	}
}

type rows struct {
	Read, Matches int
	Findings      []struct{ Kind, Type, Id string }
	Unsealed      []struct{ Type, Id string }
	Skipped       []struct{ Type, Why string }
	Digest        string
}

// TestTrailRowsFindsAndAcceptsWhatWasLookedAt: a robot somebody changed in the
// database, one somebody removed there, and one whose line was written before
// its kind was sealed.
func TestTrailRowsFindsAndAcceptsWhatWasLookedAt(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	d := trailing(t, "arm-01", "arm-02", "arm-03", "arm-04")
	changed, removed, unsealed, later := d.robots[0], d.robots[1], d.robots[2], d.robots[3]

	var got rows
	x.NoError(d.read(t, &got, "rows"))
	x.Empty(got.Findings)
	x.Equal(got.Read, got.Matches)
	x.NotEmpty(got.Skipped, "the kinds kept off the trail are said")

	// The line of a write that sealed nothing.
	line := d.newest(t, unsealed)
	q := d.Ent.Robot.Query().Where(robot.IdEQ(unsealed.Uuid()))
	x.NoError(bare.RobotSelectInit(ctx, nil, q, nil))
	r, err := q.Only(ctx)
	x.NoError(err)
	sum, err := d.Contents.Digest.Of(unsealed, r.Proto(), line.DigestFields, audit.Line{Id: line.Id, Created: line.DateCreated, Action: line.Action})
	x.NoError(err)
	x.NoError(d.Ent.Audit.UpdateOneId(line.Id).SetDigest(sum).Exec(ctx))
	x.NoError(d.Ent.RowSeal.DeleteOneId(unsealed.Uuid()).Exec(ctx))

	x.NoError(d.read(t, &got, "rows"), "a row nothing seals is no finding")
	x.Len(got.Unsealed, 1)
	x.Equal(unsealed.String(), got.Unsealed[0].Id)

	x.NoError(d.Ent.Robot.UpdateOneId(changed.Uuid()).SetAlias("arm-forged").Exec(ctx))
	x.NoError(d.Ent.Robot.DeleteOneId(removed.Uuid()).Exec(ctx))

	err = d.read(t, &got, "rows")
	foundSome(t, err)
	x.ErrorContains(err, "trail rows --accept --of "+got.Digest+" --by ... --why ...")
	x.Equal([]struct{ Kind, Type, Id string }{
		{"differs", "robot", changed.String()},
		{"missing", "robot", removed.String()},
	}, got.Findings)

	out, err := d.run(t, "rows")
	foundSome(t, err)
	x.Contains(out, "differs robot "+changed.String()+"\n")
	x.Contains(out, "missing robot "+removed.String()+"\n")
	x.Contains(out, "unsealed robot "+unsealed.String()+"\n")
	x.Contains(out, "digest: "+got.Digest+"\n")

	// One more changed after they looked, and nothing is accepted.
	x.NoError(d.Ent.Robot.UpdateOneId(later.Uuid()).SetAlias("arm-later").Exec(ctx))
	lines, err := d.Ent.Audit.Query().Count(ctx)
	x.NoError(err)
	accept := []string{"rows", "--accept", "--by", "somebody", "--why", "moved by hand", "--of"}
	_, err = d.run(t, append(accept, got.Digest)...)
	x.ErrorIs(err, trail.ErrUnreviewed)
	failed(t, err)
	now, err := d.Ent.Audit.Query().Count(ctx)
	x.NoError(err)
	x.Equal(lines, now, "a refused acceptance wrote the trail")

	foundSome(t, d.read(t, &got, "rows"))
	x.Len(got.Findings, 3)
	var accepted struct {
		Of, By, Why              string
		Recorded, Erased, Sealed int
	}
	x.NoError(d.read(t, &accepted, append(accept, got.Digest)...))
	x.Equal(got.Digest, accepted.Of)
	x.Equal("somebody", accepted.By)
	x.Equal("moved by hand", accepted.Why)
	x.Equal([]int{2, 1, 1}, []int{accepted.Recorded, accepted.Erased, accepted.Sealed})

	for _, id := range []pdid.Id{changed, removed, unsealed, later} {
		v := d.newest(t, id)
		x.Equal("payday.trail.rows.accept", v.Action)
		x.NotNil(v.Reason)
		x.Equal("accepted by somebody: moved by hand", *v.Reason)
	}

	got = rows{}
	x.NoError(d.read(t, &got, "rows"))
	x.Empty(got.Findings)
	x.Empty(got.Unsealed)
}

// TestTrailRowsAcceptsNoForgedLineAndNoKeyNotHeld: with the digest of what was
// looked at, and still refused, with nothing written.
func TestTrailRowsAcceptsNoForgedLineAndNoKeyNotHeld(t *testing.T) {
	for _, tc := range []struct {
		desc string
		kind string
		do   func(t *testing.T, d *trailed)
		says string
	}{
		{"a digest copied from another line", "forged", func(t *testing.T, d *trailed) {
			of, from := d.newest(t, d.robots[0]), d.newest(t, d.robots[1])
			require.NoError(t, d.Ent.Audit.UpdateOneId(of.Id).SetDigest(from.Digest).Exec(t.Context()))
		}, "digest is not its own"},
		{"a check given another key", "key-not-held", func(t *testing.T, d *trailed) {
			d.c.Audit.Digest.Key = digestKey("another key of thirty-two bytes!")
		}, "audit.digest.previous"},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			x := require.New(t)
			ctx := t.Context()
			d := trailing(t, "arm-01", "arm-02", "arm-03")
			x.NoError(d.Ent.Robot.UpdateOneId(d.robots[2].Uuid()).SetAlias("arm-forged").Exec(ctx))
			tc.do(t, d)

			var got rows
			foundSome(t, d.read(t, &got, "rows"))
			kinds := []string{}
			for _, f := range got.Findings {
				kinds = append(kinds, f.Kind)
			}
			x.Contains(kinds, tc.kind)

			lines, err := d.Ent.Audit.Query().Count(ctx)
			x.NoError(err)
			_, err = d.run(t, "rows", "--accept", "--by", "somebody", "--why", "looked", "--of", got.Digest)
			x.ErrorContains(err, tc.says)
			failed(t, err)
			now, err := d.Ent.Audit.Query().Count(ctx)
			x.NoError(err)
			x.Equal(lines, now)
		})
	}
}

func TestTrailRowsWithNoDigestKeySaysSo(t *testing.T) {
	d := trailing(t)
	d.c.Audit.Digest = config.AuditDigestConfig{}

	_, err := d.run(t, "rows")
	require.ErrorContains(t, err, "audit.digest.key names no key")
	failed(t, err)
}

func TestTrailOwedSaysWhatIsOwedAndWhoseHoldKeepsIt(t *testing.T) {
	x := require.New(t)
	ctx := t.Context()
	d := trailing(t, "arm-01", "arm-02")

	out, err := d.run(t, "owed")
	x.NoError(err)
	x.Equal("nothing is owed\n", out)

	s := pd.TrailStore(d.Ent)
	x.NoError(s.Owe(ctx, d.robots))
	owed, err := s.Owed(ctx, trail.Cursor{}, 10)
	x.NoError(err)
	x.Len(owed, 2)
	holder := pdid.New(pd.TenantDomain)
	x.NoError(s.Kept(ctx, owed[0].Key, []pdid.Id{holder}))

	var got struct {
		Erasures int
		Oldest   time.Time
		Held     map[string]int
	}
	x.NoError(d.read(t, &got, "owed"), "an erasure owed is no finding")
	x.Equal(2, got.Erasures)
	x.False(got.Oldest.IsZero())
	x.Equal(map[string]int{holder.String(): 1}, got.Held)

	out, err = d.run(t, "owed")
	x.NoError(err)
	x.True(strings.HasPrefix(out, "2 erasures owed, the oldest since "), out)
	x.Contains(out, "held by tenant "+holder.String()+": 1\n")
}
