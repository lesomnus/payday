// Package opensearchtest is a cluster for a test to search on: the one
// PDTEST_OPENSEARCH names, as PDTEST_POSTGRES names a database, or the test
// skipped when it names none.
//
//	PDTEST_OPENSEARCH=http://127.0.0.1:9200
//	PDTEST_OPENSEARCH=https://app:secret@127.0.0.1:9200 PDTEST_OPENSEARCH_CA=root-ca.pem
//
// `scripts/with-opensearch.sh` starts one -- the image a deployment runs
// (`deploy/opensearch`), with nori, its security plugin on and the account
// narrowed to the prefix PDTEST_OPENSEARCH_PREFIX names -- and sets the three.
// Each test gets index names of its own under that prefix, whose indexes are
// removed when it ends.
package opensearchtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/lesomnus/payday/search/searchopensearch"
)

// Prefix is what every index a test makes begins with, unless
// PDTEST_OPENSEARCH_PREFIX says otherwise: what the account the script makes
// is narrowed to.
const Prefix = "pdtest"

// Config is the configuration of that cluster for one test: who it signs in
// as, the CA, and a prefix of the test's own -- `<prefix>-<8 hex digits>` --
// whose indexes are removed when it ends. Called twice, it is two deployments
// on one cluster.
func Config(tb testing.TB) searchopensearch.Config {
	tb.Helper()
	v := os.Getenv("PDTEST_OPENSEARCH")
	if v == "" {
		tb.Skip("PDTEST_OPENSEARCH names no cluster to search on; scripts/with-opensearch.sh starts one")
	}
	u, err := url.Parse(v)
	if err != nil {
		tb.Fatalf("PDTEST_OPENSEARCH: %v", err)
	}

	prefix := os.Getenv("PDTEST_OPENSEARCH_PREFIX")
	if prefix == "" {
		prefix = Prefix
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	c := searchopensearch.Config{Index: prefix + "-" + hex.EncodeToString(b)}
	if p := os.Getenv("PDTEST_OPENSEARCH_CA"); p != "" {
		ca, err := os.ReadFile(p)
		if err != nil {
			tb.Fatalf("PDTEST_OPENSEARCH_CA: %v", err)
		}
		c.CA = string(ca)
	}
	if u.User != nil {
		c.Username = u.User.Username()
		c.Password, _ = u.User.Password()
		u.User = nil
	}
	c.Addrs = []string{u.String()}

	tb.Cleanup(func() {
		e, err := searchopensearch.New(c)
		if err != nil {
			tb.Errorf("opensearch: %v", err)
			return
		}
		defer e.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := e.RemoveIndexes(ctx); err != nil {
			tb.Errorf("opensearch: remove the test's indexes: %v", err)
		}
	})
	return c
}

// Engine is an engine on that cluster, under a prefix of the test's own.
func Engine(tb testing.TB) *searchopensearch.Engine {
	tb.Helper()
	return New(tb, Config(tb))
}

// New is the engine `c` describes, closed when the test ends.
func New(tb testing.TB, c searchopensearch.Config) *searchopensearch.Engine {
	tb.Helper()
	e, err := searchopensearch.New(c)
	if err != nil {
		tb.Fatalf("opensearch: %v", err)
	}
	tb.Cleanup(e.Close)
	return e
}
