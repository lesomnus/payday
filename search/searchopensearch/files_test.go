package searchopensearch_test

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/search/searchopensearch"
)

// A deployment that keeps its secrets in files names them by `password_file`
// and `ca_file`: `${file:}` is not read inside `search.options`
// (config's TestAFileIsNotReadInsideAnEnginesOptions).

// node is a cluster's node that signs `app` in with `hunter2` alone, and its
// certificate as PEM.
func node(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "app" || pass != "hunter2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

func file(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

// TestAPasswordAndACAAreReadFromTheirFiles: what `password_file` and
// `ca_file` name signs in and verifies the node, through the options a
// deployment writes; a password's file is read without one trailing newline,
// "\n" or "\r\n", as the configuration reads a file into a `ref.String`, and
// nothing else is trimmed.
func TestAPasswordAndACAAreReadFromTheirFiles(t *testing.T) {
	x := require.New(t)
	srv, ca := node(t)
	open := func(password string) error {
		e, err := config.SearchConfig{Engine: searchopensearch.Name, Options: map[string]any{
			"addrs": []any{srv.URL}, "index": "app", "username": "app",
			"password_file": file(t, password), "ca_file": file(t, ca+"\n"),
		}}.Build(t.Context())
		if err == nil {
			e.(*searchopensearch.Engine).Close()
		}
		return err
	}
	x.NoError(open("hunter2"))
	x.NoError(open("hunter2\n"), "a newline echo left")
	x.NoError(open("hunter2\r\n"))
	x.ErrorContains(open("hunter2\n\n"), "401", "one newline, not every one")
	x.ErrorContains(open("hunter2 \n"), "401", "a space is the password's")
	x.ErrorContains(open(" hunter2"), "401")
}

// TestAFileThatCannotBeTheValueIsRefused: a file named beside the value it
// stands for, a file that is not there, is not a regular file, holds nothing
// or is over 1 MiB, and a CA file with no certificate, are each refused as the
// engine is built, naming the option and the path -- and never what a file
// holds.
func TestAFileThatCannotBeTheValueIsRefused(t *testing.T) {
	x := require.New(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	big := file(t, string(make([]byte, 1<<20+1)))
	notPEM := file(t, "hunter2\n")
	for _, c := range []struct {
		c    searchopensearch.Config
		says []string
	}{
		{searchopensearch.Config{Username: "app", Password: "hunter2", PasswordFile: notPEM}, []string{"password and password_file: both are said"}},
		{searchopensearch.Config{CA: "x", CAFile: notPEM}, []string{"ca and ca_file: both are said"}},
		{searchopensearch.Config{Username: "app", PasswordFile: missing}, []string{"password_file", missing}},
		{searchopensearch.Config{Username: "app", PasswordFile: dir}, []string{"password_file", dir, "is not a regular file"}},
		{searchopensearch.Config{Username: "app", PasswordFile: file(t, "")}, []string{"password_file", "holds nothing"}},
		{searchopensearch.Config{Username: "app", PasswordFile: file(t, "\n")}, []string{"password_file", "holds nothing"}},
		{searchopensearch.Config{Username: "app", PasswordFile: big}, []string{"password_file", big, "over the 1048576 bytes"}},
		{searchopensearch.Config{PasswordFile: notPEM}, []string{"password_file: is set and username is not"}},
		{searchopensearch.Config{CAFile: missing}, []string{"ca_file", missing}},
		{searchopensearch.Config{CAFile: notPEM}, []string{"ca_file: " + notPEM + " holds no PEM certificate"}},
	} {
		c.c.Addrs, c.c.Index = []string{"https://search-0:9200"}, "app"
		_, err := searchopensearch.New(c.c)
		x.Error(err, "%+v", c.c)
		for _, s := range c.says {
			x.ErrorContains(err, s, "%+v", c.c)
		}
		x.NotContains(err.Error(), "hunter2", "what a file holds is not repeated")
	}
}

// TestAPasswordFromAFileIsHeldToWhatAPasswordIs: one read from a file is sent
// over plain http to no host but this one's loopback, as one written out.
func TestAPasswordFromAFileIsHeldToWhatAPasswordIs(t *testing.T) {
	x := require.New(t)
	p := file(t, "hunter2\n")
	_, err := searchopensearch.New(searchopensearch.Config{Addrs: []string{"http://search-0:9200"}, Index: "app", Username: "app", PasswordFile: p})
	x.ErrorContains(err, "http://search-0:9200 is plain http, and the password would cross the network in the clear")
	x.NotContains(err.Error(), "hunter2")
	_, err = searchopensearch.New(searchopensearch.Config{Addrs: []string{"http://127.0.0.1:9200"}, Index: "app", Username: "app", PasswordFile: p})
	x.NoError(err)
}
