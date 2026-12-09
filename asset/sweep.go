package asset

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"time"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"

	"github.com/lesomnus/payday/spin"
)

// DefaultEvery is how often [Sweeping] and [Tidying] pass when they are told
// nothing: an hour, which against a hold of a day keeps an upload at most an
// hour past it.
const DefaultEvery = time.Hour

// Sweeping is [Store.Sweep] every `every` -- [DefaultEvery] for a duration
// that is not positive -- as a loop for `spin.Run`. It is `payday.asset`, and
// under a lease one process of a deployment runs it.
//
// It sweeps the inboxes and compares nothing: a file no row refers to any
// more stays in its tenant's namespace for good. The generated
// `pd.AssetSweeping` is the loop that does both ([Tidying]); this stays for
// an app that has not moved to it.
//
// A pass that fails is logged, at ERROR with what it erased before it failed,
// and the loop goes on: a store that failed once may not the next time, and
// what a failed sweep costs is room, an hour at a time, where ending the
// process for it would cost every request it was answering. The log is what
// says it has gone on failing, and the reason [Store.Sweep] refuses rather
// than passes over a store it cannot sweep.
func Sweeping(s *Store, every time.Duration) spin.Spinner {
	if every <= 0 {
		every = DefaultEvery
	}

	return spin.Called("payday.asset", spin.Every(every, func(ctx context.Context) error {
		n, err := s.Sweep(ctx)
		switch {
		case err != nil && ctx.Err() != nil:
			// The process stopping in the middle of a pass, which is not
			// the store failing.
		case err != nil:
			log.From(ctx).ErrorContext(ctx, "asset: sweep", slog.Int("erased", n), slog.Any("err", err))
		case n > 0:
			log.From(ctx).InfoContext(ctx, "asset: sweep", slog.Int("erased", n))
		}

		return nil
	}))
}

// Tidying is [Store.Tidy] every `every` -- [DefaultEvery] for a duration that
// is not positive -- as a loop for `spin.Run`, against what `refs` reads of
// the rows on each pass; nil `refs` is a loop that only sweeps the inboxes.
// It is `payday.asset`, the name [Sweeping] has, so that under a lease one
// process of a deployment runs one or the other while a deploy rolls from
// the one to the other.
//
// An app does not call it: the generated `pd.AssetSweeping` does, with what
// the schema's `payday.Asset` columns refer to, and nil for a schema with
// none.
//
// A pass that fails is logged, at ERROR with what it did before it failed,
// and the loop goes on, as [Sweeping]'s does. A file a row refers to that was
// healed or lost is logged at WARN by tenant and digest, the first
// [loggedRefs] of each: either is a file somebody could not download.
func Tidying(s *Store, every time.Duration, refs func(ctx context.Context) iter.Seq2[Ref, error]) spin.Spinner {
	if every <= 0 {
		every = DefaultEvery
	}

	return spin.Called("payday.asset", spin.Every(every, func(ctx context.Context) error {
		var seq iter.Seq2[Ref, error]
		if refs != nil {
			seq = refs(ctx)
		}

		v, err := s.Tidy(ctx, seq)
		l := log.From(ctx)
		attrs := []any{slog.Int("moved", v.Moved), slog.Int("healed", len(v.Healed)), slog.Int("lost", len(v.Lost)), slog.Int("unplaced", v.Unplaced), slog.Int("erased", v.Swept)}
		switch {
		case err != nil && ctx.Err() != nil:
			// The process stopping in the middle of a pass.
			return nil
		case err != nil:
			l.ErrorContext(ctx, "asset: tidy", append(attrs, slog.Any("err", err))...)
		case v.Moved > 0 || len(v.Healed) > 0 || len(v.Lost) > 0 || v.Unplaced > 0 || v.Swept > 0:
			l.InfoContext(ctx, "asset: tidy", attrs...)
		}

		if len(v.Healed) > 0 {
			l.WarnContext(ctx, "asset: files rows refer to were in the inbox, and could not be downloaded until this pass linked them back",
				slog.Int("healed", len(v.Healed)), slog.Any("files", loggable(v.Healed)))
		}
		if len(v.Lost) > 0 {
			l.WarnContext(ctx, "asset: files rows refer to are held nowhere",
				slog.Int("lost", len(v.Lost)), slog.Any("files", loggable(v.Lost)))
		}
		if v.Unplaced > 0 {
			l.WarnContext(ctx, "asset: rows hold files this server did not write, whose tenant cannot be read; their digests are kept in every tenant",
				slog.Int("unplaced", v.Unplaced))
		}

		return nil
	}))
}

