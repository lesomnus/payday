package cmd_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lesomnus/xli/xlitest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/lesomnus/payday/pdcmd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"

	app "github.com/lesomnus/payday/internal/apptest"
)

// searchable is the app, served, with two robots a search finds by "arm".
func searchable(t *testing.T) (run func(t *testing.T, args ...string) xlitest.Result, arms []pdid.Id) {
	t.Helper()
	b, ctx := build(t)
	conn := b.dialed(t, ctx)
	as := b.travels(ctx)

	for _, alias := range []string{"arm-01", "arm-02"} {
		v, err := b.Ungated.Robot().Add(ctx, app.RobotAddRequest_builder{
			Tenant: app.TenantRef_builder{Id: b.Tenant.Bytes()}.Build(),
			Alias:  alias,
		}.Build())
		require.NoError(t, err)
		arms = append(arms, idOf(t, v.GetId()))
	}

	return func(t *testing.T, args ...string) xlitest.Result {
		t.Helper()
		return xlitest.Harness{Cmd: rooted(t, conn), Ctx: as}.Run(t, args...)
	}, arms
}

// TestSearchIsACommand: `search` is at the top of the tree, beside the
// entities, because an entity of this app declares a search; it travels the
// whole stack, and its table says of each row what it is, what it is called
// and which row exactly.
func TestSearchIsACommand(t *testing.T) {
	x := require.New(t)
	run, arms := searchable(t)

	got := run(t, "search", "--type", "robot", "arm")
	x.NoError(got.Err)

	lines := strings.Split(strings.TrimSpace(got.Stdout), "\n")
	x.Len(lines, 3, got.Stdout)
	x.Equal([]string{"TYPE", "NAME", "ID"}, strings.Fields(lines[0]))
	x.Equal([]string{"app.Robot", "arm-01", arms[0].String()}, strings.Fields(lines[1]))
	x.Equal([]string{"app.Robot", "arm-02", arms[1].String()}, strings.Fields(lines[2]))
	x.Empty(got.Stderr, "an answer that is the whole of it says nothing more")
}

// TestSearchFlagsAreTheRequest: each flag is the field of the request it
// names, and the trailing protojson is merged over them, as on every command.
func TestSearchFlagsAreTheRequest(t *testing.T) {
	run, arms := searchable(t)

	t.Run("a type by its full name, a field, a match and a limit", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "app.Robot", "-f", "alias", "--match", "exact", "-o", "name", "arm-02")
		x.NoError(got.Err)
		x.Equal(arms[1].String(), strings.TrimSpace(got.Stdout))

		got = run(t, "search", "-t", "robot", "--match", "prefix", "--limit", "1", "-o", "name", "ARM")
		x.NoError(got.Err)
		x.Equal(arms[0].String(), strings.TrimSpace(got.Stdout))
	})

	t.Run("a field no type declares is the server's refusal", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robot", "-f", "serial", "arm")
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "serial")
	})

	t.Run("a type word no entity answers to is refused before the call", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robots", "arm")
		x.Error(got.Err)
		x.Contains(got.Err.Error(), "--type robots")
		x.Contains(got.Err.Error(), "robot", "it names what there is")
	})

	t.Run("the trailing request wins", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robot", "-o", "name", "arm", `{"query":"arm-02"}`)
		x.NoError(got.Err)
		x.Equal(arms[1].String(), strings.TrimSpace(got.Stdout))
	})

	t.Run("a match that is none is the command line's mistake", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "--match", "fuzzy", "arm")
		x.Error(got.Err)
	})
}

// TestSearchSaysWhenTheAnswerIsNotTheWholeOfIt: a row matched past the limit
// is said, and so is each type the search did not read to the end -- here a
// machine, which has no List for a search with no engine to read -- on
// stderr, whatever the format, so that what is on stdout is the answer and
// nothing else.
func TestSearchSaysWhenTheAnswerIsNotTheWholeOfIt(t *testing.T) {
	run, _ := searchable(t)

	for _, o := range []string{"table", "json"} {
		t.Run(o, func(t *testing.T) {
			x := require.New(t)
			got := run(t, "search", "--limit", "1", "-o", o, "arm")
			x.NoError(got.Err)
			x.Contains(got.Stderr, "more rows may match than are shown")
			x.Contains(got.Stderr, "app.Machine was not searched to the end: it has no List")
			x.NotContains(got.Stdout, "not searched to the end")
		})
	}
}

// TestSearchFormats: the structure-writing formats write the answer whole --
// the rows, `more` and `incomplete` -- and the table and `pretty`, the
// default, are the same table.
func TestSearchFormats(t *testing.T) {
	run, arms := searchable(t)

	t.Run("json", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "--limit", "1", "-o", "json", "arm")
		x.NoError(got.Err)

		var v struct {
			Hits []struct {
				Value map[string]any `json:"value"`
			} `json:"hits"`
			More       bool `json:"more"`
			Incomplete []struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"incomplete"`
		}
		x.NoError(json.Unmarshal([]byte(got.Stdout), &v), got.Stdout)
		x.Len(v.Hits, 1)
		x.Equal("type.googleapis.com/app.Robot", v.Hits[0].Value["@type"])
		x.Equal("arm-01", v.Hits[0].Value["alias"])
		x.True(v.More)
		x.Contains(v.Incomplete, struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		}{"app.Machine", "REASON_NO_LIST"})
	})

	t.Run("prototext", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robot", "-o", "prototext", "arm-01")
		x.NoError(got.Err)
		x.Contains(got.Stdout, "hits")
		x.Contains(got.Stdout, "arm-01")
	})

	t.Run("a template reads the names json prints", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robot", "-o", "template={{range .hits}}{{.value.alias}} {{end}}", "arm")
		x.NoError(got.Err)
		x.Equal("arm-01 arm-02", strings.TrimSpace(got.Stdout))
	})

	t.Run("pretty is the table", func(t *testing.T) {
		x := require.New(t)
		pretty := run(t, "search", "-t", "robot", "arm")
		x.NoError(pretty.Err)
		table := run(t, "search", "-t", "robot", "-o", "table", "arm")
		x.NoError(table.Err)
		x.Equal(table.Stdout, pretty.Stdout)
		x.Contains(pretty.Stdout, arms[0].String())
	})

	t.Run("nothing found", func(t *testing.T) {
		x := require.New(t)
		got := run(t, "search", "-t", "robot", "-o", "table", "nothing-like-it")
		x.NoError(got.Err)
		x.Equal("(none)", strings.TrimSpace(got.Stdout))
	})
}

// TestSearchSaysADeploymentServesNone: a server that serves no search answers
// Unimplemented -- an app that declares none, or hands `pd.Search` to
// nothing -- and the command says that in words.
func TestSearchSaysADeploymentServesNone(t *testing.T) {
	x := require.New(t)
	b, ctx := build(t)

	g := grpc.NewServer()
	pdpb.RegisterResourceServiceServer(g, pdpb.UnimplementedResourceServiceServer{})
	conn := pdtest.Serve(t, g)

	tree, err := pdcmd.New(pdcmd.Static(conn))
	x.NoError(err)
	got := xlitest.Harness{Cmd: rooted(t, conn), Ctx: b.travels(ctx)}.Run(t, "search", "arm")
	x.NotNil(tree.Command("search"))
	x.Error(got.Err)
	x.Contains(got.Err.Error(), "this deployment serves no search")
	x.Contains(got.Err.Error(), "pd.Search")
}
