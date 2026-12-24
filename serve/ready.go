package serve

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/lesomnus/otx/log"
)

// readyWithin is how long the checks of one [Ready] have between them. It is
// under the second a Kubernetes probe waits where it says nothing, so that a
// check too slow to pass is a 503 and a line in this process's log, and not a
// timeout only the prober saw.
const readyWithin = 800 * time.Millisecond

// Live answers 200 for as long as the process answers at all. It asks nothing
// else on purpose: what probes it restarts the process, which mends no
// database. That is [Ready]'s to say.
func Live() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probed(w, http.StatusOK, "ok")
	})
}

// Ready answers 200 when every one of `checks` passes, and 503 when one does
// not or once `ctx` is done: what a load balancer sends calls by.
//
// `ctx` is the one [Stop.Serve] is given, or one that ends with it, so that the
// answer turns at the signal. The listeners close at that moment too unless
// [Stop.Drain] keeps them open, and without it the answer is seen only on a
// connection that was open already.
//
// The checks are run in turn on every request, up to the first that fails, and
// have 800 milliseconds in all. A check has to look at its context, as
// `(*sql.DB).PingContext` does: nothing else ends it.
//
// What a check failed with is not in the answer, which is anybody's to ask for
// and might say where the database is. It is in the log `ctx` carries, once as
// the check begins to fail and once as all of them pass again, and not once a
// probe.
func Ready(ctx context.Context, checks ...func(context.Context) error) http.Handler {
	after := context.WithoutCancel(ctx)

	// Which of the checks failed last, counted from one, and zero for none.
	var failing atomic.Int64

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctx.Err() != nil {
			probed(w, http.StatusServiceUnavailable, "stopping")
			return
		}

		asked, cancel := context.WithTimeout(r.Context(), readyWithin)
		defer cancel()

		for i, check := range checks {
			err := check(asked)
			if err == nil {
				continue
			}
			// A prober that hung up ended the check itself, which says nothing
			// of what was checked.
			if n := int64(i + 1); r.Context().Err() == nil && failing.Swap(n) != n {
				log.From(after).ErrorContext(after, "not ready: a check fails, and probes are told 503 until it passes", slog.Any("err", err))
			}
			probed(w, http.StatusServiceUnavailable, "not ready")

			return
		}
		if failing.Swap(0) != 0 {
			log.From(after).InfoContext(after, "ready again: every check passes")
		}

		probed(w, http.StatusOK, "ok")
	})
}

func probed(w http.ResponseWriter, code int, say string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	// An answer kept is one about some earlier moment.
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, say+"\n")
}
