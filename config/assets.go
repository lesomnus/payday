package config

import (
	"fmt"
	"time"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/asset"
)

// AssetsConfig is where the files rows refer to are kept, and how much of one
// is taken (payday#410). See the `asset` package, and the guide,
// `docs/guide/files.md`.
//
//	assets:
//	  dir: /var/lib/app/assets
//	  path: /assets/                # where they are served, on server.http
//	  max_upload_size: 67108864     # 64 MiB
//	  max_embedded_size: 65536      # 64 KiB
//	  hold: 24h                     # how long an upload waits for a row
//	  every: 1h                     # how often what waited too long is erased
//
// # Nothing named is no files
//
// An empty `dir` is a deployment that keeps none, and that is the default
// because it is the only one that does not decide where somebody's files go
// on disk. Nothing is served at `path`, and a claim has nowhere to look.
//
// It is a flob store on the disk, a namespace per tenant and another for what
// was uploaded for it and not yet claimed. Files anywhere else flob reaches --
// S3 among them, or memory, for a page that is the whole server -- are handed
// in by the app, with the rest of this block as it was written:
// [AssetsConfig.On]. There is no `memory` to write here: a store in memory is
// one whose files are gone when the process is, and a deployment that wrote
// it by mistake would find out from the first restart.
type AssetsConfig struct {
	// Dir is the directory the files are kept in. Empty keeps none.
	Dir string `yaml:"dir"`

	// Path is where the files are served on the second listener
	// (`server.http`), and so the start of the URL of each: a path that
	// begins and ends with `/`. Empty is [asset.DefaultPath], `/assets/`.
	Path string `yaml:"path"`

	// MaxUploadSize is the most one upload may be, in bytes. Zero is
	// [asset.DefaultUploadLimit], 64 MiB.
	MaxUploadSize int64 `yaml:"max_upload_size"`

	// MaxEmbeddedSize is the most a file sent inside a call, as `embedded`,
	// may be, in bytes. Zero is [asset.DefaultEmbeddedLimit], 64 KiB.
	//
	// Small on purpose, and to be kept so: a large one is files uploaded
	// through an RPC again, held whole in memory and a third larger as a
	// page's JSON, which is the door the upload exists to close.
	MaxEmbeddedSize int64 `yaml:"max_embedded_size"`

	// Hold is how long an upload waits to be claimed by a row before it is
	// erased, counted from the last time it was uploaded. Zero is
	// [asset.DefaultHold], a day.
	Hold time.Duration `yaml:"hold"`

	// Every is how often what has waited longer than Hold is erased. Zero is
	// [asset.DefaultEvery], an hour.
	Every time.Duration `yaml:"every"`
}

// Store is the store this block names, in `dir`, and nil for none.
//
// Read where the process comes up, as every block is, so that a path that is
// not one or a size below zero stops it there rather than at the first
// upload.
func (c AssetsConfig) Store() (*asset.Store, error) {
	if c.Dir == "" {
		if err := c.check(); err != nil {
			return nil, err
		}

		return nil, nil
	}

	return c.On(flob.NewOsStores(c.Dir))
}

// On is a store on `stores` with what the rest of this block says, and
// whatever `dir` says: what an app hands its files to when they are not on a
// disk -- a bucket, or memory, for a page that is the whole server.
func (c AssetsConfig) On(stores flob.Stores) (*asset.Store, error) {
	if err := c.check(); err != nil {
		return nil, err
	}

	s, err := asset.New(stores, asset.Options{
		Path:          c.Path,
		UploadLimit:   c.MaxUploadSize,
		EmbeddedLimit: c.MaxEmbeddedSize,
		Hold:          c.Hold,
	})
	if err != nil {
		return nil, fmt.Errorf("assets: %w", err)
	}

	return s, nil
}

// check refuses what is below zero, which [asset.New] would read as its
// default: a deployment that wrote `-1` meant something, and it was not 64
// MiB.
func (c AssetsConfig) check() error {
	switch {
	case c.MaxUploadSize < 0:
		return fmt.Errorf("assets.max_upload_size: %d is less than nothing; zero is the default, %d", c.MaxUploadSize, asset.DefaultUploadLimit)
	case c.MaxEmbeddedSize < 0:
		return fmt.Errorf("assets.max_embedded_size: %d is less than nothing; zero is the default, %d", c.MaxEmbeddedSize, asset.DefaultEmbeddedLimit)
	case c.Hold < 0:
		return fmt.Errorf("assets.hold: %s is less than nothing; zero is the default, %s", c.Hold, asset.DefaultHold)
	case c.Every < 0:
		return fmt.Errorf("assets.every: %s is less than nothing; zero is the default, %s", c.Every, asset.DefaultEvery)
	}

	return nil
}
