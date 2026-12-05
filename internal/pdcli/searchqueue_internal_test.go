package pdcli

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/schema"
)

// TestTheQueueThatIsWrittenIsTheQueueThatShips: `pd gen` copies the file it
// names, and payday ships what is in `schema/search` -- numbered at the app's
// domain, and taken out when the declaration goes.
func TestTheQueueThatIsWrittenIsTheQueueThatShips(t *testing.T) {
	x := require.New(t)

	ships, err := fs.ReadDir(schema.FS(), schema.DirSearch)
	x.NoError(err)
	files := []string{}
	for _, v := range ships {
		files = append(files, v.Name())
	}
	names := []string{}
	features, err := schema.Features()
	x.NoError(err)
	for _, v := range searchFiles {
		names = append(names, v.Name)
		x.Equal(schema.DirSearch, features[v.Own])
	}
	x.ElementsMatch(files, names)

	root, dst := t.TempDir(), t.TempDir()
	l := Layout{Root: root, ProtoPkg: "app", Module: "example.com/app", Pkg: "example.com/app",
		SearchQueue: &SearchQueue{Domain: 44, At: "proto/app/app.proto"}}
	x.NoError(os.MkdirAll(l.Path(DirExt, "payday"), 0o755))

	g := Gen{Layout: l}
	x.NoError(g.searchQueue(context.Background(), dst))
	b, err := os.ReadFile(filepath.Join(dst, "searchstale.proto"))
	x.NoError(err)
	x.Contains(string(b), "domain: 44")
	x.Contains(string(b), "package app;")
	x.Contains(string(b), "own: OWN_SEARCH_STALE")

	g.Layout.SearchQueue = nil
	x.NoError(g.searchQueue(context.Background(), dst))
	_, err = os.Stat(filepath.Join(dst, "searchstale.proto"))
	x.True(os.IsNotExist(err), "the queue survived its declaration")
}

// TestAnAppWithAQueueHasTheQueuesNamesTaken: a message, an enum or a service
// of the queue's names, or a file of its name, is refused once the app
// declares a queue, and is the app's own business until then.
func TestAnAppWithAQueueHasTheQueuesNamesTaken(t *testing.T) {
	x := require.New(t)

	root := t.TempDir()
	x.NoError(os.MkdirAll(filepath.Join(root, DirProto, "app"), 0o755))
	p := filepath.Join(root, DirProto, "app", "plan.proto")
	l := Layout{Root: root, ProtoPkg: "app"}

	for _, src := range []string{
		"message SearchStale {}",
		"enum SearchStaleKind { SEARCH_STALE_KIND_UNSPECIFIED = 0; }",
		"service SearchStaleService {}",
	} {
		x.NoError(os.WriteFile(p, []byte("edition = \"2023\"; package app; "+src), 0o644))

		l.SearchQueue = nil
		x.NoError(checkSearchNames(l), src)

		l.SearchQueue = &SearchQueue{Domain: 44, At: "proto/app/app.proto"}
		x.ErrorContains(checkSearchNames(l), "declares a search queue", src)
	}

	x.NoError(os.Remove(p))
	x.NoError(os.WriteFile(filepath.Join(root, DirProto, "app", "searchstale.proto"), []byte("edition = \"2023\"; package app;"), 0o644))
	x.ErrorContains(checkSearchNames(l), "searchstale.pb.go")
}

