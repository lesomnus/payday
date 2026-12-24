package trailcmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/trail"
)

// rowsAccepted is the act an acceptance of rows is on the trail as.
const rowsAccepted = "payday.trail.rows.accept"

// RowsAcceptance is an operator's word on what a check of the rows found: that
// the rows are right as they are, and why. See [AcceptRows].
type RowsAcceptance struct {
	// Of is the findings looked at, by the digest the check answered
	// ([audit.Rows.Digest]), as the operator gives it back.
	Of string `json:"of"`

	// By is who accepts, and Why what was looked at and decided. Each line the
	// acceptance writes keeps both, as its reason.
	By  string `json:"by"`
	Why string `json:"why"`
}

// RowsAccepted is what an acceptance of rows put on the trail.
type RowsAccepted struct {
	RowsAcceptance

	// Recorded is the rows recorded as they are, Erased the ones recorded as
	// gone, and Sealed the ones whose personal fields nothing vouched for and a
	// seal now does.
	Recorded int `json:"recorded"`
	Erased   int `json:"erased"`
	Sealed   int `json:"sealed"`
}

// AcceptRows puts on the trail what a check of the rows found, for an operator
// who has looked at each and decided the rows are right: a migration rewrote
// them, they were written before the trail could say anything about them.
//
// # Of what was looked at
//
// It checks the rows again, and is refused ([trail.ErrUnreviewed]) when that
// finds anything but what `a.Of` names: a row changed after the operator looked
// is not taken in beside the ones they did. The digest is the operator's to
// give, and never one taken from a check made for the acceptance.
//
// # What is not accepted
//
// A row whose line keeps a digest that is not its own ([audit.Rows.Forged]) and
// one whose digest is under a key not held ([audit.Rows.KeyNotHeld]). While
// there is either, nothing is accepted. The first is a line somebody changed,
// and a line written after it would hide that; the second is answered by giving
// the key, or saying it was let go, in the configuration.
//
// # What is written
//
// A line for each row, with the digest of the row as it is: the ones that
// differ, whose newest line keeps no digest or that nothing on the trail is
// about, then the ones that are gone, then the ones from before their kind was
// sealed, which this seals. They are not one transaction. A failure part of the
// way leaves what was written, and the next check finds the rest, under another
// digest. A row is recorded as it is when its line is written, so one changed
// between the check and that is accepted as it was changed.
func AcceptRows(ctx context.Context, d *Deployment, a RowsAcceptance) (RowsAccepted, error) {
	out := RowsAccepted{RowsAcceptance: a}
	switch {
	case a.Of == "":
		return out, errors.New("an acceptance names the findings it is of, by the digest a check answered")
	case strings.TrimSpace(a.By) == "":
		return out, errors.New("an acceptance says who accepts")
	case strings.TrimSpace(a.Why) == "":
		return out, errors.New("an acceptance says why")
	}
	ctx, err := audit.Because(ctx, fmt.Sprintf("accepted by %s: %s", a.By, a.Why))
	if err != nil {
		return out, err
	}

	v, err := d.check(ctx)
	if err != nil {
		return out, err
	}
	if now := v.Digest(); now != a.Of {
		return out, fmt.Errorf("%w (looked at %s, and found now %s)", trail.ErrUnreviewed, a.Of, now)
	}
	if n := len(v.Forged); n > 0 {
		return out, fmt.Errorf("%d rows have a line of the trail whose digest is not its own, and nothing is accepted beside them: "+
			"somebody changed the line, and accepting would hide it", n)
	}
	if n := len(v.KeyNotHeld); n > 0 {
		return out, fmt.Errorf("%d rows have a digest under a key not held, and nothing is accepted beside them: "+
			"give the key in audit.digest.previous, or say it was let go in audit.digest.retired", n)
	}

	if out.Recorded, err = d.Record(ctx, rowsAccepted, slices.Concat(v.Differs, v.NoDigest, v.NotOnTrail)); err != nil {
		return out, fmt.Errorf("the rows there are: %w", err)
	}
	if out.Erased, err = d.RecordErased(ctx, rowsAccepted, v.Missing); err != nil {
		return out, fmt.Errorf("the rows that are gone: %w", err)
	}
	if out.Sealed, err = d.Record(ctx, rowsAccepted, v.Unsealed); err != nil {
		return out, fmt.Errorf("the rows nothing seals: %w", err)
	}

	return out, nil
}

// check is a check of the rows, refused in the configuration's words where the
// trail keeps no digest to check one against.
func (d *Deployment) check(ctx context.Context) (audit.Rows, error) {
	if d.Policy.Digest == nil {
		return audit.Rows{}, errors.New("audit.digest.key names no key, so the trail keeps no digest to check a row against")
	}

	return d.Rows(ctx)
}
