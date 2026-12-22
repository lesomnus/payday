package web_test

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/webcall"
)

// refusing is an entrance whose server refuses every call with what `why` is.
func refusing(t *testing.T, why *error) *entrance {
	t.Helper()

	return enterWith(t, false, config.ServerConfig{},
		grpc.ChainUnaryInterceptor(func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
			return nil, *why
		}),
		grpc.ChainStreamInterceptor(func(any, grpc.ServerStream, *grpc.StreamServerInfo, grpc.StreamHandler) error {
			return *why
		}))
}

// routed is `err` as a route of an app's own answers it.
func routed(t *testing.T, err error) refusal {
	t.Helper()

	w := httptest.NewRecorder()
	webcall.Refuse(t.Context(), w, "/payday.webtest.Samples/Echo", err)

	return told(t, w.Code, w.Body.Bytes())
}

// TestACodeIsTheStatusTheGuideSays: the table in docs/guide/errors.md is what
// a proxy, a log and a page that is not a Connect client go by, and it is held
// by two halves that know nothing of each other -- connect-go for a call, and
// [webcall.HTTPStatus] for a route. Every code goes through both.
func TestACodeIsTheStatusTheGuideSays(t *testing.T) {
	want := documented(t)

	var why error
	e := refusing(t, &why)
	seen := map[string]int{}
	for c := codes.Canceled; c <= codes.Unauthenticated; c++ {
		t.Run(c.String(), func(t *testing.T) {
			x := require.New(t)
			name := connect.Code(c).String()
			x.Contains(want, name, "the guide does not say")

			why = status.Error(c, "no")
			res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
			body, err := io.ReadAll(res.Body)
			x.NoError(err)

			is := refusal{status: want[name], code: name, message: "no"}
			x.Equal(is, told(t, res.StatusCode, body), "a call")
			x.Equal(is, routed(t, why), "a route")
			seen[name] = want[name]
		})
	}
	require.True(t, maps.Equal(want, seen), "the guide says %v, and the codes are %v", want, seen)
}

// documented is the table of codes and statuses in docs/guide/errors.md.
func documented(t *testing.T) map[string]int {
	t.Helper()
	x := require.New(t)

	b, err := os.ReadFile("../docs/guide/errors.md")
	x.NoError(err)
	_, s, ok := strings.Cut(string(b), "| code | status |\n| --- | --- |\n")
	x.True(ok, "the table is not there")

	row := regexp.MustCompile("^\\| (`.*`) \\| (\\d+) \\|$")
	vs := map[string]int{}
	for l := range strings.SplitSeq(s, "\n") {
		if l == "" {
			break
		}

		m := row.FindStringSubmatch(l)
		x.NotNil(m, "%q is not a row of codes and a status", l)
		code, err := strconv.Atoi(m[2])
		x.NoError(err)
		for name := range strings.SplitSeq(m[1], ", ") {
			vs[strings.Trim(name, "`")] = code
		}
	}

	return vs
}

// TestAReasonArrivesThroughEveryEntrance: a page, a stream and a route read the
// same reason, and the status is the code's -- but for what is too large, which
// is 413 on both, since a client told 429 sends the same thing again.
func TestAReasonArrivesThroughEveryEntrance(t *testing.T) {
	want := documented(t)

	var why error
	e := refusing(t, &why)
	for _, r := range pderr.Reasons() {
		t.Run(string(r), func(t *testing.T) {
			x := require.New(t)

			why = pderr.Refusef(r, "no")
			name := connect.Code(r.Code()).String()
			code := want[name]
			if r == pderr.TooLarge {
				code = http.StatusRequestEntityTooLarge
			}

			res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
			x.Equal(refusal{code, name, "no", r}, refusalOf(t, "application/json", res), "connect")

			res = e.post(t, t.Context(), "Count", "application/connect+json", framed(0, []byte(`{}`)))
			x.Equal(refusal{http.StatusOK, name, "no", r}, refusalOf(t, "application/connect+json", res), "connect, streamed")

			res = e.post(t, t.Context(), "Echo", "application/grpc-web+proto", framed(0, nil))
			x.Equal(refusal{http.StatusOK, name, "no", r}, refusalOf(t, "application/grpc-web+proto", res), "gRPC-Web")

			x.Equal(refusal{code, name, "no", r}, routed(t, why), "a route")
		})
	}
}

// TestHowLongToWaitArrives, where waiting is the answer.
func TestHowLongToWaitArrives(t *testing.T) {
	x := require.New(t)

	why := pderr.After(time.Second, pderr.Refusef(pderr.RateLimited, "no"))
	e := refusing(t, &why)
	res := e.post(t, t.Context(), "Echo", "application/json", []byte(`{}`))
	body, err := io.ReadAll(res.Body)
	x.NoError(err)
	x.Equal(http.StatusTooManyRequests, res.StatusCode)
	x.Contains(string(body), `"google.rpc.RetryInfo"`)
	x.Contains(string(body), `"google.rpc.ErrorInfo"`)
}
