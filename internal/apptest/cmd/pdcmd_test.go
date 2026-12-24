package cmd_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/xlitest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"uuid"

	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The commands payday generates nothing for and builds anyway.
//
// Everything here runs against the app's real server over a real connection:
// the same chain, the same interceptors, the same wall. A test that called the
// server directly would be testing the request builder and not the command --
// and the request builder is the part that is obviously right.

// dialed is the app, reachable, with a connection a command can be handed.
func (b *built) dialed(t *testing.T, ctx context.Context) *grpc.ClientConn {
	t.Helper()
	return pdtest.Serve(t, b.grpc(t, pdtest.Logging(t)))
}

// rooted is a fresh command tree on `conn`.
//
// Fresh per run because a command holds the values parsed into it, so running
// one twice would run it with what the first run left behind. `xlitest` says as
// much; this is that.
func rooted(t *testing.T, conn *grpc.ClientConn, opts ...pdcmd.Options) *xli.Command {
	t.Helper()

	tree, err := pdcmd.New(pdcmd.Static(conn), opts...)
	require.NoError(t, err)

	return &xli.Command{Name: "app", Commands: tree.Commands()}
}

// TestTheTreeIsWhatTheSchemaDeclared is the claim that makes this worth
// generating nothing for.
//
// A tree of "every entity gets every verb" would be wrong on this app: seven of
// its eleven entities have no `List`, because `list:` is a thing an entity
// declares and most did not. So `robot list` exists and `cell list` does not,
// and neither was written down anywhere.
func TestTheTreeIsWhatTheSchemaDeclared(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	tree, err := pdcmd.New(pdcmd.Static(b.dialed(t, ctx)))
	x.NoError(err)

	// Spelled out rather than asserted one `Nil` at a time, because a `Nil` on
	// a path is also what a typo answers -- `tree.Command("cell/listx")` is nil
	// too, and a test made of those asserts nothing at all.
	verbs := func(entity string) []string {
		c := tree.Command(entity)
		x.NotNil(c, entity)

		vs := []string{}
		for _, v := range c.Commands {
			vs = append(vs, v.Name)
		}

		return vs
	}

	// `Apply` is one of payday's two general writes and is closed unless an app
	// opts in, so it is not built and does not appear here even though `Robot`
	// has one.
	x.Equal([]string{"get", "list", "watch", "add", "patch", "erase"}, verbs("robot"),
		"robot declared list: and watch:, so it has both")
	x.Equal([]string{"get", "add", "erase"}, verbs("cell"),
		"cell declared no list:, so there is no list to call; and it asks for an Apply and no Patch, so there is no patch either")

	// `Tenant` is the one that says `watch` is read off the schema rather than
	// added to everything that can be listed: it has a `List` and no `Watch`,
	// because `watch:` is declared separately and it did not.
	x.Equal([]string{"get", "list", "add", "patch"}, verbs("tenant"),
		"tenant declared list: and no watch:, and this app's overlay switches its erase off")

	x.Nil(tree.Command("cell/list"))
	x.NotNil(tree.Command("robot/list"))
	x.Nil(tree.Command("tenant/watch"))
	x.NotNil(tree.Command("robot/watch"))

	// And `ls`, which is what this verb was called, is the same command by an
	// alias -- a path reads the way the command line does -- and is nothing
	// where there is no list for it to be.
	x.Same(tree.Command("robot/list"), tree.Command("robot/ls"))
	x.Nil(tree.Command("cell/ls"))
}

// TestACommandTravelsTheWholeStack is the command doing the only thing it does.
func TestACommandTravelsTheWholeStack(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	conn := b.dialed(t, ctx)

	// The credential rides on the context the app passes to `Run`, which is the
	// whole of how these commands are authenticated: `pdcmd` holds none and
	// dials nothing, so what this call may do is what the app decided here.
	as := b.travels(ctx)

	got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.
		Run(t, "holder", "get", "@acme/admin")

	x.NoError(got.Err)
	x.Contains(got.Stdout, "alias")
	x.Contains(got.Stdout, "admin")
}

// TestTheDefaultFormatIsReadable is the one that was got wrong first, so it is
// the one worth a test.
//
// prototext is what a protobuf library hands you, and taking it made the format
// a person sees most the format they could use least: every payday identifier
// is a `bytes` field, so `id` printed as an escaped byte string that nothing
// can be done with, and an unset timestamp printed as year one.
func TestTheDefaultFormatIsReadable(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: b.travels(ctx)}.
		Run(t, "holder", "get", "@acme/admin")
	x.NoError(got.Err)

	// The identifier is the uuid a person types back, not the bytes on the wire.
	x.Contains(got.Stdout, b.Holder.String())
	x.NotContains(got.Stdout, `\x`)

	// The nested tenant is a line, not a block -- and its unread timestamps,
	// which prototext prints as year one, are not there at all.
	x.Contains(got.Stdout, b.Tenant.String())
	x.NotContains(got.Stdout, "0001-01-01")
	x.NotContains(got.Stdout, "-62135596800")

	// And `-o prototext` is still exactly prototext, for when the question is
	// what is on the wire. Named after the encoding rather than `-o raw`,
	// because `raw` already names the *input* here -- the trailing protojson of
	// a request -- and one word for both halves of a call is a word that has to
	// be explained every time.
	raw := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: b.travels(ctx)}.
		Run(t, "holder", "get", "-o", "prototext", "@acme/admin")
	x.NoError(raw.Err)
	x.Contains(raw.Stdout, `\x`)
	x.NotContains(raw.Stdout, b.Holder.String())
}

// TestAppCanRenderOneMessageItsOwnWay is the typed half of output: a format for
// one message type, used where a person did not ask for a format.
func TestAppCanRenderOneMessageItsOwnWay(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	opts := pdcmd.Options{Renderers: map[protoreflect.FullName]pdcmd.Printer{
		"app.Holder": pdcmd.PrinterFunc(func(w io.Writer, m proto.Message) error {
			_, err := fmt.Fprintln(w, "a person")
			return err
		}),
	}}

	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: as}.
		Run(t, "holder", "get", "@acme/admin")
	x.NoError(got.Err)
	x.Equal("a person", strings.TrimSpace(got.Stdout))

	// And it does not touch the serialisations. A renderer that changed what
	// `-o json` produced would make a script's output depend on which app it
	// ran against.
	got = xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: as}.
		Run(t, "holder", "get", "-o", "json", "@acme/admin")
	x.NoError(got.Err)
	x.NotContains(got.Stdout, "a person")
	x.Contains(got.Stdout, "admin")
}

