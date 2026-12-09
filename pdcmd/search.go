package pdcmd

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/flg"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/lesomnus/payday/pdpb"
)

// searchWord is what the command is called, at the top of the tree beside the
// entities.
const searchWord = "search"

// searches says whether one of `es` declares what a search finds it by,
// `(payday.entity).search`: the tree has a `search` exactly when an entity of
// its package does, the way an entity has `list` exactly when it declared
// `list:`.
func searches(es []Entity) bool {
	for _, e := range es {
		opts, _ := proto.GetExtension(e.Message.Options(), pdpb.E_Entity).(*pdpb.Entity)
		if len(opts.GetSearch().GetFields()) > 0 {
			return true
		}
	}

	return false
}

// cmdSearch is `search <QUERY>`: `ResourceService.Search`, which finds rows of
// every type that declares a search by a fragment of what they are found by.
//
// It is payday's service and not an entity's, so it is one command at the top
// rather than a verb of each group; and it is built here rather than left to
// [Tree.Unary] for the two things a search answer needs said that no other
// answer here does.
//
// # What a row is, in a table
//
// A hit is an `Any` holding a row of whichever type it is, so the columns a
// table of one type would have are not columns here: a robot and a tenant
// share no field but the identifier. The table is what every row has -- its
// type, what a person knows it by (its alias, or its name), and its
// identifier, which is never behind `-o wide` here, since two rows of two
// types may have the same alias. `pretty`, the default, is that table too:
// pretty-printing each `Any` is protojson inside a block per row, which is
// the format nobody reads. Every format that writes the answer's structure --
// `json`, `protojson`, `prototext`, a template -- writes it whole, as anywhere
// else.
//
// # When the answer is not the whole of it
//
// A search that left a row out is said on stderr, whatever the format: `more`
// (there may be a row past the limit that matched: with no engine there is
// one, and with an engine the search may have stopped reading candidates
// before it found it) and each type in `incomplete`, with why. A
// table has no line to say it on that is not a row, and a person who reads
// three rows and not that the third type was never read has been misled; on
// stderr it is beside the answer and not in it, so a `-o json` piped somewhere
// is the document and nothing else -- which holds both anyway.
//
// # A deployment that serves none
//
// `Unimplemented` is what a server says when this app declares no search or
// hands `pd.Search` to nothing; the command says that, plainly, rather than
// passing on a status a person has to look up.
func cmdSearch(t *Tree, md protoreflect.MethodDescriptor, a *after) *xli.Command {
	r := t.run

	return &xli.Command{
		Name:  searchWord,
		Brief: "find rows of any type by a fragment of what they are found by",

		Flags: flg.Flags{
			flgOutput(r.opts.def()), flgZone(), flgInput(),
			&flg.Strings{Name: "type", Alias: 't', Brief: `a type to search, by its command's word ("robot") or its message's full name ("app.Robot"); every type that declares a search when none`},
			&flg.Strings{Name: "field", Alias: 'f', Brief: "a field to match, by name; every declared field when none"},
			&flg.Strings{Name: "label-key", Brief: "of a map<string, string> field, a key whose value is matched; every key when none"},
			&flg.Choice{Name: "match", Brief: "how the query is matched; what the deployment's engine thinks best when not given", Parser: flg.ChoiceParser{"exact", "prefix", "contains"}},
			&flg.Int{Name: "limit", Alias: 'n', Brief: "the most rows answered; the server's default when not given"},
		},
		Args: arg.Args{&arg.String{Name: "QUERY", Brief: "what to find"}, argRaw()},

		Handler: xli.Chain(r.flagsFirst(), r.withConn(), xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			req := &pdpb.SearchRequest{}
			req.SetQuery(arg.MustGet[string](cmd, "QUERY"))

			if vs, ok := flg.Find[[]string](cmd, "type"); ok {
				types, err := t.searchTypes(vs)
				if err != nil {
					return &xli.UsageError{Cmd: cmd, Err: err}
				}
				req.SetTypes(types)
			}
			if vs, ok := flg.Find[[]string](cmd, "field"); ok {
				req.SetFields(vs)
			}
			if vs, ok := flg.Find[[]string](cmd, "label-key"); ok {
				req.SetLabelKeys(vs)
			}
			if v, ok := flg.Find[string](cmd, "match"); ok && v != "" {
				req.SetMatch(pdpb.SearchMatch(pdpb.SearchMatch_value["SEARCH_MATCH_"+strings.ToUpper(v)]))
			}
			if v, ok := flg.Find[int](cmd, "limit"); ok {
				if v < 0 {
					return &xli.UsageError{Cmd: cmd, Err: fmt.Errorf("--limit %d: a count of rows is not negative", v)}
				}
				req.SetLimit(uint32(v))
			}
			if err := fillRaw(ctx, cmd, req, nil); err != nil {
				return err
			}

			p, err := r.searchPrinter(cmd)
			if err != nil {
				return err
			}

			c := MustConn(ctx)
			out, err := call(ctx, c, md, req)
			if err != nil {
				return unsearched(err)
			}
			res, ok := out.(*pdpb.SearchResponse)
			if !ok {
				// Only a binary that links pdpb reaches here, and every one
				// does: this file imports it.
				return fmt.Errorf("search: answered with %T", out)
			}
			if err := p.Print(cmd, res); err != nil {
				return err
			}
			if err := partial(cmd.ErrWriter, res); err != nil {
				return err
			}

			a.tell(ctx, Call{Conn: c, Method: method(md), Sent: req, Answered: res})
			return next(ctx)
		})),
	}
}

