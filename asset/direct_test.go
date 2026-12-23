package asset

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/internal/s3test"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
)

// A store that can sign an upload and does not: refused, or taken by this
// server where the deployment says so, and said on the log either way.

// logging is a context whose log is written to the buffer.
func logging(t *testing.T) (context.Context, *bytes.Buffer) {
	b := &bytes.Buffer{}
	return log.Into(t.Context(), slog.New(slog.NewTextHandler(b, nil))), b
}

// askThrough is an ask for `content` of `tenant` through the handler, whose
// log is `ctx`'s.
func askThrough(t *testing.T, ctx context.Context, s *Store, tenant pdid.Id, content string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	NewHandler(ctx, s, as(tenant, tenant)).Mount(mux)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.Path(), strings.NewReader(askBody([]byte(content))))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	return w
}

// TestAnUploadABucketWillNotSignIsRefused: a bucket that refuses what it is
// asked before anything is signed refuses the ask, for a reason a client can
// tell from every other, and the client is not sent to this server instead.
// The bucket's words are on the log and not in the answer.
func TestAnUploadABucketWillNotSignIsRefused(t *testing.T) {
	x := require.New(t)
	ctx, logged := logging(t)
	s := newStore(t, s3test.Refusing(t, http.StatusForbidden), Options{})
	tenant := newTenant()

	_, err := s.ask(ctx, tenant, flob.DigestFromBytes([]byte("a file")), 6)
	x.Equal(codes.FailedPrecondition, status.Code(err), err)
	x.Equal(pderr.NoDirectUpload, pderr.ReasonOf(err))
	_, waits := pderr.RetryAfter(err)
	x.False(waits, "waiting is not the answer")

	w := askThrough(t, ctx, s, tenant, "a file")
	x.Equal(http.StatusBadRequest, w.Code, w.Body.String())
	x.NotContains(w.Body.String(), `"upload"`)
	x.NotContains(w.Body.String(), "403")
	x.NotContains(w.Body.String(), "probe")

	x.Contains(logged.String(), "level=ERROR")
	x.Contains(logged.String(), "every upload is refused")
	x.Contains(logged.String(), "403 Forbidden")
}

// TestAnUploadABucketGaveNoAnswerForIsWaitedFor: a bucket that is away is an
// ask to make again, and the next one once it is back is signed. So is one
// that says the file is held and then holds none.
func TestAnUploadABucketGaveNoAnswerForIsWaitedFor(t *testing.T) {
	x := require.New(t)
	ctx, logged := logging(t)
	stores := newBucketStores(t)
	s := newStore(t, stores, Options{})
	tenant := newTenant()
	d := flob.DigestFromBytes([]byte("a file"))

	for _, away := range []*bool{&stores.fail, &stores.held} {
		*away = true
		_, err := s.ask(ctx, tenant, d, 6)
		x.Equal(codes.Unavailable, status.Code(err), err)
		wait, ok := pderr.RetryAfter(err)
		x.True(ok)
		x.Equal(retryUnanswered, wait)
		x.NotContains(err.Error(), "away")

		w := askThrough(t, ctx, s, tenant, "a file")
		x.Equal(http.StatusServiceUnavailable, w.Code, w.Body.String())
		*away = false
	}
	x.Contains(logged.String(), "level=WARN")
	x.Contains(logged.String(), "the bucket is away")

	tk, err := s.ask(ctx, tenant, d, 6)
	x.NoError(err)
	x.Equal(http.MethodPut, tk.method)

	// And the real store's: a 500 is no answer.
	s = newStore(t, s3test.Refusing(t, http.StatusInternalServerError), Options{})
	_, err = s.ask(ctx, tenant, d, 6)
	x.Equal(codes.Unavailable, status.Code(err), err)
}

