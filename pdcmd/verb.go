package pdcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/flg"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pderr"
)

// The verbs this package knows how to build, in the order they are shown --
// what reads, then what writes.
//
// A verb is the RPC it calls, in the case a command is typed in: `list` for
// `List`, with `ls` its alias -- the shorthand a shell is used to, and an
// abbreviation of the RPC's name, which reads back to what it stands for.
//
// `Apply` is deliberately absent. It is one of payday's two general writes and
// is closed unless an app opts in, so a command for it would be one that fails
// on every app that took the default -- and the apps that did opt in have a
// reason of their own, which is a command they should write.
//
// `Watch` is here, and it is the only one that does not end on its own. It was
// left out for a while as "a stream, which is not this shape", and that was a
// description of [runner.run] rather than a reason: everything around the call
// -- the connection, the request, `--in`, `-o` -- is the same, and what a
// stream actually needs is an ending to have an opinion about. See [cmdWatch].
var verbs = []struct {
	name    string
	aliases []string
	method  string

	// stream is the shape the verb was written for, and it is checked rather
	// than assumed: a `Watch` that is not a stream, or a `Get` that is, is not
	// the method this verb means. An app may declare either -- what it gets is
	// no command, rather than one that cannot work.
	stream bool

	build func(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command
}{
	{name: "get", method: "Get", build: cmdGet},
	{name: "list", aliases: []string{"ls"}, method: "List", build: cmdList},
	{name: "watch", method: "Watch", stream: true, build: cmdWatch},
	{name: "add", method: "Add", build: cmdAdd},
	{name: "patch", method: "Patch", build: cmdPatch},
	{name: "erase", method: "Erase", build: cmdErase},
}

// runner is what every built command closes over: where to send the call and
// how to show the answer.
type runner struct {
	conn Connector
	opts Options
}

// run is the last lines of every command that makes one call, kept in one
// place because they are the ones that must not differ between them: merge the
// raw request, call, print what came back, and tell `a` -- see [Tree.After].
func (r *runner) run(ctx context.Context, cmd *xli.Command, md protoreflect.MethodDescriptor, in proto.Message, a *after, raw ...string) error {
	// A command without --files-for reads the zero identifier, which is the
	// caller's own tenant; flagsFirst has refused one that does not parse.
	tenant, _ := filesForOf(cmd)
	fs := &named{files: r.opts.Files, tenant: tenant}
	defer fs.close()
	if err := fillRaw(ctx, cmd, in, fs, raw...); err != nil {
		return err
	}

	// Before the call, as everything else the command line says is read: an
	// `-o` that is no format refuses a request that was never sent. Read after
	// it, it was the call made -- a write -- and then reported as failed, which
	// is a write somebody makes twice.
	p, err := r.printer(cmd)
	if err != nil {
		return err
	}

	// From the context rather than from here, because [runner.withConn] put it
	// there -- which is what lets a command an app wrote itself reach the same
	// connection; see [Tree.WithConn].
	c := MustConn(ctx)
	out, err := call(ctx, c, md, in)
	if err != nil {
		return fs.explain(err)
	}
	if err := p.Print(cmd, out); err != nil {
		return err
	}
	if err := r.unfinished(cmd, out); err != nil {
		return err
	}

	a.tell(ctx, Call{Conn: c, Method: method(md), Sent: in, Answered: out})
	return nil
}

// unfinished says on stderr that a list has rows past the page printed, for the
// formats that have no place for it: a table and `-o name` are rows and nothing
// else, and a script that reads one page of them takes it for all. As [partial]
// says it of a search, and beside the answer for the same reason.
//
// Every other built-in format says `next` itself, or, a template, was asked for
// what it prints. It is said for a `table` the app replaced too, since whether
// that one says it cannot be told from here.
//
// Of a command with a `--next` to hand the cursor to, which is `list`: what a
// `next` means in the answer of an app's own method is the app's.
func (r *runner) unfinished(cmd *xli.Command, m proto.Message) error {
	if cmd.Flags.Get("next") == nil {
		return nil
	}
	name, _ := flg.Find[string](cmd, "output")
	if name == "" {
		name = r.opts.def()
	}
	switch name {
	case "table", "wide", "name":
	default:
		return nil
	}

	next := nextOf(m)
	if next == "" {
		return nil
	}

	_, err := fmt.Fprintf(cmd.ErrWriter, "%s: there are more rows than are shown; carry on with --next %s\n", cmd.Name, next)
	return err
}

// watch is [runner.run] for a stream: the same request, the same printer, read
// until it ends.
//
// The printer is resolved twice rather than once. A table shows its header on
// the first answer and not between every event afterwards, which is the whole
// of what a stream changes about a format -- see [runner.printerAs].
func (r *runner) watch(ctx context.Context, cmd *xli.Command, md protoreflect.MethodDescriptor, in proto.Message, retry bool, raw ...string) error {
	// No files: a watch's filters name rows, and a file is not a filter.
	if err := fillRaw(ctx, cmd, in, nil, raw...); err != nil {
		return err
	}

	head, err := r.printerAs(cmd, true)
	if err != nil {
		return err
	}
	tail, err := r.printerAs(cmd, false)
	if err != nil {
		return err
	}

	p := head
	c := MustConn(ctx)

	var next Reopening

	for {
		began := time.Now()
		n, err := func() (int, error) {
			s, err := open(ctx, c, md, in)
			if err != nil {
				return 0, err
			}

			for n := 0; ; n++ {
				out, err := newMessage(md.Output())
				if err != nil {
					return n, err
				}
				if err := s.RecvMsg(out); err != nil {
					return n, err
				}
				if err := p.Print(cmd, out); err != nil {
					return n, err
				}

				p = tail
			}
		}()

		// Stopped rather than ended: a signal or a cancelled context is the one
		// ending somebody asked for. An answer that could not be printed is not a
		// gap either, and [Reopening.After] tells it from one.
		if ctx.Err() != nil {
			return nil
		}
		o := Opening{Err: err, Received: n, Lasted: time.Since(began)}
		if !retry {
			return o.ended()
		}
		wait, again := next.After(o)
		if !again {
			return ended(err)
		}

		// The snapshot comes back on for a reconnect, whatever the request
		// asked for the first time. `skip_snapshot` says "I know the current
		// state"; after a gap that is no longer true, and resuming without it
		// would leave somebody holding a row that is wrong until the next write
		// happens to correct it -- which may be never.
		if fd := in.ProtoReflect().Descriptor().Fields().ByName("skip_snapshot"); fd != nil {
			in.ProtoReflect().Clear(fd)
		}

		// To stderr, because stdout is the answer: a `-o json` piped into
		// something must not have a reconnection notice in the middle of it.
		//
		// A credential that ran its course is said as that. It is on the screen
		// of somebody whose sign-in renews itself every hour of the day, and
		// nothing about it is a fault.
		switch o.outlived(o.refusal()) {
		case pderr.CredentialExpired:
			fmt.Fprintln(cmd.ErrWriter, "watch: the credential this stream was opened with has ended; opening it again with the one there is now")
		case pderr.CredentialChanged:
			fmt.Fprintln(cmd.ErrWriter, "watch: the credential, or what it is allowed, has changed; opening it again")
		default:
			fmt.Fprintf(cmd.ErrWriter, "watch: %v; reconnecting in %s\n", ended(err), wait)
		}

		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

// ended is [ended], and says what to do of a stream its credential ended, which
// the server's own words do not.
func (o Opening) ended() error {
	if o.outlived(o.refusal()) == "" {
		return ended(o.Err)
	}

	return fmt.Errorf("the stream ended with its credential, and a watch has no backlog: "+
		"whatever changed after this was not sent to anybody. "+
		"Run it again, or pass --retry, which carries a watch past this with the credential there is then: %w", o.Err)
}

// ended says what a stream that stopped means, because the transport does not.
//
// A clean [io.EOF] is the server closing the subscription, and it is the case
// worth the sentence: nothing failed, so the error a caller would otherwise see
// is no error at all, and "the command exited" is indistinguishable from "the
// command finished". A watch never finishes.
func ended(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return errors.New("the stream ended, and a watch has no backlog: " +
			"whatever changed after this was not sent to anybody. " +
			"Run it again -- the snapshot is what says what was missed -- or pass --retry")
	}

	return err
}

func (r *runner) input(md protoreflect.MethodDescriptor) (proto.Message, error) {
	return newMessage(md.Input())
}

func flgOutput(o Options) *flg.String {
	return &flg.String{
		Name:  "output",
		Alias: 'o',
		Brief: fmt.Sprintf("one of: %s (default %s)", o.formats(), o.def()),
	}
}

// flgInput is how the trailing request is read.
//
// Two names and one of them is the default, because the lenient reading cannot
// misread the strict one: a uuid and base64 of sixteen bytes have no string in
// common. So this is not a mode to pick before writing a request -- it is there
// for a caller that wants the contract to be exactly protojson and nothing
// more.
func flgInput() *flg.String {
	return &flg.String{
		Name:  "in",
		Brief: "how REQ is read: json (UUIDs and reference shorthand) or protojson (default json)",
	}
}

// flgFilesFor is the tenant the files REQ names are uploaded for.
//
// A flag rather than something REQ says, because REQ is the call's and this is
// not: the upload happens before the call, to a namespace, and a row takes
// only a file of its own tenant's namespace. Without it a file goes to the
// caller's own tenant, which is the right one for every caller of a single
// tenant; a caller who sees several, or who is of none, says which. On the commands
// that write -- add, patch, and an app's methods -- since a request that only
// names rows names no file.
//
// An identifier and not an `@alias`: the upload is not a call this package
// can put a reference in for the server to resolve, and resolving one here
// would be a second call through a service pdcmd does not know by name.
func flgFilesFor() *flg.String {
	return &flg.String{
		Name:  "files-for",
		Brief: `the tenant, by identifier, the files ("@path") in REQ are uploaded for (default the caller's own)`,
	}
}

func cmdGet(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("get one %s", e.Message.Name()),

		Flags: flg.Flags{flgOutput(r.opts), flgZone(), flgInput()},
		Args:  arg.Args{&ArgRef{Name: "REF"}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}
			ref := arg.MustGet[Ref](cmd, "REF")
			if err := ref.Expect(e.Domain); err != nil {
				return err
			}
			if err := setRef(in, ref); err != nil {
				return err
			}
			if err := r.run(ctx, cmd, md, in, a); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

// cmdList is `list`, and the two flags are the whole of paging.
//
// `--size` and `--next` rather than a page number, because that is what the
// schema offers: a list carries on from the last row of the answer before, so
// that a row added ahead of a page does not shift it. `--reverse` reads the
// list's order the other way round and `--order` names another order the schema
// declared, by the name it was declared with, since every list has the one and
// the other is a name rather than a copy of anything. Anything else the request
// can hold -- filters -- is the trailing protojson, for the reason given on
// [argRaw]: a flag per filter would be a second copy of the schema.
func cmdList(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("list %s", e.Message.Name()),

		Flags: flg.Flags{
			flgOutput(r.opts), flgZone(),
			flgInput(),
			&flg.Int{Name: "size", Alias: 'n', Brief: "how many to answer with"},
			&flg.String{Name: "next", Brief: `carry on from the "next" of an earlier answer`},
			&flg.Switch{Name: "reverse", Brief: "read the order the other way round"},
			&flg.String{Name: "order", Brief: "read in another order the schema declared, by its name"},
		},
		Args: arg.Args{argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}

			m := in.ProtoReflect()
			fs := m.Descriptor().Fields()
			if v, ok := flg.Find[int](cmd, "size"); ok {
				if fd := fs.ByName("size"); fd != nil {
					m.Set(fd, protoreflect.ValueOfInt32(int32(v)))
				}
			}
			if v, ok := flg.Find[string](cmd, "next"); ok && v != "" {
				// The flag keeps the answer's name -- the value in somebody's
				// hand is the "next" of the page they just read -- while the
				// generated request calls the same thing "after", for where it
				// goes rather than where it came from. "next" is still tried,
				// for a hand-written service that named the field the way the
				// flag is named.
				fd := fs.ByName("after")
				if fd == nil {
					fd = fs.ByName("next")
				}
				if fd == nil || fd.Kind() != protoreflect.StringKind {
					// Refused rather than dropped: a --next that fell out
					// silently would answer with the first page again, which
					// reads as a one-page list and not as a mistake.
					return fmt.Errorf("%s: has no cursor for --next to carry on from", m.Descriptor().FullName())
				}

				m.Set(fd, protoreflect.ValueOfString(v))
			}
			if v, ok := flg.Find[bool](cmd, "reverse"); ok && v {
				fd := fs.ByName("reverse")
				if fd == nil || fd.Kind() != protoreflect.BoolKind {
					return fmt.Errorf("%s: cannot be read the other way round", m.Descriptor().FullName())
				}

				m.Set(fd, protoreflect.ValueOfBool(true))
			}
			if v, ok := flg.Find[string](cmd, "order"); ok && v != "" {
				n, err := orderNamed(m.Descriptor(), v)
				if err != nil {
					return err
				}

				m.Set(m.Descriptor().Fields().ByName("order"), protoreflect.ValueOfEnum(n))
			}

			if err := r.run(ctx, cmd, md, in, a); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

// orderNamed is the value of a list request's `order` that an order the schema
// declared as `name` is: the one whose name ends in it, as the generated enum
// writes `<ENTITY>_LIST_ORDER_<NAME>`.
func orderNamed(md protoreflect.MessageDescriptor, name string) (protoreflect.EnumNumber, error) {
	fd := md.Fields().ByName("order")
	if fd == nil || fd.Kind() != protoreflect.EnumKind {
		return 0, fmt.Errorf("%s: declares no orders to name", md.FullName())
	}

	want := "_LIST_ORDER_" + strings.ToUpper(name)
	names := []string{}
	vs := fd.Enum().Values()
	for i := range vs.Len() {
		ev := vs.Get(i)
		if ev.Number() == 0 {
			continue
		}
		n := string(ev.Name())
		if strings.HasSuffix(n, want) {
			return ev.Number(), nil
		}
		if j := strings.Index(n, "_LIST_ORDER_"); j >= 0 {
			names = append(names, strings.ToLower(n[j+len("_LIST_ORDER_"):]))
		}
	}

	return 0, fmt.Errorf("--order: %q is not an order of %s; it has %s", name, md.FullName(), strings.Join(names, ", "))
}

// cmdWatch is `list`, kept current, and the only command here that does not
// end on its own.
//
// The request is a `List`'s filters -- each naming a row by `ref`, which is
// what a generated `Watch` takes, and the first message is that list's answer
// now -- so the arguments are the same trailing protojson. The one addition is
// the optional reference, taken the way
// `add` takes a name and for the same reason it is optional: `filters` is
// **required** on a watch, since a watch with none is the whole table forever,
// so a command that could not name a row on the line would have no short form
// the server accepts.
//
// # It fails when the stream ends
//
// Any ending is a gap. A watch has no backlog to catch up from -- a
// notification reaches whoever is listening and is then forgotten -- so a
// stream that stopped and a stream where nothing is happening look exactly
// alike, and a command that returned quietly would be the one thing that must
// not happen: somebody reading an empty screen and believing it.
//
// `--retry` is the other answer, and it reconnects **with the snapshot**, which
// is the only thing that says what was missed. Neither half is the default by
// accident: exiting is what a script needs, and reconnecting is what a person
// watching one wants, and nothing here can close the gap without being told
// which of the two it is. It carries a watch past the end of the credential it
// was opened with, which for a sign-in through an issuer is an access token's and
// usually comes within the hour.
func cmdWatch(e Entity, md protoreflect.MethodDescriptor, r *runner, _ *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("watch %s", e.Message.Name()),

		Flags: flg.Flags{
			flgOutput(r.opts), flgZone(),
			flgInput(),
			&flg.Switch{
				Name:  "retry",
				Brief: "reconnect when the stream ends, taking the snapshot again, instead of failing",
			},
		},
		Args: arg.Args{&arg.String{Name: "REF", Optional: true}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}

			// Read here rather than parsed by the argument itself, for the
			// reason `add` gives about NAME: it is optional and the thing after
			// it is not, so `robot watch '{...}'` has to reach the raw form
			// rather than be refused as a malformed reference.
			raw := []string{}
			if v, ok := arg.Get[string](cmd, "REF"); ok {
				if isRaw(v) {
					raw = append(raw, v)
				} else {
					ref, err := RefParser{}.Parse(v)
					if err != nil {
						return fmt.Errorf("REF: %w", err)
					}
					if err := ref.Expect(e.Domain); err != nil {
						return err
					}
					if err := setFilterRef(in, ref); err != nil {
						return err
					}
				}
			}

			retry, _ := flg.Find[bool](cmd, "retry")
			if err := r.watch(ctx, cmd, md, in, retry, raw...); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

// cmdAdd takes the name the new row is to have, and everything else as
// protojson.
//
// The alias is an argument rather than a flag because it is the one field
// nearly every `add` sets, and it is optional because an entity may have no
// alias at all -- `Reading` in payday's own test app has none.
func cmdAdd(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("add a %s", e.Message.Name()),

		Flags: flg.Flags{flgOutput(r.opts), flgZone(), flgInput(), flgFilesFor()},
		Args:  arg.Args{&arg.String{Name: "NAME", Optional: true}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}

			// NAME is taken as a string and read here rather than parsed as a
			// [Ref] by the argument itself, because it is optional and the
			// thing after it is not: `holder add -` and `holder add '{...}'`
			// are both requests with no name, and an argument that insisted on
			// parsing the first word as a name would refuse them before this
			// command ever ran.
			raw := []string{}
			if v, ok := arg.Get[string](cmd, "NAME"); ok {
				if isRaw(v) {
					raw = append(raw, v)
				} else {
					ref, err := RefParser{}.Parse(v)
					if err != nil {
						return fmt.Errorf("NAME: %w", err)
					}
					if err := ref.Expect(e.Domain); err != nil {
						return err
					}
					if err := setNew(in, ref); err != nil {
						return err
					}
				}
			}

			if err := r.run(ctx, cmd, md, in, a, raw...); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

func cmdPatch(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("change one %s", e.Message.Name()),

		Flags: flg.Flags{flgOutput(r.opts), flgZone(), flgInput(), flgFilesFor()},
		Args:  arg.Args{&ArgRef{Name: "REF"}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}
			ref := arg.MustGet[Ref](cmd, "REF")
			if err := ref.Expect(e.Domain); err != nil {
				return err
			}
			if err := setRef(in, ref); err != nil {
				return err
			}
			if err := r.run(ctx, cmd, md, in, a); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

// cmdErase takes a reference and nothing else, which is what the Rpc takes.
//
// It still accepts the trailing protojson, so that the shape of these commands
// is one shape. There is nothing useful to put in it here, and a command that
// refused it would be a special case to remember.
func cmdErase(e Entity, md protoreflect.MethodDescriptor, r *runner, a *after) *xli.Command {
	return &xli.Command{
		Brief: fmt.Sprintf("erase one %s", e.Message.Name()),

		Flags: flg.Flags{flgOutput(r.opts), flgZone(), flgInput()},
		Args:  arg.Args{&ArgRef{Name: "REF"}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			in, err := r.input(md)
			if err != nil {
				return err
			}
			ref := arg.MustGet[Ref](cmd, "REF")
			if err := ref.Expect(e.Domain); err != nil {
				return err
			}
			if err := setRef(in, ref); err != nil {
				return err
			}
			if err := r.run(ctx, cmd, md, in, a); err != nil {
				return err
			}

			return next(ctx)
		})),
	}
}

// isRaw says the word is the request rather than a name for it.
//
// Two forms, and both are unambiguous: a name is an identifier or begins with
// `@`, so neither a `-` nor an opening brace can be one.
func isRaw(s string) bool {
	return s == "-" || strings.HasPrefix(s, "{")
}

// setNew writes a name onto an `XxxAddRequest`.
//
// Not a `Ref`: an `Add` has no row to point at, so it carries the fields
// themselves -- `id`, `tenant`, `alias`. The same argument syntax is used for
// both because it is the same thing being said, and `@acme/arm-01` on an `add`
// meaning "in acme, called arm-01" is the reading somebody already has.
func setNew(in proto.Message, r Ref) error {
	if r.Key != "" {
		return fmt.Errorf("NAME: a unique reference selects an existing row; set creation fields in the request JSON")
	}
	m := in.ProtoReflect()
	fs := m.Descriptor().Fields()

	if !r.Id.IsZero() {
		fd := fs.ByName("id")
		if fd == nil {
			return fmt.Errorf("%s: takes no identifier", m.Descriptor().FullName())
		}

		m.Set(fd, protoreflect.ValueOfBytes(r.Id.Bytes()))
	}

	if r.Alias != "" {
		fd := fs.ByName("alias")
		if fd == nil {
			return fmt.Errorf("%s: has no alias", m.Descriptor().FullName())
		}

		m.Set(fd, protoreflect.ValueOfString(r.Alias))
	}

	if r.Tenant != "" {
		fd := fs.ByName("tenant")
		if fd == nil || fd.Kind() != protoreflect.MessageKind {
			return fmt.Errorf("%s: is not inside a tenant", m.Descriptor().FullName())
		}

		tenant := m.NewField(fd).Message()
		afd := tenant.Descriptor().Fields().ByName("alias")
		if afd == nil {
			return fmt.Errorf("%s: cannot be named by alias", tenant.Descriptor().FullName())
		}

		tenant.Set(afd, protoreflect.ValueOfString(r.Tenant))
		m.Set(fd, protoreflect.ValueOfMessage(tenant))
	}

	return nil
}
