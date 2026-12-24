// Package trailcmd is `trail`, the commands by which an operator checks the
// trail and accepts what a check found:
//
//	trail verify   the archive against the account the database keeps of it
//	trail accept   what verify found, accepted as it is
//	trail rows     the live rows against the digests the trail keeps of them;
//	               with --accept, what that found accepted as it is
//	trail owed     the erasures the trail has not done yet
//
// They are the commands payday's own messages name (*see `trail verify`*), and
// an app mounts the four as one, [New], beside its others:
//
//	trailcmd.New(trailcmd.Options{Open: ...})
//
// # At a shell, with the database
//
// None is an RPC, for the reason nothing in [trail] is: the credential that
// lets somebody act must not be the one that accepts what the record of it
// says. Each opens the deployment itself, through [Options.Open], from the
// configuration the serving process reads.
//
// An app that puts them behind an operator's door of its own calls what they
// call -- [trail.Policy.Verify], [trail.Policy.Accept], [trail.Policy.Owing]
// and [AcceptRows] -- and prints on the other side.
//
// # What a check that found something ends with
//
// An error with an `ExitCode() int` that answers 3, so that a `main` that asks
// can tell a finding from a check that could not run. `verify` and `rows` end
// with it, and nothing else does: an erasure owed is the next pass's to do, and
// no finding.
//
// # What is printed
//
// Text for whoever reads it, which changes when it can be said better, or with
// `-o json` one document, which is what a script reads.
package trailcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/lesomnus/flob"
	"github.com/lesomnus/otx/log"
	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/trail"
)

// Deployment is the trail of one deployment, opened. The functions are the
// app's generated ones (`server/pd`), which name its rows and payday cannot,
// each closed over the app's client.
type Deployment struct {
	// Store is the trail in the database, `pd.TrailStore`.
	Store trail.Store

	// Policy is the one the serving process applies: its archive, its keys, the
	// tenants' own answers, and the lease a pass and an acceptance take turns
	// on.
	Policy trail.Policy

	// Rows checks the live rows: `pd.Digests`, with [trail.Policy.Digest] and
	// the policy above.
	Rows func(ctx context.Context) (audit.Rows, error)

	// Record and RecordErased put rows on the trail as an act: `pd.Record` and
	// `pd.RecordErased`, with the contents the app's recorder was given. Each
	// line names as its actor whoever the context is framed as, which here is
	// nobody: an app whose operators have identifiers frames it in these.
	Record       func(ctx context.Context, action string, ids []pdid.Id) (int, error)
	RecordErased func(ctx context.Context, action string, ids []pdid.Id) (int, error)

	// Close lets go of what was opened. Nil is nothing to let go of.
	Close func() error
}

// Options is what the commands need of the app.
type Options struct {
	// Open opens the deployment a command runs on, once its flags are read and
	// found whole. It serves nothing and runs no loop.
	Open func(ctx context.Context) (*Deployment, error)

	// Who says who accepts, from what the app knows of whoever is at the
	// terminal. It is asked after Open, so it can look them up in what that
	// opened. Nil is an app that knows nothing of them, and `accept` and
	// `rows --accept` then ask for `--by`.
	Who func(ctx context.Context) (string, error)
}

// New is `trail`, to mount on the app's root.
func New(o Options) *xli.Command {
	return &xli.Command{
		Name:  "trail",
		Brief: "check the trail and its archive, and accept what a check found",

		Commands: xli.Commands{
			o.verify(),
			o.accept(),
			o.rows(),
			o.owed(),
		},

		Handler: xli.RequireSubcommand(),
	}
}

func (o Options) verify() *xli.Command {
	return &xli.Command{
		Name:  "verify",
		Brief: "compare the archive with the account the database keeps of it, and change nothing",
		Synop: "Fails when it finds anything, so a schedule can run it. It prints the findings as one " +
			"digest, which `trail accept` takes back.",

		Flags: flg.Flags{
			&flg.Switch{Name: "full", Brief: "also read every blob of the archive whole and check its bytes"},
			flgOutput(),
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, _ xli.Next) error {
			full, _ := flg.Find[bool](cmd, "full")

			return o.with(ctx, cmd, func(ctx context.Context, d *Deployment) error {
				v, err := d.Policy.Verify(ctx, d.Store, full)
				if err != nil {
					return err
				}
				if err := show(cmd, v, func() { printVerified(cmd, v, full) }); err != nil {
					return err
				}
				if v.Ok() {
					return nil
				}

				return found{fmt.Errorf("%d findings: look at each, and once the archive is right, `%s%s`", len(v.Findings), acceptOf(v, full), o.saying())}
			})
		}),
	}
}

