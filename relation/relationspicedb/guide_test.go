package relationspicedb_test

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"github.com/lesomnus/payday/relation/relationspicedb"
	"github.com/stretchr/testify/require"
)

// The Go docs/guide/relationships.md gives in its section on this adapter,
// compiled and run: each function below holds one of the guide's blocks
// verbatim, and TestTheGuideSaysWhatTheseSay holds the guide to them. What an
// app has that this module does not -- its generated `pd`, its walled sink --
// is stood in for by the names the guide uses.

var pd = struct {
	RelationNames relation.Names
	NewRelations  func(relation.Checker, relation.Options) (*relation.Guard, error)
	Grouped       func(frame.Sets) frame.Sets
}{
	RelationNames: names(),
	NewRelations: func(c relation.Checker, o relation.Options) (*relation.Guard, error) {
		return relation.New(c, o, names(), names().Entities(), nil)
	},
	Grouped: func(of frame.Sets) frame.Sets { return of },
}

type walledSink struct{ guard *relation.Guard }

func (w walledSink) WithRelations(g *relation.Guard) walledSink { return walledSink{guard: g} }

type tokenStore struct{}

func (tokenStore) Newest(pdid.Id) (string, bool) { return "", false }

var (
	client relationspicedb.Client = &fake{}
	walled walledSink
	tokens tokenStore
)

func guideInstall() error {
	adapter, err := relationspicedb.New(client, relationspicedb.Options{Names: pd.RelationNames})
	guard, err := pd.NewRelations(adapter, relation.Options{Entities: []string{"app.Robot"}})
	walled = walled.WithRelations(guard)
	return err
}

func guideParents() error {
	adapter, err := relationspicedb.New(client, relationspicedb.Options{
		Names:   pd.RelationNames,
		Parents: map[string]string{"app.Cell": ""},
	})
	_ = adapter
	return err
}

func guideOverrides() (*relationspicedb.Adapter, error) {
	adapter, err := relationspicedb.New(client, relationspicedb.Options{
		Names:       pd.RelationNames,
		Prefix:      "myapp", // myapp/robot, myapp/holder
		Types:       map[string]string{"app.Robot": "droid"},
		Permissions: map[relation.Action]string{relation.Read: "view", relation.Add: "create"},
		Parents:     map[string]string{"app.Robot": "cell"},
		Subject: func(f *frame.Frame) (string, string, bool) {
			return "myapp/account", f.Account.String(), !f.Account.IsZero()
		},
	})
	return adapter, err
}

func guideConsistency() error {
	adapter, err := relationspicedb.New(client, relationspicedb.Options{
		Names: pd.RelationNames,
		Reads: relationspicedb.AtLeastAsFresh,
		Token: func(ctx context.Context) (string, bool) {
			return tokens.Newest(frame.Must(ctx).Tenant) // what your tuple writes got back
		},
	})
	_ = adapter
	return err
}

func guideSets(adapter *relationspicedb.Adapter) (frame.Sets, error) {
	cells, err := adapter.Sets("app.Cell", relationspicedb.SetsOptions{})
	grouped := pd.Grouped(cells)
	return grouped, err
}

func TestTheGuidesCodeRuns(t *testing.T) {
	require.NoError(t, guideInstall())
	require.NotNil(t, walled.guard)
	require.NoError(t, guideParents())
	require.NoError(t, guideConsistency())
	a, err := guideOverrides()
	require.NoError(t, err)

	// What the guide says the overrides ask.
	f := &fake{}
	client = f
	defer func() { client = &fake{} }()
	a, err = guideOverrides()
	require.NoError(t, err)
	robot, cell := pdid.New(robotDomain), pdid.New(cellDomain)
	account := pdid.New(holderDomain)
	_, err = a.Check(context.Background(), relation.Query{Frame: &frame.Frame{Account: account}, Items: []relation.Item{
		{Action: relation.Read, Entity: "app.Robot", Object: robot},
		{Action: relation.Add, Entity: "app.Robot", Object: pdid.None(robotDomain), Edges: []relation.Link{{Field: "cell", Entity: "app.Cell", Object: cell}}},
	}})
	require.NoError(t, err)
	require.Equal(t, []string{
		"myapp/droid:" + robot.String() + "#view@myapp/account:" + account.String(),
		"myapp/cell:" + cell.String() + "#create_droid@myapp/account:" + account.String(),
	}, lines(f.checks[0]))

	of, err := guideSets(adapter(t, &fake{}, options()))
	require.NoError(t, err)
	_, _, err = of(frame.Into(context.Background(), person()))
	require.NoError(t, err)
}

// The guide's section on this adapter, in blocks: each Go block is in this
// file as it is there, and its schema is the one the engine tests write.
//
// The guide is the repository's, and a module downloaded on its own -- into a
// consumer's module cache -- has none beside it. That, and only that, is
// skipped: payday's go.mod two directories up says this is the repository,
// where a guide missing is a failure, and CI's `spicedb` job fails a run in
// which anything skipped.
func TestTheGuideSaysWhatTheseSay(t *testing.T) {
	if b, err := os.ReadFile("../../go.mod"); err != nil || !regexp.MustCompile(`(?m)^module github\.com/lesomnus/payday$`).Match(b) {
		t.Skip("not in payday's repository, so there is no guide to hold to this")
	}
	guide, err := os.ReadFile("../../docs/guide/relationships.md")
	require.NoError(t, err)
	_, section, ok := strings.Cut(string(guide), "\n## SpiceDB: the reference adapter\n")
	require.True(t, ok, "the guide has no section on this adapter")
	section, _, _ = strings.Cut(section, "\n## ")

	self, err := os.ReadFile("guide_test.go")
	require.NoError(t, err)
	code := normalized(string(self))

	gos, zeds := 0, 0
	for _, b := range strings.Split(section, "\n```")[1:] {
		lang, body, ok := strings.Cut(b, "\n")
		if !ok || lang == "" {
			continue // a fence's end
		}
		switch lang {
		case "go":
			gos++
			require.Contains(t, code, normalized(body), "the guide's Go is not what this file compiles")
		case "zed":
			zeds++
			require.Equal(t, schema, body+"\n", "the guide's schema is not the one the engine tests write")
		}
	}
	require.Equal(t, 5, gos, "Go blocks in the section")
	require.Equal(t, 1, zeds, "schemas in the section")
}

// normalized is `s` with each line's indentation taken off, so a block the
// guide writes at the left margin is found inside a function's body.
func normalized(s string) string {
	vs := strings.Split(s, "\n")
	for i, v := range vs {
		vs[i] = strings.TrimLeft(v, "\t")
	}
	return "\n" + strings.Join(vs, "\n") + "\n"
}