// TestTheWallIsStillTheWall: a command is a caller like any other.
//
// Without the credential the same call is refused, and it is refused by the
// server rather than by anything here. This is the test that says `pdcmd` is
// not a way around the wall -- which is the first question to ask of a package
// that builds admin commands for every entity.
func TestTheWallIsStillTheWall(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx)), Ctx: ctx}.
		Run(t, "holder", "get", "@acme/admin")

	x.Error(got.Err)
	x.Contains(got.Err.Error(), "Unauthenticated")
}

// TestTheRawRequestIsMergedOverTheArguments is the flexible half.
//
// The typed argument says what it is called; everything else the request can
// hold is protojson. A command with a flag per field would be a second copy of
// the schema, and the copy is what goes stale.
func TestTheRawRequestIsMergedOverTheArguments(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.
		Run(t, "holder", "add", "@acme/bob", `{"name":"Bob"}`)
	x.NoError(got.Err)
	x.Contains(got.Stdout, "bob")
	x.Contains(got.Stdout, "Bob", "the field no argument names came from the Json")

	// And it wins where the two overlap, which is what makes it an escape
	// hatch rather than a second way to say the same thing.
	got = xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.
		Run(t, "holder", "add", "@acme/carol", `{"alias":"carolyn"}`)
	x.NoError(got.Err)
	x.Contains(got.Stdout, "carolyn")
	x.Regexp(`alias +carolyn`, got.Stdout)
}

// TestTheRawRequestCanBeStdin, because a request composed by a script is not
// one somebody wants to quote for a shell.
func TestTheRawRequestCanBeStdin(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	got := xlitest.Harness{
		Cmd:   rooted(t, b.dialed(t, ctx)),
		Ctx:   b.travels(ctx),
		Stdin: `{"tenant":{"alias":"acme"},"alias":"dave","name":"Dave"}`,
	}.Run(t, "holder", "add", "-")

	x.NoError(got.Err)
	x.Contains(got.Stdout, "dave")
	x.Contains(got.Stdout, "Dave")
}

func TestTheFormats(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	run := func(t *testing.T, args ...string) xlitest.Result {
		t.Helper()
		return xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
	}

	t.Run("json is Json", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "json", "@acme/admin")
		x.NoError(got.Err)
		x.Contains(got.Stdout, `"alias"`)
		x.Contains(got.Stdout, `"admin"`)

		// Which of the two Jsons this is, and how they differ, is
		// TestThereAreTwoJsons.
	})

	t.Run("name is the identifier and nothing else", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "name", "@acme/admin")
		x.NoError(got.Err)
		x.Equal(b.Holder.String(), strings.TrimSpace(got.Stdout))
	})

	t.Run("table has a header and a row", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "list", "-o", "table")
		x.NoError(got.Err)

		lines := strings.Split(strings.TrimSpace(got.Stdout), "\n")
		x.GreaterOrEqual(len(lines), 2)
		x.Contains(lines[0], "ALIAS")
		x.Contains(lines[0], "AGE")
		x.NotContains(lines[0], "ID", "the identifier is wide, so a terminal shows the readable columns")
		x.Contains(got.Stdout, "admin")
	})

	t.Run("wide is the same table with the identifiers", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "list", "-o", "wide")
		x.NoError(got.Err)
		x.Contains(got.Stdout, "ID")
		x.Contains(got.Stdout, b.Holder.String())
	})

	t.Run("a template reads the names -o json prints", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "template={{.alias}}", "@acme/admin")
		x.NoError(got.Err)
		x.Equal("admin", strings.TrimSpace(got.Stdout))
	})

	t.Run("and one that is not a format is refused by name", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "yaml", "@acme/admin")
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "not a format")
	})
}

// TestAnEmptyListIsAList: a list with nothing in it says the key its rows are
// under, in every format that writes the answer's structure.
//
// It was `{}`, which a script reading `.items` read as null and a person read
// as no answer at all.
func TestAnEmptyListIsAList(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	run := func(t *testing.T, args ...string) string {
		t.Helper()
		got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, append([]string{"robot", "list"}, args...)...)
		require.NoError(t, got.Err)
		return got.Stdout
	}

	t.Run("json", func(t *testing.T) {
		x := require.New(t)
		x.JSONEq(`{"items": []}`, run(t, "-o", "json"))
	})
	t.Run("protojson", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "-o", "protojson")
		x.JSONEq(`{"items": []}`, got)

		res := &app.RobotListResponse{}
		x.NoError(protojson.Unmarshal([]byte(got), res), "and protojson reads it back")
	})
	t.Run("prototext", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "-o", "prototext")
		x.Equal("items: []", strings.TrimSpace(got))

		res := &app.RobotListResponse{}
		x.NoError(prototext.Unmarshal([]byte(got), res), "and prototext reads it back")
	})
	t.Run("a template reads what json writes", func(t *testing.T) {
		x := require.New(t)
		x.Equal("0", strings.TrimSpace(run(t, "-o", "template={{len .items}}")))
	})
	t.Run("a table is as it was", func(t *testing.T) {
		x := require.New(t)
		x.Equal("(none)", strings.TrimSpace(run(t, "-o", "table")))
	})

	t.Run("and a list with rows is as it was", func(t *testing.T) {
		x := require.New(t)
		b.sow(ctx, x, b.Tenant, 1, "arm-")

		var res struct {
			Items []map[string]any `json:"items"`
		}
		x.NoError(json.Unmarshal([]byte(run(t, "-o", "json")), &res))
		x.Len(res.Items, 1)
		x.Regexp(`items:\s+\{`, run(t, "-o", "prototext"))
	})
}

