// Package s3test is the S3 services payday's tests keep files on: the real one
// PDTEST_S3 names, and one that answers what a test says.
package s3test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/stretchr/testify/require"
)

// Config is a pool on the S3 service PDTEST_S3 names --
// `http://<access key>:<secret>@host:port/<bucket>`, path-style, as the
// Versity S3 Gateway is -- under a prefix of its own. The test is skipped
// where nothing is named.
func Config(t *testing.T) flob.S3Config {
	t.Helper()
	v := os.Getenv("PDTEST_S3")
	if v == "" {
		t.Skip("PDTEST_S3 names no S3 service")
	}
	u, err := url.Parse(v)
	require.NoError(t, err)
	secret, _ := u.User.Password()
	bucket := strings.Trim(u.Path, "/")
	require.NotEmpty(t, bucket, "PDTEST_S3 names no bucket")

	return flob.S3Config{
		Endpoint:     u.Scheme + "://" + u.Host,
		Bucket:       bucket,
		Prefix:       fmt.Sprintf("pdtest-%d/", time.Now().UnixNano()),
		Credentials:  flob.Credentials{AccessKeyID: u.User.Username(), SecretAccessKey: secret},
		UsePathStyle: true,
	}
}

// Stores is the stores of [Config].
func Stores(t *testing.T) *flob.S3Stores {
	t.Helper()
	stores, err := flob.NewS3Stores(Config(t))
	require.NoError(t, err)

	return stores
}

// Refusing is stores on a service that holds nothing and answers every write
// with `status`, in the words S3 answers in: a request identifier that is
// another each time. A 403 is a credential without the right the store needs,
// and a 500 a service that gives no answer.
func Refusing(t *testing.T, status int) *flob.S3Stores {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<Error><Code>Refused</Code><RequestId>%d</RequestId></Error>", n.Add(1))
	}))
	t.Cleanup(srv.Close)

	stores, err := flob.NewS3Stores(flob.S3Config{
		Endpoint:     srv.URL,
		Bucket:       "files",
		Credentials:  flob.Credentials{AccessKeyID: "id", SecretAccessKey: "secret"},
		UsePathStyle: true,
	})
	require.NoError(t, err)

	return stores
}
