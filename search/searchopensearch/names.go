package searchopensearch

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// What the indexes of one deployment are called, under its prefix `P`:
//
//	P-_<gen>                a generation's marker: what Begin was told, and
//	                        the mapping it was made with, in its `_meta`
//	P-<type>-<gen>          a generation's index of one type
//	P-<type>-<gen>.w        an alias of exactly that index, which a write names
//	P-_answering            an alias of every index of the generation that
//	                        answers, its marker included: what Find asks
//	P-_filling              an alias of the marker of each generation being
//	                        filled, which Swap and Begin each take off it
//	                        in the request that acts on the generation
//	P-<type>                an alias of the index of `type` that answers
//
// A generation is one index of each type made at once, and swapped in at once:
// the indexes Begin starts and Swap puts in place of the ones that answered.
// `gen` is when it was begun, to the microsecond, as twenty digits.
//
// The marker is there because Begin is told a shape and no types -- a type is
// known from the first document of it -- and still has to make something that
// exists, that every Write after it finds, and that says what the generation
// was made for. An index of a type is made by the first write that has a
// document of it for that generation; see [Engine.Write].
//
// A type is lower-case letters and digits and a prefix has no `_`, so a name
// with a `_` or a `.` where these have one is no type's and no other
// deployment's: `P-_answering`, `P-_<gen>` and `P-<type>-<gen>.w` are never
// another name's. Listing asks for `P-*` and keeps only what parses as one of
// the above, which no index of a deployment whose prefix starts with this
// one's and a dash -- `app-eu` beside `app` -- does: its marker is
// `app-eu-_<gen>`, which is not `app-_<gen>`, and its index of a type
// `app-eu-<type>-<gen>`, which leaves `eu-<type>` where a type would be. So
// it is never written, counted or removed by this one. (A marker named
// `P-<gen>` was, once: `app-eu-<gen>` read as this deployment's index of a
// type `eu`.)

// answering is the alias Find asks, of the generation that answers.
func (e *Engine) answering() string { return e.prefix + "-_answering" }

// filling is the alias on the marker of a generation being filled: made with
// the marker, in the request that makes it, and taken off it -- the alias
// required to be there (`must_exist`) -- by exactly one of the two requests
// that end a fill: the Swap that puts it in, and the Begin that removes it.
// The cluster applies one request of aliases at a time, whole or not at all,
// so the second of the two finds the alias gone and fails, and changes
// nothing. Without it a Begin that listed a generation as being filled could
// remove it just after its Swap had put it in, and nothing would answer; and a
// Swap that removed every generation but its own could remove a fill begun
// meanwhile (payday#379's "never one fill swapping in, or removing, the
// other's index").
func (e *Engine) filling() string { return e.prefix + "-_filling" }

// typeAlias is the alias of the index of `typ` that answers.
func (e *Engine) typeAlias(typ string) string { return e.prefix + "-" + typ }

// marker is the name of generation `gen`'s marker.
func (e *Engine) marker(gen string) string { return e.prefix + "-_" + gen }

// index is the name of generation `gen`'s index of `typ`.
func (e *Engine) index(typ, gen string) string { return e.prefix + "-" + typ + "-" + gen }

// writer is the alias a write to `index` names, with `require_alias`: a write
// to an index that was removed since it was listed -- a generation swapped
// out or abandoned -- is refused rather than make the index again, as the
// cluster would by default, with a mapping of its own guessing.
func writer(index string) string { return index + ".w" }

// genLayout is a generation as it is written in a name: when it was begun,
// in UTC, to the microsecond.
const genLayout = "20060102150405.000000"

func genOf(t time.Time) string {
	return strings.Replace(t.UTC().Format(genLayout), ".", "", 1)
}

var (
	typeName = regexp.MustCompile(`^[a-z0-9]+$`)
	genName  = regexp.MustCompile(`^[0-9]{20}$`)
)