// TestAFormatThatIsNoneIsRefusedBeforeTheCall: a `-o` that names nothing, a
// template that does not parse and a --tz that names no zone are the command
// line's mistake, answered as an unknown flag is -- an xli.UsageError, which a
// caller tells a mistyped command from a failed call by -- and nothing is sent,
// by every generated command, read or write, a watch among them.
// TestNothingIsToldOfACallThatWasNotMade holds that a wrong -o sends no add.
func TestAFormatThatIsNoneIsRefusedBeforeTheCall(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	run := func(t *testing.T, args ...string) xlitest.Result {
		t.Helper()
		return xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
	}
	refused := func(t *testing.T, got xlitest.Result, says string) {
		t.Helper()
		x := require.New(t)

		x.Error(got.Err)
		var usage *xli.UsageError
		x.ErrorAs(got.Err, &usage, "the status a wrong flag has")
		x.Contains(got.Err.Error(), says)
		x.Empty(got.Stdout)
	}

	for _, c := range []struct {
		flag, value, says string
	}{
		{"-o", "yaml", "not a format"},
		{"-o", "template={{", "template"},
		{"--tz", "Nowhere/At_All", "--tz"},
	} {
		t.Run(c.flag+" "+c.value, func(t *testing.T) {
			refused(t, run(t, "holder", "add", c.flag, c.value, "@acme/zed"), c.says)

			// Nothing was sent: the row the command would have added is not
			// there.
			x := require.New(t)
			after := run(t, "holder", "get", "-o", "name", "@acme/zed")
			x.Error(after.Err)
			x.Contains(after.Err.Error(), "NotFound")
		})
	}

	t.Run("a read, a change, an erase and a watch alike", func(t *testing.T) {
		for _, args := range [][]string{
			{"holder", "get", "-o", "yaml", "@acme/admin"},
			{"holder", "list", "-o", "yaml"},
			{"holder", "patch", "-o", "yaml", "@acme/admin", `{"name":"Not Admin"}`},
			{"holder", "erase", "-o", "yaml", "@acme/admin"},
			{"robot", "watch", "-o", "yaml", "@acme/arm"},
		} {
			refused(t, run(t, args...), "not a format")
		}

		x := require.New(t)
		got := run(t, "holder", "get", "-o", "json", "@acme/admin")
		x.NoError(got.Err, "neither the change nor the erase was made")
		x.NotContains(got.Stdout, "Not Admin")
	})
}

// TestListPagesWithNext is the round trip the two paging flags exist for: the
// "next" of one answer, handed back, is the page after it.
//
// It is worth a test of its own because the halves have different names. The
// answer calls the cursor "next" and the generated request calls it "after",
// and a command that wrote the flag onto a field the request does not have
// would drop it without a word: every page would be the first page, and the
// first page again is exactly what an honest one-page list looks like.
func TestListPagesWithNext(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	b.sow(ctx, x, b.Tenant, 3, "arm-")

	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	// `-o json` rather than the default, because the cursor is part of the
	// answer and this reads it back the way a script paging through would.
	page := func(next string) (string, string) {
		t.Helper()

		args := []string{"robot", "list", "-o", "json", "--size", "1"}
		if next != "" {
			args = append(args, "--next", next)
		}

		got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
		x.NoError(got.Err)

		var res struct {
			Items []struct {
				Alias string `json:"alias"`
			} `json:"items"`
			Next string `json:"next"`
		}
		x.NoError(json.Unmarshal([]byte(got.Stdout), &res))
		x.Len(res.Items, 1, "one at a time is what --size asked for")

		return res.Items[0].Alias, res.Next
	}

	first, next := page("")
	x.NotEmpty(next, "three rows and a page of one, so there is more")

	seen := []string{first}
	for next != "" {
		alias, n := page(next)
		x.NotContains(seen, alias, "a row repeated, so the cursor went nowhere")

		seen = append(seen, alias)
		next = n

		x.LessOrEqual(len(seen), 3, "the cursor never ended")
	}

	x.Len(seen, 3, "read through, every row arrived once")
}

// TestAPageWithMoreSaysSoBesideTheRows: a table and `-o name` have no place for
// "next", so a list with another page says it on stderr, with the cursor that
// carries on, and stdout is the rows; and nothing is said on the last page, nor
// by the formats that have the cursor in them.
func TestAPageWithMoreSaysSoBesideTheRows(t *testing.T) {
	b, ctx := build(t)
	b.sow(ctx, require.New(t), b.Tenant, 3, "arm-")
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)
	run := func(t *testing.T, opts pdcmd.Options, args ...string) xlitest.Result {
		t.Helper()
		got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: as}.Run(t, append([]string{"robot", "list"}, args...)...)
		require.NoError(t, got.Err)
		return got
	}
	const more = "list: there are more rows than are shown; carry on with --next "

	for _, tc := range []struct {
		format string
		head   int
	}{{"name", 0}, {"table", 1}, {"wide", 1}} {
		t.Run(tc.format, func(t *testing.T) {
			x := require.New(t)

			got := run(t, pdcmd.Options{}, "-o", tc.format, "--size", "2")
			x.Len(strings.Split(strings.TrimSpace(got.Stdout), "\n"), tc.head+2, got.Stdout)
			x.NotContains(got.Stdout, "more rows")
			next, ok := strings.CutPrefix(got.Stderr, more)
			x.True(ok, "%q", got.Stderr)
			x.Equal(1, strings.Count(got.Stderr, "\n"), "one line")

			last := run(t, pdcmd.Options{}, "-o", tc.format, "--size", "2", "--next", strings.TrimSpace(next))
			x.Len(strings.Split(strings.TrimSpace(last.Stdout), "\n"), tc.head+1, last.Stdout)
			x.Empty(last.Stderr, "the last page")

			whole := run(t, pdcmd.Options{}, "-o", tc.format)
			x.Empty(whole.Stderr, "a list that is one page")
		})
	}

	t.Run("a table by default", func(t *testing.T) {
		x := require.New(t)
		x.Contains(run(t, pdcmd.Options{Default: "table"}, "--size", "2").Stderr, more)
	})
	for _, o := range []string{"pretty", "json", "prototext"} {
		t.Run(o+" has it", func(t *testing.T) {
			x := require.New(t)
			got := run(t, pdcmd.Options{}, "-o", o, "--size", "2")
			x.Contains(got.Stdout, "next")
			x.Empty(got.Stderr)
		})
	}
}

// TestAnAppCanAddAFormat: the escape hatch for output is the same interface the
// built-in formats implement.
func TestAnAppCanAddAFormat(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	opts := pdcmd.Options{Printers: map[string]pdcmd.Printer{
		"shout": pdcmd.PrinterFunc(func(w io.Writer, m proto.Message) error {
			for _, row := range pdcmd.Rows(m) {
				fd := row.Descriptor().Fields().ByName("alias")
				fmt.Fprintln(w, strings.ToUpper(row.Get(fd).String()))
			}

			return nil
		}),
	}}

	got := xlitest.Harness{Cmd: rooted(t, b.dialed(t, ctx), opts), Ctx: b.travels(ctx)}.
		Run(t, "holder", "get", "-o", "shout", "@acme/admin")

	x.NoError(got.Err)
	x.Equal("ADMIN", strings.TrimSpace(got.Stdout))
}

