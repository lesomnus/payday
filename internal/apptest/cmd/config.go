// Package cmd is the app's own wiring, and it is here to be counted.
//
// The checkpoint this was written for asks whether extracting the runtime
// actually made an app thinner, or whether it only moved code into
// configuration that the app then has to write out anyway. So this is the
// whole of what an app says to stand up a served, migrated, walled server, and
// it is deliberately not hidden behind a `payday.Serve(cfg)`: the stack, the
// order of the interceptors, and which server the wall is on are the decisions
// a reader of an app most needs to be able to see.
package cmd

import (
	"github.com/lesomnus/payday/config"
)

// Name is what this app is called, and it is the only place it is written.
// The environment prefix and the names of the configuration files are derived
// from it -- APPTEST_DB_DSN, apptest.yaml -- by the loader `cli` makes with it,
// so there is nothing to keep in step.
const Name = "apptest"

// Config is what this app is configured with.
//
// The framework cannot own this struct, since what an app is configured with is
// the app's. What it owns is the pieces: each of these is a payday type, and
// what is written here is only which of them this app has.
type Config struct {
	Server config.ServerConfig `yaml:"server"`
	Db     config.DbConfig     `yaml:"db"`
	Otel   config.OtelConfig   `yaml:"otel"`
	Watch  config.WatchConfig  `yaml:"watch"`
	Spin   config.SpinConfig   `yaml:"spin"`

	// How long the trail keeps a row, per kind of thing. Empty is forever,
	// which is what this app is: nothing here is regulated and a test that
	// swept its own trail would be a test fighting the harness.
	//
	// Here anyway, because a block payday ships and its own app does not
	// compose is one nobody has checked composes.
	Audit config.AuditConfig `yaml:"audit"`

	// Grants is the source of what each tenant is entitled to (payday#185):
	// a `payday.GrantService`, which a billing service serves. Empty is
	// none, which is this app -- nothing here is sold -- and its copy then
	// holds whatever was last applied to it, which is nothing.
	Grants GrantsConfig `yaml:"grants"`

	// Search is the engine that keeps this deployment's search index
	// (payday#379), named by an adapter this binary imports, and nothing is
	// none: `ResourceService.Search` then reads each type's List, the search
	// queue is written nothing, and no index is kept. A test names
	// `searchtest.Named`; the sandbox names none, and links no adapter that
	// it could.
	Search config.SearchConfig `yaml:"search"`

	// Assets is where the files rows refer to are kept (payday#410). Empty
	// is none, which is what a deployment of this app is until it names a
	// directory: nothing in its schema holds a file yet, and a test that is
	// about files names one of its own.
	Assets config.AssetsConfig `yaml:"assets"`
}

// GrantsConfig is where the source of grants is, and how it is reached.
type GrantsConfig struct {
	// Addr is its address, as gRPC dials one.
	Addr string `yaml:"addr"`

	// Tls is how the connection is secured: nothing written down is
	// plaintext, which `config.DialConfig` warns of.
	Tls config.DialConfig `yaml:"tls"`
}
