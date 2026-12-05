package cli

import (
	"context"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/payday/search"

	"github.com/lesomnus/payday/internal/apptest/cmd"
)

// NewCmdSearch is `<app> search`: what an operator does with the deployment's
// search engine (payday#379) -- make its index again, say how it stands, and
// remove every index the deployment made in it.
//
// The commands are the app's, as `serve` is, and payday's are the functions
// they call: `search.Indexer`'s Reindex, Status and RemoveIndexes. Each builds
// the server from the deployment's configuration, as `serve` does, and takes
// the indexer from it -- so the engine it reaches, the lease a reindex takes
// turns on, and the shape it makes an index for are the ones the serving
// processes have, and not a second answer to any of them.
func NewCmdSearch(c *cmd.Config) *xli.Command {
	return &xli.Command{
		Name:  "search",
		Brief: "the search engine's index: make it again, say how it stands, remove it",

		Commands: []*xli.Command{
			{
				Name:  "reindex",
				Brief: "make the index again from the rows, and swap it in",
				Synop: "A new index is filled from every row beside the one that answers, which " +
					"goes on answering until the new one is swapped in. It waits for a reindex " +
					"already running -- the loop's own, as a server starts -- under the deployment's lease.",
				Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
					return indexed(ctx, c, func(ctx context.Context, x search.Indexer) error {
						r, err := x.Reindex(ctx)
						if err != nil {
							return err
						}
						cmd.Printf("swapped in an index of shape %s, in %s\n", r.Shape, r.Took.Round(time.Millisecond))
						w := tabwriter.NewWriter(cmd, 0, 4, 2, ' ', 0)
						fmt.Fprintln(w, "TYPE\tDOCUMENTS")
						for _, typ := range x.Rows.Types() {
							fmt.Fprintf(w, "%s\t%d\n", typ, r.Docs[typ])
						}
						return w.Flush()
					})
				}),
			},
			{
				Name:  "status",
				Brief: "each type's rows and documents, the shapes, the queue, and a reindex running",
				Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
					return indexed(ctx, c, func(ctx context.Context, x search.Indexer) error {
						s, err := x.Status(ctx)
						if err != nil {
							return err
						}
						printStatus(cmd, s, time.Now())
						return nil
					})
				}),
			},
			{
				Name:  "remove",
				Brief: "remove every index this deployment made in its engine",
				Synop: "For taking search out of a deployment: name no engine after. A server " +
					"still running with the engine named makes an index again as its loop next starts.",
				Flags: flg.Flags{
					&flg.Switch{Name: "yes", Brief: "yes, remove them"},
				},
				Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
					if yes, _ := flg.Find[bool](cmd, "yes"); !yes {
						return errors.New("search remove removes every index this deployment made, and a search " +
							"is Unavailable until one is made again: say --yes")
					}
					return indexed(ctx, c, func(ctx context.Context, x search.Indexer) error {
						if err := x.RemoveIndexes(ctx); err != nil {
							return err
						}
						cmd.Println("removed every index this deployment made")
						return nil
					})
				}),
			},
		},

		Handler: xli.RequireSubcommand(),
	}
}

// indexed calls `f` with the indexer of the server the configuration builds,
// and refuses a deployment that names no engine.
func indexed(ctx context.Context, c *cmd.Config, f func(ctx context.Context, x search.Indexer) error) error {
	ctx, done, err := Telemetry(ctx, c)
	if err != nil {
		return err
	}
	defer done()

	s, err := cmd.Build(ctx, *c)
	if err != nil {
		return err
	}
	defer s.Close()
	if s.Index == nil {
		return errors.New("search.engine: this deployment names no search engine, and keeps no index")
	}

	return f(ctx, *s.Index)
}

// printStatus writes `s` as an operator reads it, saying what the engine could
// not.
func printStatus(cmd *xli.Command, s search.Status, now time.Time) {
	switch {
	case !s.Known:
		cmd.Printf("index: the engine cannot say what it was made for\n")
	case !s.Index.Exists:
		cmd.Printf("index: none -- a search is Unavailable until one is made\n")
	case s.Index.Shape == s.Shape:
		cmd.Printf("index: shape %s, this build's\n", s.Index.Shape)
	default:
		cmd.Printf("index: shape %s; this build's is %s, and its loop makes it again as it starts\n", s.Index.Shape, s.Shape)
	}
	if s.Reindexing() {
		cmd.Printf("reindex: another index is beside it, being filled or left by one that stopped\n")
	}
	cmd.Printf("queue: %d lines due, the oldest %s old; %d removals waiting for their second write, or held seconds after a pass the engine took nothing of\n",
		s.Behind.Due, s.Behind.Age(now).Round(time.Second), s.Behind.Waiting)
	if s.Behind.WaitingOnFill > 0 {
		cmd.Printf("waiting on a fill: %d removals whose second write waits for the index beside this one to be swapped in or removed -- "+
			"if no reindex is running, one stopped part way, and `search reindex` removes what it left\n", s.Behind.WaitingOnFill)
	}
	if s.Behind.PutOff > 0 {
		cmd.Printf("put off: %d lines that failed, or this build does not do, the oldest %s old, put off %d times at the most -- the loop's log says which\n",
			s.Behind.PutOff, s.Behind.PutOffAge(now).Round(time.Second), s.Behind.PutOffMost)
	}
	if !s.Behind.Unkept.IsZero() {
		cmd.Printf("no engine: a server with no search engine named last said it runs %s ago; the index is made again once none has for a few minutes\n",
			age(s.Behind.Unkept, now).Round(time.Second))
	}

	w := tabwriter.NewWriter(cmd, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "TYPE\tROWS\tDOCUMENTS")
	for _, v := range s.Types {
		docs := "?"
		if v.Counted {
			docs = fmt.Sprint(v.Docs)
		}
		fmt.Fprintf(w, "%s\t%d\t%s\n", v.Type, v.Rows, docs)
	}
	w.Flush()
	if len(s.Types) > 0 && !s.Types[0].Counted {
		cmd.Println("documents: the engine cannot say, or has no index")
	}
}

func age(t, now time.Time) time.Duration { return max(now.Sub(t), 0) }