// TestAFormatAnAppAddedIsInTheHelp: `-o`'s help is where somebody looks for what
// it takes, and a format they are not told of is one nobody uses. A refusal
// lists the same names.
func TestAFormatAnAppAddedIsInTheHelp(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	none := pdcmd.PrinterFunc(func(io.Writer, proto.Message) error { return nil })
	opts := pdcmd.Options{Default: "shout", Printers: map[string]pdcmd.Printer{"shout": none, "csv": none, "table": none}}
	const all = "pretty, json, prototext, protojson, name, table, wide, csv, shout, template=..."

	for _, args := range [][]string{{"holder", "get"}, {"holder", "list"}, {"holder", "add"}, {"search"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			x := require.New(t)

			got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: ctx}.Run(t, append(args, "--help")...)
			x.NoError(got.Err)
			x.Contains(got.Stdout, "one of: "+all+" (default shout)")
		})
	}

	x := require.New(t)
	got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: b.travels(ctx)}.
		Run(t, "holder", "get", "-o", "yaml", "@acme/admin")
	x.ErrorContains(got.Err, "-o yaml: not a format; one of "+all)
}

// TestWhatAScriptReadsIsNotReplaced: `-o json` is the same document in every
// app, so an app that gives the name another meaning is refused as the tree is
// built -- and so is one whose default is no format, which printed prototext
// and said nothing.
func TestWhatAScriptReadsIsNotReplaced(t *testing.T) {
	to := pdcmd.Static(nil)
	said := func(v string) pdcmd.Printer {
		return pdcmd.PrinterFunc(func(w io.Writer, m proto.Message) error {
			_, err := io.WriteString(w, v)
			return err
		})
	}
	refused := func(o pdcmd.Options) []error {
		_, a := pdcmd.New(to, o)
		_, b := pdcmd.NewIn(to, "app", o)

		return []error{a, b}
	}

	for _, name := range []string{"json", "protojson", "prototext", "name"} {
		t.Run(name, func(t *testing.T) {
			for _, err := range refused(pdcmd.Options{Printers: map[string]pdcmd.Printer{name: said("mine")}}) {
				require.ErrorContains(t, err, fmt.Sprintf("Options.Printers replaces %q, which means the same in every app", name))
			}
		})
	}
	t.Run("a default that is no format", func(t *testing.T) {
		for _, err := range refused(pdcmd.Options{Default: "tabel"}) {
			require.ErrorContains(t, err, "Options.Default: -o tabel: not a format; one of pretty, json,")
		}
	})
	t.Run("a default that is a built-in, a template or the app's own", func(t *testing.T) {
		for _, name := range []string{"", "json", "template={{.id}}", "csv"} {
			for _, err := range refused(pdcmd.Options{Default: name, Printers: map[string]pdcmd.Printer{"csv": said("mine")}}) {
				require.NoError(t, err, "%q", name)
			}
		}
	})
	t.Run("what a person reads is the app's to replace, asked for or not", func(t *testing.T) {
		x := require.New(t)
		b, ctx := build(t)
		conn := b.dialed(t, ctx)
		opts := pdcmd.Options{Printers: map[string]pdcmd.Printer{"pretty": said("mine")}}

		for _, args := range [][]string{{"holder", "get", "@acme/admin"}, {"holder", "get", "-o", "pretty", "@acme/admin"}} {
			got := xlitest.Harness{Cmd: rooted(t, conn, opts), Ctx: b.travels(ctx)}.Run(t, args...)
			x.NoError(got.Err)
			x.Equal("mine", got.Stdout)
		}
	})
}

// TestAnEntitysItemsAreItsOwn: a message is a list because it is what a List
// answers with, and not because it has a field called `items`. A Job has one,
// so a Job was printed as its items: no identifier for `-o name`, and none of
// what the Job itself holds in a table or for a person.
func TestAnEntitysItemsAreItsOwn(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)

	add := func(t *testing.T, items ...*app.Job_Item) *app.Job {
		v, err := b.Ungated.Job().Add(b.as(ctx), app.JobAddRequest_builder{
			Tenant:   app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			RobotId:  b.Holder.Bytes(),
			IssuerId: b.Holder.Bytes(),
			Items:    items,
		}.Build())
		require.NoError(t, err)

		return v
	}
	run := func(t *testing.T, v *app.Job, format string) string {
		id, err := pdid.From(v.GetId())
		require.NoError(t, err)

		args := []string{"job", "get", id.String()}
		if format != "" {
			args = []string{"job", "get", "-o", format, id.String()}
		}
		got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: b.travels(ctx)}.Run(t, args...)
		require.NoError(t, got.Err)

		return got.Stdout
	}

	full := add(t,
		app.Job_Item_builder{What: "weld", Count: 3}.Build(),
		app.Job_Item_builder{What: "paint", Count: 1}.Build(),
	)
	id, err := pdid.From(full.GetId())
	require.NoError(t, err)

	t.Run("Rows", func(t *testing.T) {
		x := require.New(t)
		vs := pdcmd.Rows(full)
		x.Len(vs, 1)
		x.Equal(protoreflect.FullName("app.Job"), vs[0].Descriptor().FullName())
		x.Empty(pdcmd.Rows(&app.RobotListResponse{}), "and a list with nothing in it has no rows")
	})
	t.Run("name", func(t *testing.T) {
		require.Equal(t, id.String()+"\n", run(t, full, "name"))
	})
	t.Run("pretty", func(t *testing.T) {
		x := require.New(t)
		got := run(t, full, "")
		x.Contains(got, id.String())
		x.Contains(got, "robot_id")
		x.Regexp(`(?m)^items +\(2\)$`, got)
		x.Contains(got, "weld")
	})
	t.Run("table", func(t *testing.T) {
		x := require.New(t)
		got := run(t, full, "table")
		x.NotContains(got, "WHAT")
		x.NotContains(got, "weld")
		x.Len(strings.Split(strings.TrimSpace(got), "\n"), 2, "a header and the Job:\n%s", got)
	})

	// And one with none is not a list with nothing in it.
	bare := add(t)
	for _, format := range []string{"json", "protojson", "prototext"} {
		t.Run("no items, "+format, func(t *testing.T) {
			require.NotContains(t, run(t, bare, format), "items")
		})
	}
	t.Run("no items, table", func(t *testing.T) {
		require.NotContains(t, run(t, bare, "table"), "(none)")
	})
}