// searchTypes is what `--type` names, as the request names it: a word an
// entity of this tree answers to is its message's full name, and anything
// with a dot in it is a full name already -- a type of another package, such
// as a shared one, which is no group of this tree. A word that is neither is
// refused here, naming what there is, rather than sent and refused as a type
// no entity declares.
func (t *Tree) searchTypes(vs []string) ([]string, error) {
	es := Entities(t.pkg)
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if strings.Contains(v, ".") {
			out = append(out, v)
			continue
		}

		i := slices.IndexFunc(es, func(e Entity) bool { return e.Name == v })
		if i < 0 {
			names := []string{}
			for _, e := range es {
				if searches([]Entity{e}) {
					names = append(names, e.Name)
				}
			}
			return nil, fmt.Errorf("--type %s: no entity is called that here; one of %s, or a message's full name", v, strings.Join(names, ", "))
		}
		out = append(out, string(es[i].Message.FullName()))
	}

	return out, nil
}

// unsearched is a search's error as the command says it.
func unsearched(err error) error {
	if status.Code(err) == codes.Unimplemented {
		return fmt.Errorf("search: this deployment serves no search -- its app declares no `search` on an entity, "+
			"or does not hand pd.Search to pd.Resources (docs/guide/search.md); the server said: %w", err)
	}

	return err
}

// partial says on `w` what an answer did not hold: that a row may have
// matched past the last one, and each type the search did not read to the
// end, and why. "May", because the command cannot tell whether the deployment
// has an engine, and with one `more` is also said when the search stopped
// reading candidates short of the limit.
// Nothing for an answer that is the whole of what was asked.
func partial(w io.Writer, res *pdpb.SearchResponse) error {
	if res.GetMore() {
		if _, err := fmt.Fprintln(w, "search: more rows may match than are shown; narrow the query or raise --limit"); err != nil {
			return err
		}
	}
	for _, v := range res.GetIncomplete() {
		if _, err := fmt.Fprintf(w, "search: %s was not searched to the end: %s\n", v.GetType(), why(v.GetReason())); err != nil {
			return err
		}
	}

	return nil
}

