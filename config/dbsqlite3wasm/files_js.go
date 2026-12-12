//go:build js && wasm

package dbsqlite3wasm

import (
	"context"
	"fmt"

	"github.com/lesomnus/flob"
)

// SandboxFiles is where a sandbox keeps the files its rows refer to, for the
// [SandboxDir] the page started it with: in memory for an empty one, beside a
// database in memory; and otherwise flob's store in the origin's private file
// system, under [SandboxFilesDir] in the generation's directory, beside the
// database [SandboxDsn] names there.
//
// The store is one opener's at a time, across every worker and tab of the
// origin, and the opener before this one is usually a worker the page has
// just terminated -- the last leader's, closed with its tab -- whose hold the
// browser lets go of a moment later. So a directory another opener holds is
// tried again for up to two seconds before it is an error; what holds it
// after that is a server still running, and the error says so. A page
// sees the error as it sees the database's: the program exits before it
// serves, and the start fails with it.
//
// Called from the program's main goroutine, as it starts: the store awaits
// the browser's promises on a channel, which it cannot do from inside a
// callback JS is running. Every call it serves runs on a goroutine of its
// own, and so does the bridge the page's files travel.
//
// There is nothing to close it with, because the program has no way to stop
// but to be terminated, and the hold goes with the worker.
func SandboxFiles(ctx context.Context, dir string) (flob.Stores, error) {
	if dir == "" {
		return flob.NewMemStores(), nil
	}

	at := sandboxFiles(dir)
	s, err := take(ctx, "sandbox files", flob.ErrOpfsInUse, takeFirst, takeMost, takeWithin, func(ctx context.Context) (*flob.OpfsStores, error) {
		return flob.NewOpfsStores(ctx, at)
	})
	if err != nil {
		return nil, fmt.Errorf("%s=%q: the files at %s: %w", SandboxDir, dir, at, err)
	}

	return s, nil
}