// TestOneCommandCanBeReplaced is the reason this is a library rather than a
// generator.
//
// An app that means something particular by a verb swaps that one command and
// keeps the rest. What goes in is an `*xli.Command`, which is what came out --
// so a hand-written command is not a lesser kind of command here.
func TestOneCommandCanBeReplaced(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	tree, err := pdcmd.New(pdcmd.Static(b.dialed(t, ctx)))
	x.NoError(err)

	x.NoError(tree.Replace("holder/erase", &xli.Command{
		Brief: "refuse, because this deployment does not erase people",
		Args:  arg.Args{&pdcmd.ArgRef{Name: "REF"}},
		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			return errors.New("people are erased in the identity store, not here")
		}),
	}))

	root := &xli.Command{Name: "app", Commands: tree.Commands()}
	got := xlitest.Harness{Cmd: root, Ctx: b.travels(ctx)}.Run(t, "holder", "erase", "@acme/admin")

	x.Error(got.Err)
	x.Contains(got.Err.Error(), "people are erased in the identity store")

	// And the rest of the tree is untouched.
	x.NotNil(tree.Command("holder/get"))
}

// TestReplacingWhatIsNotThereIsRefused, because the alternative is a command
// that silently never runs -- a typo and a deliberate addition look identical
// at the call site.
func TestReplacingWhatIsNotThereIsRefused(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	tree, err := pdcmd.New(pdcmd.Static(b.dialed(t, ctx)))
	x.NoError(err)

	x.Error(tree.Replace("holder/gett", &xli.Command{}))
	x.Error(tree.Replace("cell/list", &xli.Command{}), "cell has no list to replace")
}

// TestATreeCanBeNarrowed: a deployment that serves a subset says so.
func TestATreeCanBeNarrowed(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	tree, err := pdcmd.New(pdcmd.Static(b.dialed(t, ctx)))
	x.NoError(err)

	x.NoError(tree.Drop("holder/erase"))
	x.Nil(tree.Command("holder/erase"))
	x.NotNil(tree.Command("holder/get"))

	x.NoError(tree.Drop("audit"))
	x.Nil(tree.Command("audit"))
	x.Nil(tree.Command("audit/get"), "the whole group went")

	for _, c := range tree.Commands() {
		x.NotEqual("audit", c.Name)
	}
}

// TestAnIdentifierIsWhatTheSchemaSaysItIs, and not what its name looks like.
//
// The first version of the pretty format matched `id` and anything ending in
// `_id`, which is payday's field-number rule written in names and is wrong on
// this app: `Audit.trace_id` is a `bytes` field ending in `_id` that carries no
// `type: TYPE_UUID`, because it is a trace identifier from somewhere else. A
// rule about names prints it as a uuid that names nothing here.
func TestAnIdentifierIsWhatTheSchemaSaysItIs(t *testing.T) {
	x := require.New(t)

	u, err := pdid.Mint(pd.AuditDomain, uuid.Nil(), false)
	x.NoError(err)
	id := pdid.Id(u)

	trace := []byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

	var b strings.Builder
	x.NoError(pdcmd.Pretty.Print(&b, app.Audit_builder{
		Id:      id.Bytes(),
		TraceId: trace,
		Action:  "Add",
	}.Build()))

	got := b.String()
	x.Contains(got, id.String(), "the key carries TYPE_UUID")
	x.NotContains(got, "dead-beef", "and the trace identifier does not, so it is not drawn as one")
	x.Contains(got, "(16 bytes)", "what a bytes field payday did not put there is worth saying")
}

// TestThereAreTwoJsons, and which one somebody gets is which one they asked for.
//
// protojson is right about `bytes` and useless to a person: every payday
// identifier is one, so `-o protojson` answers base64 that has to be decoded
// before it means anything. Rewriting it in place would break the property that
// makes `-o protojson` worth having -- that a script can feed it back.
func TestThereAreTwoJsons(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	run := func(t *testing.T, args ...string) xlitest.Result {
		t.Helper()
		return xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
	}

	t.Run("protojson is exactly protojson", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "protojson", "@acme/admin")
		x.NoError(got.Err)
		x.NotContains(got.Stdout, b.Holder.String())

		var v map[string]any
		x.NoError(json.Unmarshal([]byte(got.Stdout), &v))
		x.Equal(base64.StdEncoding.EncodeToString(b.Holder.Bytes()), v["id"])
	})

	t.Run("json writes the identifiers a person writes", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "get", "-o", "json", "@acme/admin")
		x.NoError(got.Err)

		var v map[string]any
		x.NoError(json.Unmarshal([]byte(got.Stdout), &v), "still Json")
		x.Equal(b.Holder.String(), v["id"])
		x.Equal(b.Tenant.String(), v["tenant"].(map[string]any)["id"], "and inside a nested entity")

		// In the order the schema declares them, not alphabetically: `id` is
		// written first and read first, and an encoder that sorted would put
		// `alias` above it.
		x.Less(strings.Index(got.Stdout, `"id"`), strings.Index(got.Stdout, `"alias"`))
	})

	t.Run("and a bytes field payday did not put there stays base64", func(t *testing.T) {
		x := require.New(t)

		var s strings.Builder
		x.NoError(pdcmd.Json.Print(&s, app.Audit_builder{
			Id:      b.Holder.Bytes(),
			TraceId: []byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		}.Build()))

		var v map[string]any
		x.NoError(json.Unmarshal([]byte(s.String()), &v))
		x.Equal("3q2+7wECAwQFBgcICQoLDA==", v["traceId"], "no TYPE_UUID, so it is what it is")
	})
}

// TestAnIdentifierCanBeWrittenAsAUuid is the other half of the round trip.
//
// Without it this app prints an identifier one way and refuses to be told it
// that way: protojson reads `bytes` as base64, so the uuid somebody just read
// off the screen cannot be typed back into a request.
func TestAnIdentifierCanBeWrittenAsAUuid(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	run := func(t *testing.T, args ...string) xlitest.Result {
		t.Helper()
		return xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
	}

	t.Run("in a request", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "add",
			fmt.Sprintf(`{"tenant":{"id":"%s"},"alias":"erin"}`, b.Tenant))
		x.NoError(got.Err)
		x.Contains(got.Stdout, "erin")
		x.Contains(got.Stdout, b.Tenant.String())
	})

	t.Run("and base64 still works, because only an exact uuid is converted", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "add",
			fmt.Sprintf(`{"tenant":{"id":"%s"},"alias":"frank"}`,
				base64.StdEncoding.EncodeToString(b.Tenant.Bytes())))
		x.NoError(got.Err)
		x.Contains(got.Stdout, "frank")
	})

	// This is what the lenient reading is actually for, and it is not what it
	// looked like. protojson does not refuse a uuid: it accepts URL-safe base64
	// as well as standard, `-` is in that alphabet, and a uuid string decodes
	// to 27 bytes of nothing. The refusal comes later, from the server, about a
	// value nobody wrote.
	t.Run("and --in protojson is the stricter contract, which reads it as base64", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "add", "--in", "protojson",
			fmt.Sprintf(`{"tenant":{"id":"%s"},"alias":"grace"}`, b.Tenant))
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "27 bytes")
	})

	t.Run("and an input format that is not one is refused by name", func(t *testing.T) {
		x := require.New(t)

		got := run(t, "holder", "add", "--in", "yaml", `{"alias":"heidi"}`)
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "not an input format")
	})
}

