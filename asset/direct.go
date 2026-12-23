package asset

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pderr"
)

// Whether a store that can sign an upload does, asked as the process starts
// ([Store.Check]) and at each ask ([Store.ask]), and said where an operator
// reads it.

// errNoDirectUpload is an ask of a store that can sign an upload and will not.
// The words are the caller's to read and so name nothing of the store; the
// cause is on the log.
//
// FailedPrecondition, and not Unavailable, which says to try again here or
// elsewhere: the next replica reads the same credential, and nothing a client
// sends changes the answer. Nor Unimplemented: this deployment meant to take
// files.
var errNoDirectUpload = pderr.Refusef(pderr.NoDirectUpload, "this server cannot have a file sent to its store; its operator has to set the store up for it")

// retryUnanswered is how long a client is told to wait for a store that gave
// no answer: long enough that a bucket coming back is not met by every client
// at once, short enough for somebody watching an upload.
const retryUnanswered = 5 * time.Second

// errUploadUnanswered is an ask of a store that did not answer whether it
// signs, or failed to sign.
var errUploadUnanswered = pderr.After(retryUnanswered, status.Error(codes.Unavailable, "the file store did not answer; try again"))

// checkDirect asks the stores, where they can say it ([flob.PresignChecker]),
// whether they sign uploads. One that will not is refused, unless the
// deployment takes the bytes itself; one that gave no answer is only logged,
// since a bucket that is away for a minute is no reason for a server not to
// come up, and an ask finds out by itself once it is back.
func (s *Store) checkDirect(ctx context.Context) error {
	c, ok := flob.AsPresignChecker(s.stores)
	if !ok {
		return nil
	}

	err := c.CheckPresign(ctx)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, flob.ErrPresignUnavailable) && !s.through:
		return fmt.Errorf("assets: the file store can take an upload straight from a client and will not (%w); set the store up for it -- its credential may have no right to `probe/` -- or have every upload go through this server with `assets.upload_through_server: true`", err)
	}
	s.sayUnsigned(ctx, err)

	return nil
}

// sayAgain is how long a cause that was logged is not logged again: once for a
// cause and not once for a request, and again while it lasts, or when it comes
// back a week after it was put right.
const sayAgain = time.Hour

// unsigned is the causes a store gave for not signing an upload, and when each
// was last logged.
type unsigned struct {
	mu   sync.Mutex
	said map[string]time.Time
}

// first is whether `cause` is to be logged now.
func (u *unsigned) first(cause string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for k, at := range u.said {
		if now.Sub(at) >= sayAgain {
			delete(u.said, k)
		}
	}
	if _, ok := u.said[cause]; ok {
		return false
	}
	if u.said == nil {
		u.said = map[string]time.Time{}
	}
	u.said[cause] = now

	return true
}

// sayUnsigned logs why a store that can sign an upload did not, once for each
// cause: as an error where that refuses every upload until somebody acts, and
// as a warning where the deployment takes the bytes itself or the store may
// answer the next time.
func (s *Store) sayUnsigned(ctx context.Context, err error) {
	refused := errors.Is(err, flob.ErrPresignUnavailable)

	// What tells two causes apart. No answer is one, whatever the network
	// said this time: its text has ports and addresses in it. A refusal's is
	// read up to the service's own XML, whose request identifier is another
	// each time it is asked.
	cause := "no answer"
	if refused {
		cause, _, _ = strings.Cut(err.Error(), "<")
	}
	if !s.unsigned.first(cause, time.Now()) {
		return
	}

	level, what := slog.LevelWarn, "asks are refused until it does"
	switch {
	case s.through:
		what = "uploads go through this server (assets.upload_through_server)"
	case refused:
		level, what = slog.LevelError, "every upload is refused until it does"
	}
	log.From(ctx).Log(ctx, level, "asset: the file store did not sign an upload; "+what,
		slog.String("grpc.method", MethodUpload),
		slog.Any("err", err),
	)
}
