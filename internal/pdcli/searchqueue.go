package pdcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bufbuild/protocompile/ast"
	"github.com/bufbuild/protocompile/parser"
	"github.com/bufbuild/protocompile/reporter"

	"github.com/lesomnus/payday/internal/pdgen"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/schema"
)

// SearchQueue is what an app declared of its search queue (payday#379): that
// payday's `SearchStale` is among its entities, and the domain it takes.
//
//	option (payday.app) = {search: {queue: 44}};
//
// Read off the schema before anything is compiled, for the reason [Past] is:
// it decides what `pd gen` writes for buf to compile.
type SearchQueue struct {
	Domain uint32

	// At is the file that declared it, as a person would type it.
	At string
}

// searchFiles is the queue as it ships: one file, one table.
var searchFiles = []pastFile{
	{"searchstale.proto", "SearchStale", pdpb.Own_OWN_SEARCH_STALE},
}

// searchNames are the names the queue's file declares at its top, which land
// in the app's Go package beside its own: the row, the enum of its kind, and
// the service its contract is generated as.
var searchNames = []string{"SearchStale", "SearchStaleKind", "SearchStaleService"}

// SearchDir is where payday's search queue is, beside [SchemaDir], in the
// same module.
func SearchDir() (string, error) {
	d, err := SchemaDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(filepath.Dir(d), schema.DirSearch), nil
}

// readSearchQueue is what this app's own files declare of the queue, and nil
// when none does. Held to the rule `pdgen.Read` holds the compiled schema to,
// `pdgen.CheckSearchQueue`, with what the same layout declares of the past,
// the notifications, payday's two numbered entities and the entitlements --
// read first -- since it may take none of their numbers.
func readSearchQueue(l Layout) (*SearchQueue, error) {
	held := pdpb.App_builder{}
	if l.Past != nil {
		held.Past = pdpb.Past_builder{Event: l.Past.Event, Fact: l.Past.Fact}.Build()
	}
	held.Notify = l.Notify.proto()
	if l.Domains != nil {
		held.Domains = pdpb.Domains_builder{Archived: l.Domains.Archived, Access: l.Domains.Access}.Build()
	}
	if l.Entitlements != nil {
		held.Entitlements = pdpb.Entitlements_builder{Domain: l.Entitlements.Domain}.Build()
	}
	app := held.Build()

	var v *SearchQueue
	err := l.eachOwn(func(p string, b []byte) error {
		if !protoAppAt.Match(b) {
			return nil
		}

		a, err := appOf(l.rel(p), b)
		if err != nil {
			return err
		}
		if !a.HasSearch() {
			return nil
		}
		if v != nil {
			return fmt.Errorf(
				"%s and %s both declare a search queue; it is said once, in the file that says the package is the app's",
				v.At, l.rel(p))
		}

		q := a.GetSearch()
		if err := pdgen.CheckSearchQueue(q, app); err != nil {
			return fmt.Errorf("%s: %w", l.rel(p), err)
		}

		v = &SearchQueue{Domain: q.GetQueue(), At: l.rel(p)}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return v, nil
}

// searchQueue copies payday's `SearchStale` into an app that declares a
// search queue, numbered with the domain it declared, and takes it out of one
// that does not -- every run, as the past's two are; see [Gen.past].
func (g Gen) searchQueue(ctx context.Context, dst string) error {
	if g.Layout.SearchQueue == nil {
		for _, v := range searchFiles {
			if err := os.Remove(filepath.Join(dst, v.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}

		return nil
	}

	src, err := SearchDir()
	if err != nil {
		return err
	}

	for _, v := range searchFiles {
		n := g.Layout.SearchQueue.Domain
		g.say("  search queue: %s, domain %d", v.Message, n)

		if err := g.copyEntity(ctx, filepath.Join(src, v.Name), dst, func(b []byte) ([]byte, error) {
			return numbered(b, 0, n)
		}); err != nil {
			return err
		}
	}

	return nil
}

// checkSearchNames refuses an app whose own schema holds what the queue would
// be written over, before buf is run on it, as [checkEntitleNames] does for
// the copy of entitlements: a file called `searchstale.proto`, and a message,
// an enum or a service of a name the queue's file declares. Only of an app
// that declares a queue: one that does not has none, and a `SearchStale` of
// its own is its own business.
func checkSearchNames(l Layout) error {
	if l.SearchQueue == nil {
		return nil
	}

	return l.eachOwn(func(p string, b []byte) error {
		base := filepath.Base(p)
		if slices.ContainsFunc(searchFiles, func(v pastFile) bool { return v.Name == base }) {
			return fmt.Errorf(
				"%s is called what payday's search queue is, and %s declares a search queue: both would "+
					"be written as %s, since a file of generated Go is named after the .proto and every file of "+
					"an app lands in one Go package.\n\n"+
					"Call it something else -- the messages in it keep their names",
				l.rel(p), l.SearchQueue.At, strings.TrimSuffix(base, ".proto")+".pb.go")
		}

		// A file that does not parse is buf's to say, with a line and a column.
		f, err := parser.Parse(p, bytes.NewReader(b), reporter.NewHandler(nil))
		if err != nil {
			return nil
		}
		for _, d := range f.Decls {
			var name string
			switch d := d.(type) {
			case *ast.MessageNode:
				name = string(d.Name.AsIdentifier())
			case *ast.EnumNode:
				name = string(d.Name.AsIdentifier())
			case *ast.ServiceNode:
				name = string(d.Name.AsIdentifier())
			}
			if !slices.Contains(searchNames, name) {
				continue
			}

			return fmt.Errorf(
				"%s declares %s, and %s declares a search queue, which writes payday's %s into this app beside it: "+
					"two of one name in one Go package.\n\n"+
					"Take this one out; what the queue should hold beside payday's fields is an overlay at %s",
				l.rel(p), name, l.SearchQueue.At, name,
				filepath.ToSlash(filepath.Join(DirExt, "payday", "searchstale.ext.proto")))
		}

		return nil
	})
}