// loggedRefs is how many files a line of the log names: a store that lost
// everything is not a hundred thousand lines, nor one line that long.
const loggedRefs = 20

func loggable(rs []Ref) []string {
	out := make([]string, 0, min(len(rs), loggedRefs))
	for _, r := range rs[:min(len(rs), loggedRefs)] {
		out = append(out, r.Tenant.String()+"/"+r.Digest)
	}

	return out
}

// Sweep erases every upload that has waited longer than [Options.Hold] for a
// claim, in every tenant's inbox, and then has the store give back the bytes
// nothing refers to any more where it can ([flob.Reclaimer]). It answers how
// many uploads it erased.
//
// An upload is erased from the inbox and not from anywhere else, so a file a
// row has claimed stays: the claim linked it into the tenant's namespace, and
// erasing the inbox's entry leaves that link and the bytes under it.
//
// A store that cannot list its namespaces, or walk one, or say when an entry
// was added, is an error and not a pass that did nothing. A sweep that cannot
// sweep is an inbox that grows for ever, and the only one who can do anything
// about it is told only if this says so.
//
// The wait is counted from when the inbox last took the file -- an upload of
// bytes it already holds counts as taking them again -- by [Options.Now], and
// read again just before each erase. An upload of a file in the moment
// between that read and the erase may lose it; the claim that follows is then
// refused, and the file is uploaded again.
func (s *Store) Sweep(ctx context.Context) (int, error) {
	ns, ok := flob.AsNamespacer(s.stores)
	if !ok {
		return 0, errors.New("asset: sweep: the flob stores cannot list their namespaces, so no inbox can be found to sweep")
	}

	// Listed whole before anything is erased: a namespace whose last entry
	// goes stops being listed, and a listing that changes under its reader
	// promises nothing about what it then yields.
	var inboxes []string
	for v, err := range ns.Namespaces(ctx) {
		if err != nil {
			return 0, fmt.Errorf("asset: sweep: list the namespaces: %w", err)
		}
		if _, ok := inboxOf(v); ok {
			inboxes = append(inboxes, v)
		}
	}

	before := s.now().Add(-s.hold)
	n := 0
	for _, v := range inboxes {
		erased, err := s.sweepInbox(ctx, v, before)
		n += erased
		if err != nil {
			return n, fmt.Errorf("asset: sweep: %s: %w", v, err)
		}
	}

	r, ok := flob.AsReclaimer(s.stores)
	if !ok {
		return n, nil
	}
	// The hold as the grace, which is the longest an Add may take: an upload
	// that took longer would be erased the moment it finished anyway. A
	// directory store off Linux cannot reclaim, and says so; its Erase gives
	// back the last copy's bytes itself, so there is nothing left to do.
	if _, err := r.Reclaim(ctx, s.hold); err != nil && !errors.Is(err, flob.ErrUnimplemented) {
		return n, fmt.Errorf("asset: sweep: reclaim: %w", err)
	}

	return n, nil
}

// sweepInbox erases what the inbox `ns` last took before `before`.
func (s *Store) sweepInbox(ctx context.Context, ns string, before time.Time) (int, error) {
	inbox := s.stores.Use(ns)
	w, ok := flob.AsWalker(inbox)
	if !ok {
		return 0, errors.New("the flob store cannot walk a namespace, so what an inbox holds cannot be found")
	}

	// Walked whole before anything is erased, for the reason the namespaces
	// are.
	var old []flob.Digest
	for info, err := range w.Walk(ctx) {
		if err != nil {
			return 0, err
		}

		added, err := info.Added(ctx)
		switch {
		case errors.Is(err, flob.ErrNotExist):
			// Erased since the walk found it: by another sweep.
			continue
		case errors.Is(err, errors.ErrUnsupported):
			return 0, errors.New("the flob store does not say when an entry was added, so nothing can be told to have waited too long")
		case err != nil:
			return 0, err
		}
		if added.Before(before) {
			old = append(old, info.Digest())
		}
	}

	n := 0
	for _, d := range old {
		// Read again just before the erase, as a comparison reads a file it
		// moves: one taken since the walk -- uploaded again, or moved here
		// by a comparison that found it uploaded already -- waits a hold from
		// then.
		if ok, err := unclaimedSince(ctx, inbox, d, before); err != nil {
			return n, err
		} else if !ok {
			continue
		}
		if err := inbox.Erase(ctx, d); err != nil {
			if errors.Is(err, flob.ErrNotExist) {
				// Gone already: another replica sweeping the same store.
				continue
			}
			return n, err
		}
		n++
	}

	return n, nil
}