func (o Options) accept() *xli.Command {
	return &xli.Command{
		Name:  "accept",
		Brief: "make the account of the archive say what it holds, once somebody has looked",
		Synop: "Accepts the findings of one `trail verify`, named by the digest it printed, and is refused " +
			"when a verification now finds anything else. Who and why are kept, in a signed checkpoint.",

		Flags: append(flg.Flags{
			&flg.String{Name: "of", Brief: "the digest `trail verify` printed of the findings looked at", Required: true},
			&flg.String{Name: "why", Brief: "what was looked at and decided; it is kept", Required: true},
			&flg.Switch{Name: "full", Brief: "the verification looked at was a --full one"},
			&flg.Int{Name: "restored", Brief: "for a database restored from a backup, the checkpoint the backup holds; 0 for one from before the first"},
			flgOutput(),
		}, o.flgBy("", true)...),

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, _ xli.Next) error {
			of, why, err := o.said(cmd)
			if err != nil {
				return err
			}

			a := trail.Acceptance{Of: flob.Digest(of), Why: why}
			a.Full, _ = flg.Find[bool](cmd, "full")
			if k, ok := flg.Find[int](cmd, "restored"); ok {
				a.Restored = &k
			}

			return o.with(ctx, cmd, func(ctx context.Context, d *Deployment) error {
				if a.By, err = o.who(ctx, cmd); err != nil {
					return err
				}

				v, err := d.Policy.Accept(ctx, d.Store, a)
				if err != nil {
					return err
				}

				return show(cmd, struct {
					trail.Acceptance
					Findings []trail.Finding `json:"findings"`
				}{a, append([]trail.Finding{}, v.Findings...)}, func() {
					for _, f := range v.Findings {
						cmd.Printf("%s\n", f)
					}
					cmd.Printf("accepted %d findings, by %s: %s\n", len(v.Findings), a.By, a.Why)
					cmd.Printf("run `trail verify` again: what was accepted can bring to light what it hid\n")
				})
			})
		}),
	}
}

func (o Options) rows() *xli.Command {
	return &xli.Command{
		Name:  "rows",
		Brief: "check the live rows against the digests the trail keeps of them, and change nothing",
		Synop: "Fails when it finds anything, so a schedule can run it. It prints the findings as one " +
			"digest, and --accept puts the rows of that digest on the trail as they are now, once " +
			"somebody has looked at each. It needs `audit.digest.key`.",

		Flags: append(flg.Flags{
			&flg.Switch{Name: "accept", Brief: "put what the check found on the trail as it is now"},
			&flg.String{Name: "of", Brief: "with --accept, the digest `trail rows` printed of what was looked at"},
			&flg.String{Name: "why", Brief: "with --accept, what was looked at and decided; each line of the trail keeps it"},
			flgOutput(),
		}, o.flgBy("with --accept, ", false)...),

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, _ xli.Next) error {
			if accept, _ := flg.Find[bool](cmd, "accept"); accept {
				return o.acceptRows(ctx, cmd)
			}

			return o.with(ctx, cmd, func(ctx context.Context, d *Deployment) error {
				v, err := d.check(ctx)
				if err != nil {
					return err
				}

				r := reportOf(v)
				if err := show(cmd, r, func() { printRows(cmd, r) }); err != nil {
					return err
				}
				if v.Ok() {
					return nil
				}

				return found{fmt.Errorf("%d findings: look at each, and once the rows are right, `trail rows --accept --of %s%s`", len(r.Findings), r.Digest, o.saying())}
			})
		}),
	}
}

