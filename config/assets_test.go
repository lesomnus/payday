package config_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pdid"
)

// TestNoDirectoryIsNoFiles: nothing named is no store and no error, and what
// the rest of the block says is still read.
func TestNoDirectoryIsNoFiles(t *testing.T) {
	s, err := config.AssetsConfig{}.Store()
	require.NoError(t, err)
	require.Nil(t, s)

	_, err = config.AssetsConfig{Hold: -time.Hour}.Store()
	require.ErrorContains(t, err, "assets.hold")
}

func TestAssetsAreADirectory(t *testing.T) {
	x := require.New(t)

	s, err := config.AssetsConfig{Dir: t.TempDir(), Path: "/files/", MaxUploadSize: 4}.Store()
	x.NoError(err)
	x.Equal("/files/", s.Path())
	x.EqualValues(4, s.UploadLimit())

	tenant := pdid.New(pdid.Domain(1))
	a, created, err := s.Upload(t.Context(), tenant, bytes.NewReader([]byte("four")))
	x.NoError(err)
	x.True(created)
	x.Equal(string(flob.DigestFromBytes([]byte("four"))), a.GetRef().GetDigest())

	s, err = config.AssetsConfig{Dir: t.TempDir()}.Store()
	x.NoError(err)
	x.Equal("/assets/", s.Path())
	x.EqualValues(64<<20, s.UploadLimit())
}

// TestAssetsElsewhereAreHandedIn: the block's limits on a store the app
// names, which is how a page keeps its files in memory with nothing written
// in a file that could do the same to a deployment.
func TestAssetsElsewhereAreHandedIn(t *testing.T) {
	s, err := config.AssetsConfig{MaxUploadSize: 2}.On(flob.NewMemStores())
	require.NoError(t, err)
	require.EqualValues(t, 2, s.UploadLimit())
}

func TestAssetsRefuseWhatIsNotAnswer(t *testing.T) {
	for name, c := range map[string]config.AssetsConfig{
		"assets.max_upload_size":   {MaxUploadSize: -1},
		"assets.max_embedded_size": {MaxEmbeddedSize: -1},
		"assets.hold":              {Hold: -1},
		"assets.every":             {Every: -1},
		"assets: asset: path":      {Path: "assets"},
	} {
		c.Dir = t.TempDir()
		_, err := c.Store()
		require.ErrorContains(t, err, name)
	}
}
