package pdcmd

import (
	"context"
	"testing"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/xlitest"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/pdpb"
)

// searchConn answers a search with `res`, or with `err`, and keeps what it was
// asked.
type searchConn struct {
	grpc.ClientConnInterface
	method string
	asked  *pdpb.SearchRequest
	res    *pdpb.SearchResponse
	err    error
}

func (c *searchConn) Invoke(_ context.Context, method string, in, out any, _ ...grpc.CallOption) error {
	c.method = method
	c.asked = proto.CloneOf(in.(*pdpb.SearchRequest))
	if c.err != nil {
		return c.err
	}
	if c.res != nil {
		proto.Merge(out.(proto.Message), c.res)
	}
	return nil
}

func searchRun(t *testing.T, c *searchConn, args ...string) xlitest.Result {
	t.Helper()
	tree := &Tree{run: &runner{conn: Static(c)}, pkg: "nothing.here"}
	md := pdpb.File_payday_resource_proto.Services().ByName("ResourceService").Methods().ByName("Search")
	cmd := cmdSearch(tree, md, &after{})
	return xlitest.Harness{Cmd: &xli.Command{Name: "app", Commands: xli.Commands{cmd}}}.Run(t, append([]string{"search"}, args...)...)
}

// TestSearchSendsWhatItsFlagsSay: every flag is the field of the request it
// names, and a type with a dot in it is a message's full name, sent as it is.
func TestSearchSendsWhatItsFlagsSay(t *testing.T) {
	x := require.New(t)
	c := &searchConn{}
	got := searchRun(t, c,
		"-t", "app.Robot", "--type", "shared.Thing",
		"-f", "alias", "--field", "keeper",
		"--label-key", "region",
		"--match", "prefix",
		"-n", "7",
		"arm")
	x.NoError(got.Err)
	x.Equal("/payday.ResourceService/Search", c.method)

	raw, err := protojson.Marshal(c.asked)
	x.NoError(err)
	x.JSONEq(`{
		"query": "arm",
		"match": "SEARCH_MATCH_PREFIX",
		"types": ["app.Robot", "shared.Thing"],
		"fields": ["alias", "keeper"],
		"labelKeys": ["region"],
		"limit": 7
	}`, string(raw))
}

// TestSearchRefusesOnTheCommandLine: a type word no entity of the tree is
// called, a match that is none, and a limit below zero are refused before
// anything is sent.
func TestSearchRefusesOnTheCommandLine(t *testing.T) {
	for _, args := range [][]string{
		{"-t", "robot", "arm"},
		{"--match", "fuzzy", "arm"},
		{"--limit", "-1", "arm"},
		{"-o", "yaml", "arm"},
	} {
		c := &searchConn{}
		got := searchRun(t, c, args...)
		require.Error(t, got.Err, "%v", args)
		require.Nil(t, c.asked, "%v: sent", args)
	}
}

// TestSearchSaysWhatItDidNotRead: `more` and each incomplete type are said on
// stderr, in words, and not on stdout.
func TestSearchSaysWhatItDidNotRead(t *testing.T) {
	x := require.New(t)
	c := &searchConn{res: pdpb.SearchResponse_builder{
		More: true,
		Incomplete: []*pdpb.SearchIncomplete{
			pdpb.SearchIncomplete_builder{Type: "app.Robot", Reason: pdpb.SearchIncomplete_REASON_UNFINISHED}.Build(),
			pdpb.SearchIncomplete_builder{Type: "app.Machine", Reason: pdpb.SearchIncomplete_REASON_NO_LIST}.Build(),
			pdpb.SearchIncomplete_builder{Type: "app.Joint", Reason: pdpb.SearchIncomplete_REASON_UNLISTABLE}.Build(),
			pdpb.SearchIncomplete_builder{Type: "app.Cell", Reason: pdpb.SearchIncomplete_REASON_TOO_MANY}.Build(),
		},
	}.Build()}

	got := searchRun(t, c, "arm")
	x.NoError(got.Err)
	x.Equal("(none)\n", got.Stdout)
	x.Equal(""+
		"search: more rows may match than are shown; narrow the query or raise --limit\n"+
		"search: app.Robot was not searched to the end: it has more rows than a search reads of a type by its List, and only those read were matched\n"+
		"search: app.Machine was not searched to the end: it has no List, and this search could read it only by its List\n"+
		"search: app.Joint was not searched to the end: the relationship engine cannot list which of its rows you may read\n"+
		"search: app.Cell was not searched to the end: you may read more of its rows than the relations narrow a read by\n",
		got.Stderr)

	got = searchRun(t, &searchConn{res: c.res}, "-o", "json", "arm")
	x.NoError(got.Err)
	x.Contains(got.Stdout, `"more": true`)
	x.Contains(got.Stderr, "more rows may match")
}

// TestSearchSaysADeploymentThatServesNone: Unimplemented is said in words,
// and any other refusal is passed on as the server put it.
func TestSearchSaysADeploymentThatServesNone(t *testing.T) {
	x := require.New(t)

	got := searchRun(t, &searchConn{err: status.Error(codes.Unimplemented, "method Search not implemented")}, "arm")
	x.Error(got.Err)
	x.Contains(got.Err.Error(), "this deployment serves no search")
	x.Equal(codes.Unimplemented, status.Code(got.Err), "and the status is still there to be read")

	got = searchRun(t, &searchConn{err: status.Error(codes.InvalidArgument, "app.Nope: no such type")}, "arm")
	x.Error(got.Err)
	x.NotContains(got.Err.Error(), "serves no search")
	x.Contains(got.Err.Error(), "app.Nope")
}