// generation is one generation as the cluster holds it.
type generation struct {
	gen string

	// marked says its marker is there. A generation without one is what an
	// index made after its generation was removed leaves -- see
	// [Engine.Write] -- and is written to by nobody; the next Begin removes
	// it.
	marked bool

	// answers says its marker carries the alias Find asks.
	answers bool

	// filling says its marker carries [Engine.filling]: a fill's, not swapped
	// in, and not being removed.
	filling bool

	// types are its indexes, by type, and whether each carries the aliases
	// of the generation that answers.
	types map[string]bool
}

// names is every index name of the generation, its marker first.
func (g *generation) names(e *Engine) []string {
	out := []string{}
	if g.marked {
		out = append(out, e.marker(g.gen))
	}
	for _, t := range slices.Sorted(maps.Keys(g.types)) {
		out = append(out, e.index(t, g.gen))
	}
	return out
}

// state is every generation of this deployment's the cluster holds, oldest
// first.
type state struct {
	gens []*generation
}

// live is every generation a write reaches: the one that answers, and one
// being filled. A marker that carries neither alias is a generation a Begin
// is removing, or one whose removal stopped after its indexes went; writing
// to it would make its indexes again for nobody.
func (s state) live() []*generation {
	out := []*generation{}
	for _, g := range s.gens {
		if g.marked && (g.answers || g.filling) {
			out = append(out, g)
		}
	}
	return out
}

// answer is the generation that answers, or nil.
func (s state) answer() *generation {
	for _, g := range s.gens {
		if g.answers {
			return g
		}
	}
	return nil
}

func (s state) of(gen string) *generation {
	for _, g := range s.gens {
		if g.gen == gen {
			return g
		}
	}
	return nil
}

// list reads every index of this deployment's and the aliases on each, in one
// request: what each Write does as it begins, so that a generation begun a
// moment before -- in any process -- is one it writes to.
//
// Asked of `P-*` and of nothing wider: an account narrowed to this
// deployment's indexes is allowed that, and needs no permission on the
// cluster's state to be told it.
func (e *Engine) list(ctx context.Context) (state, error) {
	v := map[string]struct {
		Aliases map[string]json.RawMessage `json:"aliases"`
	}{}
	if err := e.c.call(ctx, "GET", "/"+url.PathEscape(e.prefix)+"-*/_alias", nil, &v); err != nil {
		if isStatus(err, 404) {
			return state{}, nil
		}
		return state{}, err
	}

	by := map[string]*generation{}
	get := func(gen string) *generation {
		g, ok := by[gen]
		if !ok {
			g = &generation{gen: gen, types: map[string]bool{}}
			by[gen] = g
		}
		return g
	}
	head := e.prefix + "-"
	for name, x := range v {
		rest, ok := strings.CutPrefix(name, head)
		if !ok {
			continue
		}
		_, answers := x.Aliases[e.answering()]
		_, filling := x.Aliases[e.filling()]
		if gen, ok := strings.CutPrefix(rest, "_"); ok {
			if !genName.MatchString(gen) {
				continue
			}
			g := get(gen)
			g.marked = true
			g.answers = answers
			g.filling = filling
			continue
		}
		typ, gen, ok := cutLast(rest, "-")
		if !ok || !typeName.MatchString(typ) || !genName.MatchString(gen) {
			continue
		}
		get(gen).types[typ] = answers
	}

	s := state{}
	for _, gen := range slices.Sorted(maps.Keys(by)) {
		s.gens = append(s.gens, by[gen])
	}
	return s, nil
}

func cutLast(s, sep string) (string, string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+len(sep):], true
}

// drop removes indexes by name, a few at a time so that a URL stays short. One
// already gone is not an error.
func (e *Engine) drop(ctx context.Context, names []string) error {
	for part := range slices.Chunk(names, 32) {
		escaped := make([]string, len(part))
		for i, v := range part {
			escaped[i] = url.PathEscape(v)
		}
		err := e.c.call(ctx, "DELETE", "/"+strings.Join(escaped, ",")+"?ignore_unavailable=true", nil, nil)
		if err != nil && !isStatus(err, 404) {
			return fmt.Errorf("remove %s: %w", strings.Join(part, ", "), err)
		}
	}
	return nil
}