// TestAnRpcThisAppWroteGetsACommandToo is the case the six verbs do not cover.
//
// payday closes the general writes on purpose, so an operation that means
// something -- moving a row to another tenant, say -- is an RPC the app
// declares in an overlay and implements in a layer. Nothing can generate a
// command for it, because nothing knows what it means. What can be shared is
// everything around it, which is what [pdcmd.Tree.Unary] is.
//
// It reaches a method by name and does not care where the method came from: an
// overlay and `pd gen` write into the same `ServiceDescriptor`, merged before
// generation. This app has one -- `RobotService.Move`, declared in
// `proto/ext/app/robot_svc.ext.proto` and answered in `server/core` -- so that
// is what is used here rather than something standing in for it.
func TestAnRpcThisAppWroteGetsACommandToo(t *testing.T) {
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	t.Run("the Rpc this app declared", func(t *testing.T) {
		x := require.New(t)

		tenant := app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build()
		cell, err := b.Ungated.Cell().Add(ctx, app.CellAddRequest_builder{
			Tenant: tenant, Alias: "floor-7",
		}.Build())
		x.NoError(err)
		_, err = b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: tenant, Alias: "arm-07",
		}.Build())
		x.NoError(err)

		tree, err := pdcmd.New(pdcmd.Static(conn))
		x.NoError(err)
		x.Nil(tree.Command("robot/move"), "the six verbs do not include it")

		c, err := tree.Unary("app.RobotService.Move")
		x.NoError(err)
		x.NoError(tree.Add("robot/move", c))

		// A format that is none is refused before the call here too, so the
		// robot is where it was. On a tree of its own, since a command keeps
		// the values parsed into it.
		other, err := pdcmd.New(pdcmd.Static(conn))
		x.NoError(err)
		oc, err := other.Unary("app.RobotService.Move")
		x.NoError(err)
		x.NoError(other.Add("robot/move", oc))
		wrong := xlitest.Harness{Cmd: &xli.Command{Name: "app", Commands: other.Commands()}, Ctx: as}.Run(t,
			"robot", "move", "-o", "yaml", "@acme/arm-07",
			fmt.Sprintf(`{"to":{"id":"%s"}}`, mustId(x, cell.GetId())))
		var usage *xli.UsageError
		x.ErrorAs(wrong.Err, &usage)
		still := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, "robot", "get", "-o", "json", "@acme/arm-07")
		x.NoError(still.Err)
		x.NotContains(still.Stdout, mustId(x, cell.GetId()).String(), "the move was not made")

		root := &xli.Command{Name: "app", Commands: tree.Commands()}
		got := xlitest.Harness{Cmd: root, Ctx: as}.Run(t,
			"robot", "move", "@acme/arm-07",
			fmt.Sprintf(`{"to":{"id":"%s"}}`, mustId(x, cell.GetId())))

		x.NoError(got.Err)
		x.Contains(got.Stdout, "arm-07")
		x.Contains(got.Stdout, mustId(x, cell.GetId()).String(),
			"and it is in the cell it was moved to")
	})

	t.Run("and one payday generated but does not build", func(t *testing.T) {
		x := require.New(t)

		tree, err := pdcmd.New(pdcmd.Static(conn))
		x.NoError(err)
		x.Nil(tree.Command("robot/apply"), "Apply is a general write and is not built")

		c, err := tree.Unary("app.RobotService.Apply")
		x.NoError(err)
		x.NoError(tree.Add("robot/apply", c))

		root := &xli.Command{Name: "app", Commands: tree.Commands()}
		got := xlitest.Harness{Cmd: root, Ctx: as}.Run(t,
			"robot", "apply", "@acme/nothing", `{"patch":{}}`)

		// The refusal is the server's, about the patch -- so the request was
		// built, sent, and understood. That is what is being checked; a valid
		// patch would be checking `patch.Patch`.
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "delta")
	})

	t.Run("the reference argument is worked out from the request", func(t *testing.T) {
		x := require.New(t)

		tree, err := pdcmd.New(pdcmd.Static(conn))
		x.NoError(err)

		// `HolderGetRequest` has a `ref`, so the command takes one.
		c, err := tree.Unary("app.HolderService.Get")
		x.NoError(err)
		x.Equal("REF", c.Args[0].Info().Name)

		// `HolderAddRequest` does not, so it takes only the request.
		c, err = tree.Unary("app.HolderService.Add")
		x.NoError(err)
		x.Equal("REQ", c.Args[0].Info().Name)
	})

	t.Run("and what cannot be a command is refused while it is being wired", func(t *testing.T) {
		x := require.New(t)

		tree, err := pdcmd.New(pdcmd.Static(conn))
		x.NoError(err)

		_, err = tree.Unary("app.RobotService.Watch")
		x.ErrorContains(err, "is a stream")

		_, err = tree.Unary("app.RobotService.Nope")
		x.ErrorContains(err, "no such method")

		_, err = tree.Unary("app.NoSuchService.X")
		x.ErrorContains(err, "app.NoSuchService")
	})
}

// TestWhichAppThisConnectionSpeaksTo covers the case an embedded server creates.
//
// Two payday apps can share a process whenever their proto packages differ, and
// an app that embeds another is such a process: two `Holder` entities are in
// the registry at once and a connection cannot say which of them it reaches.
//
// **A package is not an app**, which is what this app is here to show: it holds
// entities in two -- `app`, and `shared` for a name meant to be the same word in
// more than one service -- and it is still one app, because `app/robot.proto`
// says `option (payday.app)`. So `Packages` finds two and `New` is not stuck:
// what it needs is the app's package, and one of them said so.
func TestWhichAppThisConnectionSpeaksTo(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)
	conn := b.dialed(t, ctx)

	x.Equal([]protoreflect.FullName{"app", "shared"}, pdcmd.Packages(),
		"both hold entities, which is what this lists")

	// And New answers, rather than refusing for finding two.
	guessed, err := pdcmd.New(pdcmd.Static(conn))
	x.NoError(err)
	x.NotNil(guessed.Command("holder/get"))

	tree, err := pdcmd.NewIn(pdcmd.Static(conn), "app")
	x.NoError(err)
	x.NotNil(tree.Command("holder/get"))

	got := xlitest.Harness{
		Cmd: &xli.Command{Name: "app", Commands: tree.Commands()},
		Ctx: b.travels(ctx),
	}.Run(t, "holder", "get", "@acme/admin")
	x.NoError(got.Err)
	x.Contains(got.Stdout, "admin")

	// A package with no entities builds an empty tree rather than failing, so
	// that a caller naming the wrong one finds out from the tree it got.
	none, err := pdcmd.NewIn(pdcmd.Static(conn), "payday")
	x.NoError(err)
	x.Empty(none.Commands())
}

