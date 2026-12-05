package pdgen_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
)

// queueCopy is payday's SearchStale as `pd gen` writes it into an app
// declaring a search queue at `n`.
func queueCopy(t *testing.T, n int) string {
	t.Helper()

	drop := regexp.MustCompile(`(?m)^(edition|package|import|option (features|go_package))\b.*$`)
	zero := regexp.MustCompile(`(?m)^(\s*)domain: 0$`)

	b, err := os.ReadFile(filepath.Join("..", "..", "schema", "search", "searchstale.proto"))
	require.NoError(t, err)
	src := drop.ReplaceAllString(string(b), "")
	require.Len(t, zero.FindAllString(src, -1), 1, "searchstale.proto has one placeholder")

	return zero.ReplaceAllString(src, fmt.Sprintf("${1}domain: %d", n)) + "\n"
}

// found is an entity of the app's own that declares a search, and lost one
// beside it that declares none.
const found = `
message Robot {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string serial = 8;
  option (orm.message) = {rpc: {add: {many: {}}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 7, tenanted: {via: "tenant"}, erase: {hard: {}}, search: {fields: ["serial"]}};
}

message Lost {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  string serial = 8;
  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 8, tenanted: {via: "tenant"}, erase: {hard: {}}};
}
`

const queueDeclared = "option (payday.app) = {search: {queue: 44}};\n"

// TestTheQueueIsWhereTheAppSaysItIs: declared, it is payday's SearchStale at
// the app's number, before the wall, and one of payday's records -- so no
// trail, no check of the rows, no relation and no search ever reads it.
func TestTheQueueIsWhereTheAppSaysItIs(t *testing.T) {
	x := require.New(t)

	s, err := readAs(t, "fleet", queueDeclared+ownAll(t)+queueCopy(t, 44)+found)
	x.NoError(err)
	x.NoError(pdgen.CheckOwn(s))
	x.NotNil(s.SearchQueue)
	x.Equal(uint8(44), s.SearchQueue.Domain)

	v := s.Own(pdpb.Own_OWN_SEARCH_STALE)
	x.NotNil(v)
	x.Equal("fleet.SearchStale", string(v.FullName()))
	x.Equal(uint8(44), v.Domain)
	x.True(v.IsGlobal, "what takes the queue has no caller to be walled by")
	x.True(v.Records(), "the queue records what happens, and nothing records it")
	x.False(v.Checked())
	x.False(v.Serves(), "no RPC")
	x.Nil(v.Search)

	// And an app that declares none has none, a search notwithstanding.
	s, err = readAs(t, "fleet", ownAll(t)+found)
	x.NoError(err)
	x.NoError(pdgen.CheckOwn(s))
	x.Nil(s.SearchQueue)
	x.False(s.Has(pdpb.Own_OWN_SEARCH_STALE))
}

// TestTheQueueIsHeldToItsDeclaration: declared with no queue, a queue with no
// declaration -- the entity declared by hand -- a queue at another number, a
// number another entity holds, and a queue in an app that declares no search,
// which nothing would ever be written to.
func TestTheQueueIsHeldToItsDeclaration(t *testing.T) {
	x := require.New(t)

	s, err := readAs(t, "fleet", queueDeclared+ownAll(t)+found)
	x.NoError(err)
	x.ErrorContains(pdgen.CheckOwn(s), "declares a search queue")

	_, err = readAs(t, "fleet", ownAll(t)+queueCopy(t, 44)+found)
	x.ErrorContains(err, "declares none")

	_, err = readAs(t, "fleet", queueDeclared+ownAll(t)+queueCopy(t, 45)+found)
	x.ErrorContains(err, "declares 44 for it")

	other := `
message Other {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  option (orm.message) = {rpc: {get: {}}};
  option (payday.entity) = {domain: 44, global: {}, erase: {hard: {}}};
}
`
	_, err = readAs(t, "fleet", queueDeclared+ownAll(t)+queueCopy(t, 44)+found+other)
	x.ErrorContains(err, "gives it to the search queue")

	unsearched := strings.Replace(found, `, search: {fields: ["serial"]}`, "", 1)
	_, err = readAs(t, "fleet", queueDeclared+ownAll(t)+queueCopy(t, 44)+unsearched)
	x.ErrorContains(err, "no entity declares a search")
	x.ErrorContains(err, "a search with no engine needs no queue")

	_, err = readFiles(t, map[string]string{
		"test/a.proto": inPkg("fleet", queueDeclared+ownAll(t)+queueCopy(t, 44)+found),
		"test/b.proto": inPkg("fleet", "option (payday.app) = {search: {queue: 45}};\n"),
	})
	x.ErrorContains(err, "both declare a search queue")
}

// TestTheQueuesNumberIsOneNothingElseHolds, refused before anything is copied.
func TestTheQueuesNumberIsOneNothingElseHolds(t *testing.T) {
	app := pdpb.App_builder{
		Past:         pdpb.Past_builder{Event: 17, Fact: 16}.Build(),
		Notify:       pdpb.Notify_builder{Notification: 40, Receipt: 41}.Build(),
		Domains:      pdpb.Domains_builder{Archived: 240, Access: 241}.Build(),
		Entitlements: pdpb.Entitlements_builder{Domain: 43}.Build(),
	}.Build()

	for name, v := range map[string]struct {
		n    uint32
		says string
	}{
		"none":             {0, "says no `queue:`"},
		"too large":        {256, "does not fit"},
		"payday's below":   {6, "is payday's"},
		"payday's above":   {248, "is payday's"},
		"the past's":       {16, "past.fact"},
		"a notification":   {41, "notify.receipt"},
		"payday's archive": {240, "domains.archived"},
		"the entitlements": {43, "entitlements.domain"},
	} {
		t.Run(name, func(t *testing.T) {
			err := pdgen.CheckSearchQueue(pdpb.Search_builder{Queue: v.n}.Build(), app)
			require.ErrorContains(t, err, v.says)
		})
	}

	require.NoError(t, pdgen.CheckSearchQueue(pdpb.Search_builder{Queue: 44}.Build(), app))
	require.NoError(t, pdgen.CheckSearchQueue(nil, app))
}

