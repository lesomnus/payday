package cmd_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/z"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/config/searchtest"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/pdtest"
	"github.com/lesomnus/payday/resource"

	app "github.com/lesomnus/payday/internal/apptest"
	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// The Go docs/guide/search.md gives of hiding a field from some callers: a
// wrapper in front of Search that narrows the fields a request matches. It is
// written out here as the guide has it, and run.

// fieldsHidden is ResourceService with the fields `hidden` taken out of every
// search made by a caller `sees` says no of.
type fieldsHidden struct {
	pdpb.ResourceServiceServer
	hidden []string
	sees   func(ctx context.Context) bool
}

func (s fieldsHidden) Search(ctx context.Context, req *pdpb.SearchRequest) (*pdpb.SearchResponse, error) {
	if s.sees(ctx) {
		return s.ResourceServiceServer.Search(ctx, req)
	}

	// No fields is every field, so the narrowed list is written out in full.
	fields := req.GetFields()
	if len(fields) == 0 {
		fields = declared(req.GetTypes())
	}
	kept := slices.DeleteFunc(slices.Clone(fields), func(f string) bool {
		return slices.Contains(s.hidden, f)
	})
	if len(kept) == 0 {
		// Every field it asked about is hidden from it. Sent on empty, the
		// request would ask about every field instead.
		return &pdpb.SearchResponse{}, nil
	}

	narrowed := proto.CloneOf(req)
	narrowed.SetFields(kept)
	return s.ResourceServiceServer.Search(ctx, narrowed)
}

// declared is every field the types named are found by -- every type's, when
// none is named.
func declared(types []string) []string {
	out := []string{}
	for _, typ := range pd.SearchNames.Types() {
		n, _ := pd.SearchNames.Of(typ)
		if len(types) > 0 && !slices.Contains(types, n.Entity) {
			continue
		}
		for _, f := range n.Fields {
			if !slices.Contains(out, f.Name) {
				out = append(out, f.Name)
			}
		}
	}
	return out
}

// TestSearchNarrowedByTheGuidesWrapper: with the guide's wrapper hiding a
// robot's keeper from a caller, a row that matches only in the keeper does not
// leave, on either path; and asking by longer and longer fragments of the
// keeper's name is answered exactly as it is when the keeper is somebody else.
// Without it, a declared field matches for everybody who may read the row --
// the rule payday gives, pinned here -- and a caller the wrapper lets see
// finds it too.
func TestSearchNarrowedByTheGuidesWrapper(t *testing.T) {
	w := newSearched(t)
	k := w.robot(t, w.Tenant, "arm-k", "Kim Minsu")
	w.robot(t, w.Tenant, "arm-x", "")
	name := "kim minsu"

	ask := func(t *testing.T, s pdpb.ResourceServiceServer, r *pdpb.SearchRequest) *pdpb.SearchResponse {
		res, err := s.Search(w.as(w.ctx), r)
		require.NoError(t, err)
		return res
	}
	fragments := func(t *testing.T, s pdpb.ResourceServiceServer) []*pdpb.SearchResponse {
		out := []*pdpb.SearchResponse{}
		for i := 1; i <= len(name); i++ {
			for _, r := range []*pdpb.SearchRequest{searchFor(name[:i]), searchFor(name[:i], inFields("keeper", "alias")), searchFor(name[:i], inFields("keeper"))} {
				out = append(out, ask(t, s, r))
			}
		}
		return out
	}

	before := map[bool][]*pdpb.SearchResponse{}
	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		x := require.New(t)
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})

		// The rule: found by the keeper, by whoever may read the robot.
		x.Equal([]string{"arm-k"}, foundNames(t, ask(t, srv, searchFor("minsu"))))
		x.Equal([]string{"arm-k"}, foundNames(t, ask(t, fieldsHidden{srv, []string{"keeper"}, func(context.Context) bool { return true }}, searchFor("minsu"))))

		hiding := fieldsHidden{srv, []string{"keeper"}, func(context.Context) bool { return false }}
		x.Empty(ask(t, hiding, searchFor("minsu")).GetHits())
		x.Empty(ask(t, hiding, searchFor("minsu", inFields("keeper"))).GetHits())
		x.Equal([]string{"arm-k"}, foundNames(t, ask(t, hiding, searchFor("arm-k"))), "and found by what is not hidden")
		before[e != nil] = fragments(t, hiding)
	})

	_, err := w.Ungated.Robot().Patch(w.ctx, app.RobotPatchRequest_builder{Ref: app.RobotRef_builder{Id: k.Bytes()}.Build(), Keeper: z.Ptr("Park Jisoo"), DateUpdated: w.robotAt(t, k).GetDateUpdated()}.Build())
	require.NoError(t, err)
	w.rows = slices.DeleteFunc(w.rows, func(v proto.Message) bool { return rowKey(t, v) == k })
	w.rows = append(w.rows, w.stored(t, app.Robot_builder{Id: k.Bytes()}.Build()))

	w.paths(t, func(t *testing.T, e *pdtest.SearchEngine) {
		srv := w.server(t, w.stack, e, nil, resource.SearchLimits{})
		after := fragments(t, fieldsHidden{srv, []string{"keeper"}, func(context.Context) bool { return false }})
		for i := range after {
			require.True(t, proto.Equal(before[e != nil][i], after[i]), "%q told something of the keeper", name[:i/3+1])
		}
	})
}