// TestSharedThingIsServedLikeAnyOtherEntity is the "serves" of the claim in
// docs/guide/packages.md: `shared.Thing` generates, serves and reaches
// TypeScript like any other entity.
//
// Generation is proven by the tree above holding a `shared` package at all;
// this is the row actually going in and coming back out, through the same
// server, the same chain and the same credential everything in `app` travels.
// Driven through `NewIn` because that is how an embedded deployment would
// reach the shared package by name rather than by guess.
func TestSharedThingIsServedLikeAnyOtherEntity(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	// Fresh per run, for the reason on [rooted]: a command holds the values
	// parsed into it.
	sharedRoot := func() *xli.Command {
		tree, err := pdcmd.NewIn(pdcmd.Static(conn), "shared")
		x.NoError(err)

		return &xli.Command{Name: "app", Commands: tree.Commands()}
	}

	// `-o name` because the answer this test needs is the identifier: `Thing`
	// is named by identifier alone -- global, so no tenant to hang a slug on --
	// and the uuid printed here is what the `get` below types back.
	made := xlitest.Harness{Cmd: sharedRoot(), Ctx: as}.Run(t, "thing", "add", "-o", "name", "@gizmo")
	x.NoError(made.Err)

	id, err := pdid.Parse(strings.TrimSpace(made.Stdout))
	x.NoError(err)
	x.Equal(pd.ThingDomain, id.Domain(), "minted with the domain the shared schema declared")

	got := xlitest.Harness{Cmd: sharedRoot(), Ctx: as}.Run(t, "thing", "get", id.String())
	x.NoError(got.Err)
	x.Contains(got.Stdout, "gizmo", "the row round-trips")
	x.Contains(got.Stdout, id.String())
}

// mustId is a `bytes` identifier as the uuid a command line carries.
func mustId(x *require.Assertions, b []byte) pdid.Id {
	v, err := pdid.From(b)
	x.NoError(err)

	return v
}

// TestTheConnectionIsOpenedWhenACommandRuns is the whole reason [pdcmd.Connector]
// is a function.
//
// A tree is built while an app is assembling its commands, which is before a
// flag has been parsed and before a configuration file has been read -- and the
// address to dial is in that file. So an app that had to hand over a connection
// would have to open one before it knew where to.
func TestTheConnectionIsOpenedWhenACommandRuns(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	conn := b.dialed(t, ctx)

	opened, closed := 0, 0
	to := connectorFunc(func(context.Context) (pdcmd.Conn, func(), error) {
		opened++
		return conn, func() { closed++ }, nil
	})

	tree, err := pdcmd.New(to)
	x.NoError(err)
	x.Zero(opened, "building the tree opened a connection")

	root := &xli.Command{Name: "app", Commands: tree.Commands()}
	got := xlitest.Harness{Cmd: root, Ctx: b.travels(ctx)}.Run(t, "holder", "get", "@acme/admin")
	x.NoError(got.Err)

	x.Equal(1, opened)
	x.Equal(1, closed, "what was opened for the command was not let go of")
}

// TestPrintingHelpOpensNothing.
//
// `--help` and a completion are what somebody types while working out what to
// type next, and neither should be able to hang on a server that is not there.
// It is `mode.Run` that says so; a tree holding a socket could not.
func TestPrintingHelpOpensNothing(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	opened := 0
	to := connectorFunc(func(context.Context) (pdcmd.Conn, func(), error) {
		opened++
		return nil, nil, errors.New("this deployment cannot reach the server")
	})

	tree, err := pdcmd.New(to)
	x.NoError(err)

	root := &xli.Command{Name: "app", Commands: tree.Commands()}
	got := xlitest.Harness{Cmd: root, Ctx: b.travels(ctx)}.Run(t, "holder", "get", "--help")

	// The usage message, and no refusal -- which is the assertion: a connector
	// that cannot connect to anything is never asked.
	x.NoError(got.Err)
	x.Zero(opened)
	x.Contains(got.Stdout, "get")
}

// TestAConnectorThatCannotConnectIsTheCommandsAnswer, so that a bad address is
// reported by the command somebody ran rather than by the app starting up.
func TestAConnectorThatCannotConnectIsTheCommandsAnswer(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	tree, err := pdcmd.New(connectorFunc(func(context.Context) (pdcmd.Conn, func(), error) {
		return nil, nil, errors.New("server.addr names nothing")
	}))
	x.NoError(err)

	root := &xli.Command{Name: "app", Commands: tree.Commands()}
	got := xlitest.Harness{Cmd: root, Ctx: b.travels(ctx)}.Run(t, "holder", "get", "@acme/admin")

	x.Error(got.Err)
	x.Contains(got.Err.Error(), "server.addr names nothing")
}

// TestACommandOfTheAppsOwnGetsTheSameConnection.
//
// A command an app adds to the tree has to reach the same server the built ones
// do. Opening its own would be a second socket, a second credential to get
// right, and -- for a connector that hands out an in-process server -- a second
// server, which is a different database.
func TestACommandOfTheAppsOwnGetsTheSameConnection(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	conn := b.dialed(t, ctx)

	opened := 0
	tree, err := pdcmd.New(connectorFunc(func(context.Context) (pdcmd.Conn, func(), error) {
		opened++
		return conn, nil, nil
	}))
	x.NoError(err)

	var saw pdcmd.Conn
	x.NoError(tree.Add("holder/count", &xli.Command{
		Name:  "count",
		Brief: "how many there are",
		Handler: xli.Chain(tree.WithConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			saw = pdcmd.MustConn(ctx)

			c := app.NewHolderServiceClient(saw)
			vs, err := c.List(ctx, app.HolderListRequest_builder{}.Build())
			if err != nil {
				return err
			}

			cmd.Printf("%d\n", len(vs.GetItems()))

			return next(ctx)
		})),
	}))

	root := &xli.Command{Name: "app", Commands: tree.Commands()}
	got := xlitest.Harness{Cmd: root, Ctx: b.travels(ctx)}.Run(t, "holder", "count")
	x.NoError(got.Err)
	x.Equal("1\n", got.Stdout)

	x.Same(conn, saw, "the app's own command reached a different connection")
	x.Equal(1, opened, "it opened a second one")
}