// TestTheQueueIsWrittenOnlyForAnAppThatKeepsOne: what `pd gen` writes for an
// app that keeps a queue, and for one that declares a search and no queue
// exactly what it wrote before -- EmitSearchQueue writes nothing, and the
// trail's Record says and does what it did.
func TestTheQueueIsWrittenOnlyForAnAppThatKeepsOne(t *testing.T) {
	x := require.New(t)
	paths := pdgen.Paths{Ent: "example.com/app/internal/ent", Bare: "example.com/app/server/bare"}

	emitted := func(src string, audit, queue bool) string {
		s, p, err := readPlugin(t, map[string]string{"test/schema.proto": inPkg("fleet", src)})
		x.NoError(err)

		g := p.NewGeneratedFile("pd.go", "example.com/app/server/pd")
		g.P("package pd")
		g.P()
		if audit {
			pdgen.EmitAudit(g, s, paths, "example.com/app")
			pdgen.EmitSearch(g, s, paths, "example.com/app")
		}
		if queue {
			pdgen.EmitSearchQueue(g, s, paths, "example.com/app")
		}
		b, err := g.Content()
		x.NoError(err)

		return string(b)
	}
	emit := func(src string, queue bool) string { return emitted(src, true, queue) }

	none := ownAll(t) + found
	x.Equal(emit(none, false), emit(none, true), "an app with no queue is written nothing more")
	before := emit(none, true)
	for _, v := range []string{"SearchStale", "searchRecorded", "SearchRecorder", "SearchTenant", "SearchQueue", "content.Search"} {
		x.NotContains(before, v)
	}
	x.Contains(before, "// It writes nothing but the trail.", "Record says what it does")

	got := emit(queueDeclared+ownAll(t)+queueCopy(t, 44)+found, true)
	for _, v := range []string{
		"func SearchRecorder(content audit.Contents) bare.Recorder {",
		"return searchRecorder{on: content.Search}",
		"func SearchTenantErased(ctx context.Context, db *ent.Client, content audit.Contents, tenant pdid.Id) error {",
		"func SearchTenantRestored(ctx context.Context, db *ent.Client, content audit.Contents, tenant pdid.Id) error {",
		"func SearchQueue(db *ent.Client) search.Queue { return searchQueue{db: db} }",
		"func (q searchQueue) Due(ctx context.Context, now time.Time, n int) ([]search.Stale, error) {",
		"func (q searchQueue) OfKind(ctx context.Context, k search.StaleKind) ([]search.Stale, error) {",
		"func (q searchQueue) PutOff(ctx context.Context, ids []pdid.Id, until time.Time, why search.PutOffFor) error {",
		"func (q searchQueue) Remove(ctx context.Context, ids []pdid.Id) (int, error) {",
		"func (q searchQueue) Count(ctx context.Context, now time.Time) (search.QueueCount, error) {",
		// The lines never looked at by key, and those put off by when they
		// came due: each a range of the index on both.
		"Where(entSearchStale.DateDueIsNil(), entSearchStale.IdNEQ(searchUnkept)).",
		"Order(ent.Asc(entSearchStale.FieldId)).Limit(n)",
		"Order(ent.Asc(entSearchStale.FieldDateDue), ent.Asc(entSearchStale.FieldId)).Limit(n)",
		// Half a batch to each, whatever the other holds.
		"f, a := search.DueSplit(len(fresh), len(again), n)",
		// Every time it holds is the database's.
		"func (q searchQueue) Now(ctx context.Context) (time.Time, error) {",
		"SELECT CAST(FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000000) AS BIGINT)",
		// The one line a deployment with no engine keeps, at one key.
		"var searchUnkept = pdid.None(SearchStaleDomain).Uuid()",
		"func (q searchQueue) Mark(ctx context.Context) error {",
		"at, err := q.Now(ctx)",
		"func (q searchQueue) Unmark(ctx context.Context, at time.Time) (bool, error) {",
		"app.SearchStaleKind_SEARCH_STALE_KIND_EVERYTHING",
		// A write of Robot, and of nothing else, is a line.
		"case \"fleet.Robot\":",
		// Record and RecordErased add the lines of what they record.
		"if err := searchRecorded(ctx, db, content, ids); err != nil {",
		"if tenant.Domain() != TenantDomain {",
		"app.SearchStaleKind_SEARCH_STALE_KIND_TENANT_RESTORED",
	} {
		x.Contains(got, v)
	}
	// What the queue's own code names: Robot, and nothing that declares no
	// search -- the queue itself and the trail included.
	queue := emitted(queueDeclared+ownAll(t)+queueCopy(t, 44)+found, false, true)
	x.Contains(queue, "case RobotDomain:")
	for _, v := range []string{"\"fleet.Lost\"", "LostDomain", "\"fleet.Tenant\"", "TenantDomain:", "\"fleet.SearchStale\"", "SearchStaleDomain:", "\"fleet.Audit\"", "AuditDomain"} {
		x.NotContains(queue, v, "no line of what declares no search")
	}
}