// why is a reason a type was not searched to the end, in words.
func why(r pdpb.SearchIncomplete_Reason) string {
	switch r {
	case pdpb.SearchIncomplete_REASON_UNFINISHED:
		return "it has more rows than a search reads of a type by its List, and only those read were matched"
	case pdpb.SearchIncomplete_REASON_NO_LIST:
		return "it has no List, and this search could read it only by its List"
	case pdpb.SearchIncomplete_REASON_UNLISTABLE:
		return "the relationship engine cannot list which of its rows you may read"
	case pdpb.SearchIncomplete_REASON_TOO_MANY:
		return "you may read more of its rows than the relations narrow a read by"
	}

	return r.String()
}

// searchPrinter is what `-o` asked for, for a search: the table of hits for
// `pretty`, `table` and `wide`, the identifiers for `name`, and anything else
// as [runner.printer] answers it. A format the app supplied under one of these
// names is the app's, as it is for every command; so is a renderer for the
// answer, when nothing was asked for.
func (r *runner) searchPrinter(cmd *xli.Command) (Printer, error) {
	name, _ := flg.Find[string](cmd, "output")
	if p, ok := r.opts.Printers[name]; ok && name != "" {
		return p, nil
	}
	if name == "" {
		if _, ok := r.opts.Renderers[(&pdpb.SearchResponse{}).ProtoReflect().Descriptor().FullName()]; ok {
			return r.printer(cmd)
		}
		name = r.opts.def()
		if p, ok := r.opts.Printers[name]; ok {
			return p, nil
		}
	}

	switch name {
	case "pretty", "table", "wide":
		return PrinterFunc(hitTable), nil
	case "name":
		return PrinterFunc(hitNames), nil
	}

	return r.printer(cmd)
}

// hit is one row of a search's answer, as a table says it.
type hit struct {
	typ, name, id string
}

func hitsOf(m proto.Message) ([]hit, error) {
	res, ok := m.(*pdpb.SearchResponse)
	if !ok {
		return nil, fmt.Errorf("search: cannot print %T as hits", m)
	}

	out := make([]hit, 0, len(res.GetHits()))
	for _, h := range res.GetHits() {
		v, err := h.GetValue().UnmarshalNew()
		if err != nil {
			// A type this binary does not link, which a server of another
			// build can answer; its name is in the Any, and that is what there
			// is to say of it.
			out = append(out, hit{typ: string(h.GetValue().MessageName()), name: "-", id: "-"})
			continue
		}

		row := v.ProtoReflect()
		fs := row.Descriptor().Fields()
		e := hit{typ: string(row.Descriptor().FullName()), name: "-", id: "-"}
		for _, n := range []protoreflect.Name{"alias", "name"} {
			if fd := fs.ByName(n); fd != nil && fd.Kind() == protoreflect.StringKind && !fd.IsList() {
				if s := row.Get(fd).String(); s != "" {
					e.name = cellText(s)
					break
				}
			}
		}
		if fd := fs.ByName("id"); fd != nil && fd.Kind() == protoreflect.BytesKind && !fd.IsList() {
			e.id = uuidOf(row.Get(fd).Bytes())
		}
		out = append(out, e)
	}

	return out, nil
}

// hitTable is the hits as columns: what each is, what it is called, and which
// row exactly.
func hitTable(w io.Writer, m proto.Message) error {
	hs, err := hitsOf(m)
	if err != nil {
		return err
	}
	if len(hs) == 0 {
		_, err := fmt.Fprintln(w, "(none)")
		return err
	}

	cells := [][]string{{"TYPE", "NAME", "ID"}}
	for _, h := range hs {
		cells = append(cells, []string{h.typ, h.name, h.id})
	}

	return printCells(w, cells)
}

// hitNames is the identifier of each hit, one per line, as `-o name` is of
// any answer.
func hitNames(w io.Writer, m proto.Message) error {
	hs, err := hitsOf(m)
	if err != nil {
		return err
	}
	for _, h := range hs {
		if _, err := fmt.Fprintln(w, h.id); err != nil {
			return err
		}
	}

	return nil
}