// connectorFunc is a [pdcmd.Connector] written inline, which is a thing a test
// wants and an app does not.
//
// payday ships no such adapter on purpose. What an app writes is not a callback
// -- it is which address, which credential, and whether the server is in this
// process at all -- and those want a name and a comment saying why. A test's
// connector is none of that; it counts calls.
type connectorFunc func(ctx context.Context) (pdcmd.Conn, func(), error)

func (f connectorFunc) Connect(ctx context.Context) (pdcmd.Conn, func(), error) { return f(ctx) }

// TestListReadsTheOtherWayAndInANamedOrder: `--reverse` reads the list's order
// the other way round and `--order` names one the schema declared, and the two
// go together. A name the schema did not declare is refused, saying which ones
// it did.
func TestListReadsTheOtherWayAndInANamedOrder(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	for _, alias := range []string{"m-c", "m-a", "m-b"} {
		_, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  alias,
		}.Build())
		x.NoError(err)
	}

	conn := b.dialed(t, ctx)
	as := b.travels(ctx)
	ls := func(flags ...string) []string {
		t.Helper()

		got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, append([]string{"robot", "list", "-o", "json"}, flags...)...)
		x.NoError(got.Err)

		var res struct {
			Items []struct {
				Alias string `json:"alias"`
			} `json:"items"`
		}
		x.NoError(json.Unmarshal([]byte(got.Stdout), &res))
		aliases := []string{}
		for _, v := range res.Items {
			aliases = append(aliases, v.Alias)
		}

		return aliases
	}

	x.Equal([]string{"m-c", "m-a", "m-b"}, ls())
	x.Equal([]string{"m-b", "m-a", "m-c"}, ls("--reverse"))
	x.Equal([]string{"m-a", "m-b", "m-c"}, ls("--order", "alias"))
	x.Equal([]string{"m-c", "m-b", "m-a"}, ls("--order", "alias", "--reverse"))

	got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, "robot", "list", "--order", "height")
	x.ErrorContains(got.Err, `"height"`)
	x.ErrorContains(got.Err, "alias_desc", "and which orders there are")
}

// untouched is a connector a test holds never to be asked: what the command
// line got wrong is refused before an app's connector opens anything -- a
// database, a prompt for who is at the terminal.
type untouched struct{ t *testing.T }

func (u untouched) Connect(context.Context) (pdcmd.Conn, func(), error) {
	u.t.Error("the connector was asked for a connection")
	return nil, nil, errors.New("not connected")
}

// TestAWrongFlagIsRefusedBeforeTheConnectorIsAsked: a `-o` that names no
// format, a template that does not parse, a --tz that names no zone and an
// --in that names no input format are the command line's own failure, the
// status a wrong flag has (xli.UsageError), and are refused before the
// connector is asked for anything, on every command the tree builds and on a
// Tree.Unary one. A typo in `-o` used to open the database first, and a
// wrong --in was a plain error, after the connection.
func TestAWrongFlagIsRefusedBeforeTheConnectorIsAsked(t *testing.T) {
	commands := [][]string{
		{"holder", "add", "@acme/zed"},
		{"holder", "get", "@acme/admin"},
		{"holder", "list"},
		{"holder", "patch", "@acme/admin", `{"name":"x"}`},
		{"holder", "erase", "@acme/admin"},
		{"robot", "watch", "@acme/arm"},
		{"robot", "move", "@acme/arm-07", `{}`},
	}
	for _, wrong := range [][]string{
		{"-o", "yaml", "not a format"},
		{"-o", "template={{", "template"},
		{"--tz", "Nowhere/At_All", "--tz"},
		{"--in", "yaml", "--in"},
	} {
		says := wrong[2]
		wrong := wrong[:2]
		for _, c := range commands {
			t.Run(strings.Join(append(append([]string{}, c[:2]...), wrong...), " "), func(t *testing.T) {
				x := require.New(t)

				tree, err := pdcmd.New(untouched{t})
				x.NoError(err)
				m, err := tree.Unary("app.RobotService.Move")
				x.NoError(err)
				x.NoError(tree.Add("robot/move", m))

				args := append(append(append([]string{}, c[:2]...), wrong...), c[2:]...)
				got := xlitest.Harness{Cmd: &xli.Command{Name: "app", Commands: tree.Commands()}, Ctx: t.Context()}.Run(t, args...)
				var usage *xli.UsageError
				x.ErrorAs(got.Err, &usage, "the status a wrong flag has: %v", got.Err)
				x.Contains(got.Err.Error(), says)
			})
		}
	}
}

// TestATemplateThatDoesNotParseNamesItsFlag: a template that does not parse
// is refused as every other wrong flag is, naming the flag and the value, and
// then what is wrong with it once -- in the form a `-o` that names no format
// is refused in -- on a command the tree builds and on a Tree.Unary one. It
// said `template: template: :1: unclosed action`, which named no flag.
func TestATemplateThatDoesNotParseNamesItsFlag(t *testing.T) {
	for _, c := range [][]string{
		{"holder", "get", "-o", "template={{", "@acme/admin"},
		{"robot", "move", "-o", "template={{", "@acme/arm-07", `{}`},
	} {
		t.Run(c[1], func(t *testing.T) {
			x := require.New(t)

			tree, err := pdcmd.New(untouched{t})
			x.NoError(err)
			m, err := tree.Unary("app.RobotService.Move")
			x.NoError(err)
			x.NoError(tree.Add("robot/move", m))

			got := xlitest.Harness{Cmd: &xli.Command{Name: "app", Commands: tree.Commands()}, Ctx: t.Context()}.Run(t, c...)
			var usage *xli.UsageError
			x.ErrorAs(got.Err, &usage)
			x.ErrorContains(got.Err, "-o template={{: line 1: unclosed action")
			x.Equal(1, strings.Count(got.Err.Error(), "template"), got.Err.Error())
		})
	}

	// And Template says what is wrong with the text, once.
	_, err := pdcmd.Template("{{")
	require.EqualError(t, err, "line 1: unclosed action")
}