// TestADeploymentMayTakeTheUploadsItself: with UploadThroughServer, both are
// sent to this server's own path, and the bytes are kept; a bucket that signs
// is sent them all the same.
func TestADeploymentMayTakeTheUploadsItself(t *testing.T) {
	x := require.New(t)
	ctx, logged := logging(t)
	stores := newBucketStores(t)
	s := newStore(t, stores, Options{UploadThroughServer: true})
	tenant := newTenant()
	d := flob.DigestFromBytes([]byte("a file"))

	for _, not := range []*bool{&stores.fail, &stores.unavailable} {
		*not = true
		tk, err := s.ask(ctx, tenant, d, 6)
		x.NoError(err)
		x.Equal(http.MethodPost, tk.method)
		x.Equal("/assets/"+tenant.String(), tk.url)
		*not = false
	}
	x.Equal(2, strings.Count(logged.String(), "uploads go through this server"), logged.String())
	x.NotContains(logged.String(), "level=ERROR")

	tk, err := s.ask(ctx, tenant, d, 6)
	x.NoError(err)
	x.Equal(http.MethodPut, tk.method)
}

// TestAFileLargerThanABucketTakesIsTooLarge: whoever would carry it.
func TestAFileLargerThanABucketTakesIsTooLarge(t *testing.T) {
	for _, through := range []bool{false, true} {
		x := require.New(t)
		ctx, logged := logging(t)
		s := newStore(t, newBucketStores(t), Options{UploadLimit: 1 << 40, UploadThroughServer: through})

		_, err := s.ask(ctx, newTenant(), flob.DigestFromBytes([]byte("huge")), 5<<30+1)
		x.ErrorIs(err, ErrTooLarge)
		x.Equal(pderr.TooLarge, pderr.ReasonOf(err))
		x.NotContains(status.Convert(err).Message(), " 0 bytes")
		x.Empty(logged.String(), "the file's fault, not the store's")
	}
}

// TestCheckAsksABucketWhetherItSigns: one that will not is refused as the
// process starts, naming what it said and the key that serves over it, or
// logged with that key set; one that gave no answer is logged and served.
func TestCheckAsksABucketWhetherItSigns(t *testing.T) {
	x := require.New(t)

	ctx, logged := logging(t)
	err := newStore(t, s3test.Refusing(t, http.StatusForbidden), Options{}).Check(ctx)
	x.ErrorIs(err, flob.ErrPresignUnavailable)
	x.ErrorContains(err, "403 Forbidden")
	x.ErrorContains(err, "assets.upload_through_server: true")
	x.Empty(logged.String(), "the error says it")

	x.NoError(newStore(t, s3test.Refusing(t, http.StatusForbidden), Options{UploadThroughServer: true}).Check(ctx))
	x.Contains(logged.String(), "level=WARN")
	x.Contains(logged.String(), "403 Forbidden")

	ctx, logged = logging(t)
	x.NoError(newStore(t, s3test.Refusing(t, http.StatusServiceUnavailable), Options{}).Check(ctx))
	x.Contains(logged.String(), "asks are refused until it does")

	ctx, logged = logging(t)
	eachStores(t, func(t *testing.T, stores flob.Stores) {
		require.NoError(t, newStore(t, stores, Options{}).Check(ctx))
	})
	x.Empty(logged.String(), "a store that cannot sign has nothing to say")
}

// TestCheckOnS3: a bucket that signs starts.
func TestCheckOnS3(t *testing.T) {
	stores, sent := s3Stores(t)
	require.NoError(t, newStore(t, stores, Options{}).Check(t.Context()))
	require.Contains(t, sent.take(), "PUT probe")
}

// TestACauseIsSaidOnce: once for a cause, not for a request, though the
// bucket's own words are others each time; again for another cause, and once
// an hour while it lasts.
func TestACauseIsSaidOnce(t *testing.T) {
	x := require.New(t)
	ctx, logged := logging(t)
	s := newStore(t, s3test.Refusing(t, http.StatusForbidden), Options{UploadThroughServer: true})

	for range 3 {
		// Each asks the bucket anew.
		x.NoError(s.Check(ctx))
		x.Equal(http.StatusOK, askThrough(t, ctx, s, newTenant(), "a file").Code)
	}
	x.Equal(1, strings.Count(logged.String(), "\n"), logged.String())

	x.True(s.unsigned.first("another", time.Now()))
	x.False(s.unsigned.first("another", time.Now()))
	x.True(s.unsigned.first("another", time.Now().Add(sayAgain)))
}