// lines is a logger that keeps what it is told, for a test that reads it.
type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestASearchIsRecordedAndItsQueryIsNot: over the wire, a search whose answer
// carries a robot's keeper, a person, leaves an access record of that robot
// as a Watch event carrying it would; and what was typed is found in no row of
// any table -- the access record, the trail, anything -- and in no line the
// server logged, even when the engine failed with the query in its own words.
func TestASearchIsRecordedAndItsQueryIsNot(t *testing.T) {
	const typed = "q7-mark" // stored as "Q7-Marker": typed differently from anything written
	for _, engine := range []bool{false, true} {
		t.Run(map[bool]string{false: "no engine", true: "engine"}[engine], func(t *testing.T) {
			x := require.New(t)
			var w *searched
			var e *pdtest.SearchEngine
			if !engine {
				w = newSearched(t)
			} else {
				// Named as a deployment names one, so the server is built
				// with it rather than handed it after.
				e = pdtest.NewSearchEngine(t)
				b, ctx := buildFrom(t, cmd.Config{
					Db:     dbOf(t),
					Watch:  config.WatchConfig{Broker: config.BrokerMemory},
					Search: searchtest.Named(t, e),
				})
				w = newSearchedOn(t, b, ctx)
			}
			k := w.robot(t, w.Tenant, "arm-k", "Kim Q7-Marker")
			if engine {
				w.index(t, e)
			}
			logged := &lines{}
			l := slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			// Both the logger each request carries and the server's, which a
			// search says its engine's failure to.
			g, err := w.Grpc(log.Into(t.Context(), l), cmd0, grpcx.Seed(func(ctx context.Context) context.Context { return log.Into(ctx, l) }))
			x.NoError(err)
			conn := pdtest.Serve(t, g)
			client := pdpb.NewResourceServiceClient(conn)

			res, err := client.Search(w.travels(w.ctx), searchFor(strings.ToUpper(typed), inFields("keeper"), limited(3)))
			x.NoError(err)
			x.Equal([]string{"arm-k"}, foundNames(t, res))
			if engine {
				x.NotEmpty(e.TakeQueries(), "found by the engine the deployment named")
			}

			rs := w.accessed(t, w.ctx)
			x.Len(rs, 1)
			x.Equal(pdpb.ResourceService_Search_FullMethodName, rs[0].Action)
			x.Equal([][]byte{k.Bytes()}, rs[0].Subjects, "the robot whose keeper was shown")
			d := detail(t, rs[0])
			kept := &pdpb.SearchRequest{}
			x.NoError(proto.Unmarshal(d.GetRequest(), kept))
			x.Empty(kept.GetQuery(), "what was typed")
			x.Equal([]string{"keeper"}, kept.GetFields(), "and the rest of what it asked is kept")
			x.EqualValues(3, kept.GetLimit())

			if engine {
				e.OnFind().Fail(fmt.Errorf("the index has no %q", typed))
				_, err := client.Search(w.travels(w.ctx), searchFor(typed))
				x.Equal(codes.Unavailable, status.Code(err))
				x.NotContains(status.Convert(err).Message(), typed)
				x.Contains(logged.String(), "search engine failed", "the failure is logged")
			}

			for _, marker := range []string{typed, strings.ToUpper(typed)} {
				x.NotContains(logged.String(), marker, "a log line holds the query")
				tables, err := tablesHolding(w.ctx, w.Db, w.Dialect, marker)
				x.NoError(err)
				x.Empty(tables, "a row holds the query")
			}
			// And the check can see a value: what the robot was written with.
			tables, err := tablesHolding(w.ctx, w.Db, w.Dialect, "Q7-Marker")
			x.NoError(err)
			x.Contains(tables, "robot")
		})
	}
}

// tablesHolding is every table of `db` with a row any column of which holds
// `marker`, read as bytes.
func tablesHolding(ctx context.Context, db *sql.DB, dialect string, marker string) ([]string, error) {
	q := `SELECT name FROM sqlite_master WHERE type = 'table'`
	if dialect != config.DialectSQLite {
		q = `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`
	}
	rs, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	tables := []string{}
	for rs.Next() {
		var v string
		if err := rs.Scan(&v); err != nil {
			rs.Close()
			return nil, err
		}
		tables = append(tables, v)
	}
	rs.Close()
	if err := rs.Err(); err != nil {
		return nil, err
	}

	out := []string{}
	for _, table := range tables {
		rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT * FROM %q`, table))
		if err != nil {
			return nil, err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return nil, err
		}
		found := false
		for rows.Next() && !found {
			vs := make([]sql.RawBytes, len(cols))
			ps := make([]any, len(cols))
			for i := range vs {
				ps[i] = &vs[i]
			}
			if err := rows.Scan(ps...); err != nil {
				rows.Close()
				return nil, err
			}
			for _, v := range vs {
				if bytes.Contains(v, []byte(marker)) {
					found = true
				}
			}
		}
		rows.Close()
		if found {
			out = append(out, table)
		}
	}
	return out, nil
}