// TestAQueueIsDeclaredOnceAtANumberOfItsOwn: read off the file that says
// `option (payday.app)`, held to what the same app numbers -- the copy of
// entitlements included -- and said in one file.
func TestAQueueIsDeclaredOnceAtANumberOfItsOwn(t *testing.T) {
	x := require.New(t)

	declared := func(t *testing.T, files map[string]string) (Layout, error) {
		t.Helper()

		root := t.TempDir()
		for name, src := range files {
			p := filepath.Join(root, DirProto, "app", name)
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
			require.NoError(t, os.WriteFile(p, []byte(src), 0o644))
		}

		l := Layout{Root: root, ProtoPkg: "app"}
		var err error
		if l.Past, err = readPast(l); err != nil {
			return l, err
		}
		if l.Notify, err = readNotify(l); err != nil {
			return l, err
		}
		if l.Domains, err = readDomains(l); err != nil {
			return l, err
		}
		if l.Entitlements, err = readEntitlements(l); err != nil {
			return l, err
		}
		l.SearchQueue, err = readSearchQueue(l)

		return l, err
	}
	head := "edition = \"2023\";\npackage app;\nimport \"payday.proto\";\n"

	l, err := declared(t, map[string]string{"app.proto": head + "option (payday.app) = {search: {queue: 44}};\n"})
	x.NoError(err)
	x.Equal(uint32(44), l.SearchQueue.Domain)
	x.Equal("proto/app/app.proto", l.SearchQueue.At)

	l, err = declared(t, map[string]string{"app.proto": head + "option (payday.app) = {entitlements: {domain: 43}};\n"})
	x.NoError(err)
	x.Nil(l.SearchQueue)

	for src, says := range map[string]string{
		"option (payday.app) = {search: {}};":                                                                     "says no `queue:`",
		"option (payday.app) = {search: {queue: 3}};":                                                             "is payday's",
		"option (payday.app) = {past: {event: 17, fact: 44}, search: {queue: 44}};":                               "past.fact",
		"option (payday.app) = {notify: {notification: 44, receipt: 41, keep: {days: 30}}, search: {queue: 44}};": "notify.notification",
		"option (payday.app) = {domains: {access: 44}, search: {queue: 44}};":                                     "domains.access",
		"option (payday.app) = {entitlements: {domain: 44}, search: {queue: 44}};":                                "entitlements.domain",
	} {
		_, err := declared(t, map[string]string{"app.proto": head + src + "\n"})
		x.ErrorContains(err, says, src)
	}

	_, err = declared(t, map[string]string{
		"app.proto":   head + "option (payday.app) = {search: {queue: 44}};\n",
		"other.proto": head + "option (payday.app) = {search: {queue: 45}};\n",
	})
	x.ErrorContains(err, "both declare a search queue")
}

// TestAQueueNothingWritesIsSaid: `pd doctor` asks an app that declares a
// queue for `pd.SearchRecorder` among its recorders, read off its own Go and
// not its tests, and asks nothing of an app that declares none.
func TestAQueueNothingWritesIsSaid(t *testing.T) {
	wired := `package cmd

import (
	"github.com/acme/thing/server/bare"
	"github.com/acme/thing/server/pd"
)

func stack(content any) bare.Recorders {
	return bare.Recorders{pd.Recorder(content), pd.SearchRecorder(content), pd.AccessRecorder()}
}
`
	unwired := strings.Replace(wired, " pd.SearchRecorder(content),", "", 1)
	named := strings.Replace(wired, "pd.SearchRecorder(content)", "pd.SearchRecorder", 1)
	aliased := strings.ReplaceAll(wired, "pd.", "gen.")
	aliased = strings.Replace(aliased, `"github.com/acme/thing/server/pd"`, `gen "github.com/acme/thing/server/pd"`, 1)

	for name, v := range map[string]struct {
		declared bool
		files    map[string]string
		said     bool
	}{
		"wired":                       {true, map[string]string{"cmd/serve.go": wired}, false},
		"wired under another name":    {true, map[string]string{"cmd/serve.go": aliased}, false},
		"wired in another file":       {true, map[string]string{"cmd/serve.go": unwired, "cmd/stack.go": wired}, false},
		"no recorder":                 {true, map[string]string{"cmd/serve.go": unwired}, true},
		"named and never called":      {true, map[string]string{"cmd/serve.go": named}, true},
		"only in a test":              {true, map[string]string{"cmd/serve.go": unwired, "cmd/serve_test.go": wired}, true},
		"only in generated ent":       {true, map[string]string{"cmd/serve.go": unwired, "internal/ent/x.go": wired}, true},
		"no queue, no recorder":       {false, map[string]string{"cmd/serve.go": unwired}, false},
		"no queue and a recorder too": {false, map[string]string{"cmd/serve.go": wired}, false},
	} {
		t.Run(name, func(t *testing.T) {
			x := require.New(t)

			root := t.TempDir()
			for name, src := range v.files {
				p := filepath.Join(root, name)
				x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
				x.NoError(os.WriteFile(p, []byte(src), 0o644))
			}

			l := Layout{Root: root, Work: root, Module: "github.com/acme/thing"}
			if v.declared {
				l.SearchQueue = &SearchQueue{Domain: 44, At: "proto/thing/thing.proto"}
			}

			said := []string{}
			for _, f := range doctorSearchQueue(l) {
				said = append(said, f.String())
			}
			if !v.said {
				x.Empty(said)
				return
			}
			x.Len(said, 1)
			x.Contains(said[0], "proto/thing/thing.proto declares a search queue")
			x.Contains(said[0], "pd.SearchRecorder(content)", "the fix is what to type")
		})
	}
}