func (o Options) acceptRows(ctx context.Context, cmd *xli.Command) error {
	of, why, err := o.said(cmd)
	if err != nil {
		return err
	}

	return o.with(ctx, cmd, func(ctx context.Context, d *Deployment) error {
		by, err := o.who(ctx, cmd)
		if err != nil {
			return err
		}

		v, err := AcceptRows(ctx, d, RowsAcceptance{Of: of, By: by, Why: why})
		if err != nil {
			return err
		}

		return show(cmd, v, func() {
			cmd.Printf("accepted %d rows as they are and %d as gone, and sealed %d, by %s: %s\n", v.Recorded, v.Erased, v.Sealed, by, why)
		})
	})
}

func (o Options) owed() *xli.Command {
	return &xli.Command{
		Name:  "owed",
		Brief: "the erasures the trail has not done yet, and whose legal hold keeps them",

		Flags: flg.Flags{flgOutput()},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, _ xli.Next) error {
			return o.with(ctx, cmd, func(ctx context.Context, d *Deployment) error {
				v, err := d.Policy.Owing(ctx, d.Store)
				if err != nil {
					return err
				}

				r := owingOf(v)

				return show(cmd, r, func() { printOwing(cmd, r) })
			})
		}),
	}
}

// with runs `f` on the deployment, opened for it.
//
// What the trail logs as it reads is part of the answer, and in nothing it
// answers with: a witness that did not reply, a chunk left out of what a check
// of the rows read. A command has no logger unless the app made one, and those
// would be said to nobody. So they are said on stderr, as well as to whatever
// the app's context carries.
func (o Options) with(ctx context.Context, cmd *xli.Command, f func(ctx context.Context, d *Deployment) error) (err error) {
	ctx = log.Into(ctx, slog.New(slog.NewMultiHandler(
		log.From(ctx).Handler(),
		slog.NewTextHandler(cmd.ErrWriter, &slog.HandlerOptions{Level: slog.LevelWarn}),
	)))

	d, err := o.Open(ctx)
	if err != nil {
		return err
	}
	if d.Close != nil {
		defer func() {
			if cerr := d.Close(); cerr != nil {
				err = errors.Join(err, cerr)
			}
		}()
	}

	return f(ctx, d)
}

// said is what an acceptance says on its line, refused before anything is
// opened when it says less than it has to.
func (o Options) said(cmd *xli.Command) (of string, why string, err error) {
	names := []string{"of", "why"}
	if o.Who == nil {
		names = append(names, "by")
	}
	for _, name := range names {
		if v, _ := flg.Find[string](cmd, name); strings.TrimSpace(v) == "" {
			return "", "", &xli.UsageError{Cmd: cmd, Err: fmt.Errorf("--%s: an acceptance says what it is of, who accepts and why", name)}
		}
	}

	of, _ = flg.Find[string](cmd, "of")
	why, _ = flg.Find[string](cmd, "why")

	return strings.TrimSpace(of), strings.TrimSpace(why), nil
}

func (o Options) who(ctx context.Context, cmd *xli.Command) (string, error) {
	if o.Who == nil {
		v, _ := flg.Find[string](cmd, "by")
		return strings.TrimSpace(v), nil
	}

	return o.Who(ctx)
}

// flgBy is `--by`, and no flag where the app says who accepts: a flag beside
// that would be a second answer to one question.
func (o Options) flgBy(when string, required bool) flg.Flags {
	if o.Who != nil {
		return nil
	}

	return flg.Flags{&flg.String{Name: "by", Brief: when + "who accepts; it is kept", Required: required}}
}

// saying is the rest of the line that accepts, as a check that found something
// writes it out.
func (o Options) saying() string {
	if o.Who == nil {
		return " --by ... --why ..."
	}

	return " --why ..."
}

func flgOutput() flg.Flag {
	text := "text"

	return &flg.Choice{
		Name:    "output",
		Alias:   'o',
		Brief:   "text for a person, whose wording may change, or json for a script",
		Default: &text,
		Parser:  flg.ChoiceParser{"text", "json"},
	}
}

// show writes `v` as JSON when that is what was asked for, and calls `text`
// otherwise.
func show(cmd *xli.Command, v any, text func()) error {
	if name, _ := flg.Find[string](cmd, "output"); name != "json" {
		text()
		return nil
	}

	e := json.NewEncoder(cmd)
	e.SetIndent("", "  ")

	return e.Encode(v)
}

// found is a check that ran and found something. Its code is what tells it from
// one that could not run.
type found struct{ error }

func (found) ExitCode() int { return 3 }

func (e found) Unwrap() error { return e.error }
