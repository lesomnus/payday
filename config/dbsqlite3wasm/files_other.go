//go:build !(js && wasm)

package dbsqlite3wasm

import (
	"context"
	"fmt"

	"github.com/lesomnus/flob"
)

// SandboxFiles is where a sandbox keeps the files its rows refer to: in memory
// for an empty dir. A kept one is in the browser's private file system, which
// only a program built for js/wasm reaches, so off it any other dir is an
// error that says so -- as the driver this package registers is, off it.
func SandboxFiles(ctx context.Context, dir string) (flob.Stores, error) {
	if dir == "" {
		return flob.NewMemStores(), nil
	}

	return nil, fmt.Errorf("%s=%q: a sandbox's files are kept in the browser's private file system, which a program built for js/wasm reaches and this one cannot", SandboxDir, dir)
}
