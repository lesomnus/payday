package pdcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// What `pd doctor` asks of an app's search index (payday#379): that an app
// that keeps a queue builds the loop that takes it, with its parts, and runs
// it -- read off the app's own Go, a few lines of it in a module of its own.

// indexed is what the doctor says of the index of an app of `files`, which
// keeps a search queue when `queue` is true.
func indexed(t *testing.T, queue bool, files map[string]string) string {
	t.Helper()
	x := require.New(t)

	root := t.TempDir()
	for name, src := range files {
		p := filepath.Join(root, name)
		x.NoError(os.MkdirAll(filepath.Dir(p), 0o755))
		x.NoError(os.WriteFile(p, []byte(src), 0o644))
	}

	l := Layout{Root: root, Work: root, Module: "github.com/acme/thing"}
	if queue {
		l.SearchQueue = &SearchQueue{Domain: 44, At: "proto/app/app.proto"}
	}
	said := []string{}
	for _, v := range doctorSearchIndex(l) {
		said = append(said, v.String())
	}

	return strings.Join(said, "\n")
}

// indexing is the wiring docs/guide/search.md gives.
const indexing = `package cmd

import (
	"github.com/lesomnus/payday/search"

	"github.com/acme/thing/server/pd"
)

type Server struct {
	Index *search.Indexer
	Fresh *search.Fresh
	Spin  []any
}

func Build(engine search.Engine) *Server {
	s := &Server{}
	if engine != nil {
		s.Index = &search.Indexer{
			Queue:  pd.SearchQueue(nil),
			Rows:   pd.SearchRows(nil),
			Engine: engine,
			Shape:  search.ShapeOf(pd.SearchNames),
		}
		s.Spin = append(s.Spin, s.Index)
		s.Fresh = &search.Fresh{Indexer: *s.Index}
	} else {
		s.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(nil)})
	}

	return s
}
`

// TestTheIndexTheGuideGivesIsWell, and an app with no queue is asked nothing.
func TestTheIndexTheGuideGivesIsWell(t *testing.T) {
	require.Empty(t, indexed(t, true, map[string]string{"cmd/serve.go": indexing}))
	require.Empty(t, indexed(t, false, map[string]string{"cmd/serve.go": "package cmd\n"}))
}

// TestAQueueNothingTakesIsSaid: a queue and no indexer -- and one only a test
// builds is not the app's.
func TestAQueueNothingTakesIsSaid(t *testing.T) {
	x := require.New(t)

	said := indexed(t, true, map[string]string{"cmd/serve.go": "package cmd\n"})
	x.Contains(said, "proto/app/app.proto declares a search queue, and no search.Indexer is built to take it")
	x.Contains(said, "Rows:   pd.SearchRows(client),")

	said = indexed(t, true, map[string]string{"cmd/serve.go": "package cmd\n", "cmd/serve_test.go": indexing})
	x.Contains(said, "no search.Indexer is built")
}

// TestAnIndexerWithoutItsPartsOrThatDoesNotSpinIsSaid.
func TestAnIndexerWithoutItsPartsOrThatDoesNotSpinIsSaid(t *testing.T) {
	x := require.New(t)

	for _, field := range []string{"Queue", "Rows", "Engine", "Shape"} {
		lines := []string{}
		for _, l := range strings.Split(indexing, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), field+":") {
				lines = append(lines, l)
			}
		}
		x.Contains(indexed(t, true, map[string]string{"cmd/serve.go": strings.Join(lines, "\n")}),
			"cmd/serve.go:18 builds a search.Indexer with no "+field, field)
	}

	src := strings.Replace(indexing, "\t\ts.Spin = append(s.Spin, s.Index)\n", "", 1)
	said := indexed(t, true, map[string]string{"cmd/serve.go": src})
	x.Contains(said, "cmd/serve.go:18 builds a search.Indexer that is never handed to spin.Run")
	x.Contains(said, "s.Spin = append(s.Spin, s.Index)")
}

// TestAnIndexerWithNoShapeOrNoFreshIsSaid: an indexer that never makes its
// index by itself, and an app that indexes no call's writes before it
// answers.
func TestAnIndexerWithNoShapeOrNoFreshIsSaid(t *testing.T) {
	x := require.New(t)

	src := strings.Replace(indexing, "\t\t\tShape:  search.ShapeOf(pd.SearchNames),\n", "", 1)
	x.Contains(indexed(t, true, map[string]string{"cmd/serve.go": src}),
		"cmd/serve.go:18 builds a search.Indexer with no Shape, so it never makes the engine's index by itself")

	src = strings.Replace(indexing, "\t\ts.Fresh = &search.Fresh{Indexer: *s.Index}\n", "", 1)
	said := indexed(t, true, map[string]string{"cmd/serve.go": src})
	x.Contains(said, "cmd/serve.go:18 builds a search.Indexer and the app builds no search.Fresh")
	x.Contains(said, "WithUnary(s.Fresh.Unary())")
}

// TestAQueueNothingSaysRunsWithNoEngineIsSaid: an app that runs no
// search.Unkept, one with no Queue, and one never handed to spin.Run; and one
// bound to a name and handed over by it is well.
func TestAQueueNothingSaysRunsWithNoEngineIsSaid(t *testing.T) {
	x := require.New(t)
	unkept := "\t\ts.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(nil)})\n"
	x.Contains(indexing, unkept)

	said := indexed(t, true, map[string]string{"cmd/serve.go": strings.Replace(indexing, unkept, "", 1)})
	x.Contains(said, "proto/app/app.proto declares a search queue, and no search.Unkept is run for a deployment that names no engine")
	x.Contains(said, "s.Spin = append(s.Spin, search.Unkept{Queue: pd.SearchQueue(client), Log: log.From(ctx)})")

	said = indexed(t, true, map[string]string{"cmd/serve.go": strings.Replace(indexing, unkept, "\t\ts.Spin = append(s.Spin, search.Unkept{})\n", 1)})
	x.Contains(said, "cmd/serve.go:27 builds a search.Unkept with no Queue")

	said = indexed(t, true, map[string]string{"cmd/serve.go": strings.Replace(indexing, unkept, "\t\t_ = search.Unkept{Queue: pd.SearchQueue(nil)}\n", 1)})
	x.Contains(said, "cmd/serve.go:27 builds a search.Unkept that is never handed to spin.Run")

	named := strings.Replace(indexing, unkept, "\t\tu := search.Unkept{Queue: pd.SearchQueue(nil)}\n\t\ts.Spin = append(s.Spin, u)\n", 1)
	x.Empty(indexed(t, true, map[string]string{"cmd/serve.go": named}))
}
