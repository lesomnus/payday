package searchopensearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"sync"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// Write applies `ops` to every live generation -- the one that answers, and
// one being filled beside it ([state.live]) -- as the cluster lists them when
// it begins, in one bulk request, and answers once what it wrote can be found
// (`refresh=wait_for`, a second at most; or `refresh=true`, at once, with
// [Config.ForceRefresh]): a call's own writes are put in the
// index before the call answers ([search.Fresh]), and a search right after
// must find them. With no generation it writes nothing, and that is not an
// error.
//
// # Versions
//
// Every write carries its version ([version]) as OpenSearch's external
// version, `external_gte`: a write older than what an index holds of its row
// is refused by the index, which is not an error here -- the newer stays --
// and of two of one version the later is kept.
//
// A removal is not a delete. OpenSearch remembers a deleted document's version
// for `index.gc_deletes`, sixty seconds, and in memory -- a node that restarts
// forgets it sooner -- after which a put older than the removal, still on its
// way, would bring the row back. So a removal is a document of its own, a
// tombstone, put at the removal's version like any other write: it says the
// row is removed, Find and Count pass it over, and a put older than it is
// refused for as long as the tombstone is there. That is until the index is
// made again, which leaves out rows that are gone, or until its tenant is
// removed whole ([Engine.RemoveTenant]).
//
// A tombstone keeps the tenant of the document it replaces, so that removing
// the tenant forgets it: of a put earlier in the same call, or else of what
// the index holds of the row as the call writes, read by identifier
// ([Engine.tenantsOf]) -- a read that sees every write the index has taken,
// found by a search yet or not. One of a row the index holds nothing of has
// no tenant, and is forgotten only when the index is made again; see
// [Engine.RemoveTenant] for when that is and what it costs.
//
// # Which generations, and why that is enough
//
// The set of generations is read by each Write as it begins and not kept from
// one Write to the next, so every Write that begins after [Engine.Begin]
// answered -- in this process or any other, since what is read is the
// cluster's own list of indexes -- finds the marker Begin made before it
// answered, and writes to that generation too. An index of a type the
// generation has none of yet is made here, first. The index a write names is
// an alias of exactly that index, with `require_alias`: one removed since it
// was listed -- swapped out, abandoned -- is refused for this write rather
// than made again empty, and a write to a generation that is gone is a write
// to nothing that needs it. So with every index removed under a running
// server, a Write makes none: the loop finds no index within a minute and
// makes one from the rows.
//
// # Within a minute, or not at all
//
// The whole call is bounded by its context, or by the configured timeout
// where the context sets no deadline ([client.bound]), every node it tries
// included; and the bulk request tells the cluster how long it may wait for a
// shard ([bulkTimeout]). What it cannot bound is a bulk the cluster has begun
// to apply when the context ends: OpenSearch does not cancel a write a client
// stopped waiting for. A bulk a node has taken -- in its write queue, or
// being applied -- lands when the node gets to it, which is the cluster's
// load and not anything a client can bound.
func (e *Engine) Write(ctx context.Context, ops []search.Op) error {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	if len(ops) == 0 {
		return nil
	}
	if err := check(ops); err != nil {
		return err
	}
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	return e.write(ctx, s, s.live(), ops, e.refresh, true)
}

// check refuses what no caller hands an engine: a document with no type or no
// identifier, a type that is not one, a line at no field, or an identifier's
// line that is not the identifier. A program put together wrong, said rather
// than written as something else.
func check(ops []search.Op) error {
	for i, op := range ops {
		d := op.Doc
		switch {
		case !typeName.MatchString(d.Type):
			return fmt.Errorf("searchopensearch: op %d of %d: %q is not a type (lower-case letters and digits)", i, len(ops), d.Type)
		case d.ID.IsZero():
			return fmt.Errorf("searchopensearch: op %d of %d, of %s: no identifier", i, len(ops), d.Type)
		case op.Remove:
			continue
		}
		entries := 0
		for _, l := range d.Lines {
			switch {
			case l.Field <= 0:
				return fmt.Errorf("searchopensearch: op %d of %d, of %s %s: a line at field %d, which is no field", i, len(ops), d.Type, d.ID, l.Field)
			case l.Field == search.IDField && (l.Key != "" || l.Text != search.ID(d.ID)):
				return fmt.Errorf("searchopensearch: op %d of %d, of %s %s: the identifier's line is not its identifier", i, len(ops), d.Type, d.ID)
			case l.Key != "":
				entries++
			}
		}
		if entries > maxEntries {
			return fmt.Errorf("searchopensearch: %s %s has %d map entries to search, more than the %d one OpenSearch document holds (index.mapping.nested_objects.limit); it is not indexed, and keeps whatever document it had", d.Type, d.ID, entries, maxEntries)
		}
	}
	return nil
}

// maxEntries is how many map entries one document holds: each is a nested
// document of its own, and OpenSearch refuses a document with more than
// `index.mapping.nested_objects.limit` of them, 10,000 unless an index says
// otherwise, which these do not.
//
// A row with more is refused here, whole, rather than indexed with the first
// 10,000 of its entries. Cut, it would be found by most of its entries and not
// at all by the rest, and nothing would say so: a literal search that
// [search.Match] says matches it would leave it out, against the contract,
// and neither the caller, nor `search status`, nor this adapter -- which logs
// nothing -- would tell. Refused, it is the loop's row that fails by itself:
// put off and counted, which `search status` shows as lines put off, with the
// error in the loop's log. What it costs is the row not found by its new
// values until it has fewer entries -- the document it had, if any, stays,
// and a literal search reads every row back and drops what no longer matches
// -- and an operator who looks is told which row and why.
//
// Checked here, and not left to the cluster, so that it is said in a sentence
// that names the row and the limit, and so that the rest of the call is not
// written beside a refusal the loop then tries again row by row.
const maxEntries = 10_000

// write writes `ops` to the generations `to`, of state `s`. `refresh` is how
// long the bulk request waits for what it wrote to be found; `goneOK` says a
// generation removed since `s` was read is nobody's loss, which is so for an
// [Engine.Write] and not for a fill's.
func (e *Engine) write(ctx context.Context, s state, to []*generation, ops []search.Op, refresh string, goneOK bool) error {
	if len(to) == 0 {
		return nil
	}

	types := map[string]bool{}
	for _, op := range ops {
		types[op.Doc.Type] = true
	}
	made := false
	for _, g := range to {
		for _, typ := range slices.Sorted(maps.Keys(types)) {
			if _, ok := g.types[typ]; ok {
				continue
			}
			aliases := []string{writer(e.index(typ, g.gen))}
			if g.answers {
				aliases = append(aliases, e.answering(), e.typeAlias(typ))
			}
			body, err := e.body("", false, aliases)
			if err != nil {
				return err
			}
			if _, err := e.create(ctx, e.index(typ, g.gen), body); err != nil {
				return err
			}
			made = true
		}
	}
	if made {
		// Listed again, for two things that can have happened since: the
		// generation was swapped in while its index was made, which is then
		// given the aliases of the one that answers here, if the swap did not
		// see it; or it was removed, and the index just made is nobody's.
		var err error
		if s, err = e.list(ctx); err != nil {
			return err
		}
		kept := []*generation{}
		for _, g := range to {
			now := s.of(g.gen)
			if now == nil || !(now.answers || now.filling) {
				if now != nil {
					// Not this call's error, which wrote nothing of it: left,
					// it is nobody's, and [Engine.sweep] removes it.
					_ = e.drop(ctx, now.names(e))
				}
				if goneOK {
					continue
				}
				return errGone
			}
			kept = append(kept, now)
		}
		to = kept
	}
	if err := e.heal(ctx, s); err != nil {
		return err
	}

	// What each removal's tombstone keeps: the tenant of what it replaces.
	tenants := map[string]map[int]string{}
	for _, g := range to {
		v, err := e.tenantsOf(ctx, g, ops)
		if err != nil {
			return err
		}
		tenants[g.gen] = v
	}

	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	n := 0
	for i, op := range ops {
		v, err := version(op.Doc.Version)
		if err != nil {
			return fmt.Errorf("searchopensearch: %s %s: %w", op.Doc.Type, op.Doc.ID, err)
		}
		id := search.ID(op.Doc.ID)
		for _, g := range to {
			meta := map[string]any{
				"_index":       writer(e.index(op.Doc.Type, g.gen)),
				"_id":          id,
				"version":      v,
				"version_type": "external_gte",
			}
			if err := enc.Encode(map[string]any{"index": meta}); err != nil {
				return err
			}
			var d map[string]any
			if op.Remove {
				d = tombstone(op.Doc, tenants[g.gen][i])
			} else {
				d = doc(op.Doc)
			}
			if err := enc.Encode(d); err != nil {
				return err
			}
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return e.bulk(ctx, b.Bytes(), n, refresh, goneOK)
}

// errGone is a fill's write to a generation that is not there any more.
var errGone = errors.New("searchopensearch: this index is not being filled any more: it was swapped in, abandoned, or removed by another Begin")

// heal gives every index of the generation that answers the aliases of one
// that answers, where it has not got them: an index of a type made by a write
// while the generation was being swapped in, which neither the write nor the
// swap saw the other do. Each looks again after it acts, so one of the two
// sees it -- see [fill.Swap] -- and every Write after looks too.
//
// Only while the generation still answers. `s` was listed before, and a Swap
// can have put the generation out since -- moving the aliases off the indexes
// that had them, and not off this one, which had none -- and an index of a
// generation put out given `P-_answering` would answer beside the new one,
// with what it held when it was put out. So the request first takes
// `P-_answering` off the generation's marker, required to be there, and puts
// it back: in one request, applied whole, so the marker is never without it,
// and refused whole when a Swap took it off first. A refusal is no error:
// there is nothing of that generation to heal, and nothing it held answers.
func (e *Engine) heal(ctx context.Context, s state) error {
	g := s.answer()
	if g == nil {
		return nil
	}
	actions := []any{
		map[string]any{"remove": map[string]any{"index": e.marker(g.gen), "alias": e.answering(), "must_exist": true}},
		map[string]any{"add": map[string]any{"index": e.marker(g.gen), "alias": e.answering()}},
	}
	healed := false
	for _, typ := range slices.Sorted(maps.Keys(g.types)) {
		if g.types[typ] {
			continue
		}
		ix := e.index(typ, g.gen)
		actions = append(actions,
			map[string]any{"add": map[string]any{"index": ix, "alias": e.answering()}},
			map[string]any{"add": map[string]any{"index": ix, "alias": e.typeAlias(typ)}},
		)
		healed = true
	}
	if !healed {
		return nil
	}
	err := e.c.call(ctx, "POST", "/_aliases", map[string]any{"actions": actions}, nil)
	switch {
	case err == nil:
	case isStatus(err, 404) || isStatus(err, 400):
		// The generation put out since it was listed, or its index
		// removed: nothing of it to heal.
	default:
		return fmt.Errorf("give the indexes of the generation that answers their aliases: %w", err)
	}
	return nil
}

// tenantsOf is, for each removal in `ops` by its place there, the tenant its
// tombstone in generation `g` keeps: that of the last put of its row before
// it in `ops`, and of a removal with none, that of what `g` holds of the row as
// this call writes -- a document or another tombstone.
//
// What `g` holds is read by identifier, one GET of the document's tenant
// alone for each row, and not by a search. A GET is real time: it answers the
// last write the index took of the row, refreshed or not, where a search
// answers what the last refresh made searchable, up to a second after a put
// was taken -- a fill's put, which waits for no refresh, and a Write's in
// another process still waiting for its own. A tombstone written in that
// second had no tenant, so [Engine.RemoveTenant] left it, and the tenant put
// back had that row's put refused as older until the row was written again.
//
// Not `_mget`, one request for every row, which the security plugin counts as
// a permission on the cluster -- the role the guide gives would have to name
// it beside bulk writes. A GET is a permission on the index, which the role has
// already. So a removal costs a GET per generation it is written to: a batch
// of the loop's (256 lines) with every line a removal, beside a fill, is 512,
// sent [gets] at a time.
func (e *Engine) tenantsOf(ctx context.Context, g *generation, ops []search.Op) (map[int]string, error) {
	type row struct{ typ, id string }
	seen := map[row]bool{}
	read := []row{}
	for _, op := range ops {
		r := row{op.Doc.Type, search.ID(op.Doc.ID)}
		if !seen[r] && op.Remove {
			read = append(read, r)
		}
		seen[r] = true
	}
	held := make([]string, len(read))
	errs := make([]error, len(read))
	sem := make(chan struct{}, gets)
	var wg sync.WaitGroup
	for i, r := range read {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			held[i], errs[i] = e.tenantOf(ctx, e.index(r.typ, g.gen), r.id)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("read the tenants of %d rows removed: %w", len(read), err)
	}

	tenant := map[row]string{}
	for i, r := range read {
		tenant[r] = held[i]
	}
	out := map[int]string{}
	for i, op := range ops {
		r := row{op.Doc.Type, search.ID(op.Doc.ID)}
		if op.Remove {
			out[i] = tenant[r]
		} else {
			// A row's tenant is the one it was made in; a put the index
			// refuses as older says it as well as the one it holds.
			tenant[r] = search.ID(op.Doc.Tenant)
		}
	}
	return out, nil
}

// gets is how many of [Engine.tenantsOf]'s reads are sent at once.
const gets = 16

// tenantOf is the tenant of what `index` holds of the row `id`, read in real
// time; empty when it holds nothing of it, or is not there.
func (e *Engine) tenantOf(ctx context.Context, index, id string) (string, error) {
	var v struct {
		Source struct {
			Tenant string `json:"tenant"`
		} `json:"_source"`
	}
	path := "/" + url.PathEscape(index) + "/_doc/" + url.PathEscape(id) + "?realtime=true&_source_includes=tenant"
	if err := e.c.call(ctx, "GET", path, nil, &v); err != nil {
		if isStatus(err, 404) {
			return "", nil
		}
		return "", err
	}
	return v.Source.Tenant, nil
}

// doc is what an index holds of `d`: its type, its tenant and its identifier,
// which every query is narrowed by, and a field for each field it has lines
// of, named by number -- `f<number>` for a string, `m<number>` for a map's
// entries, each `{k, t}`, and `id` for the identifier's line. The names are
// what the index's dynamic templates map, so an index needs nothing of an
// app's schema: a field added is a field mapped by the first document that
// has it, and a field renamed is the same number.
func doc(d search.Doc) map[string]any {
	v := map[string]any{
		"type":   d.Type,
		"tenant": search.ID(d.Tenant),
		"k":      search.ID(d.ID),
	}
	strs := map[int32][]string{}
	entries := map[int32][]map[string]string{}
	for _, l := range d.Lines {
		switch {
		case l.Field == search.IDField:
			v["id"] = l.Text
		case l.Key != "":
			entries[l.Field] = append(entries[l.Field], map[string]string{"k": l.Key, "t": l.Text})
		default:
			// A map's entry under the empty key is a line with no key,
			// and so a string's here, as it is to [search.Match]: matched
			// whatever keys a query names.
			strs[l.Field] = append(strs[l.Field], l.Text)
		}
	}
	for f, vs := range strs {
		v[stringField(f)] = vs
	}
	for f, vs := range entries {
		v[mapField(f)] = vs
	}
	return v
}

// tombstone is what an index holds of a row that was removed; see
// [Engine.Write].
func tombstone(d search.Doc, tenant string) map[string]any {
	v := map[string]any{
		"type":    d.Type,
		"k":       search.ID(d.ID),
		"removed": true,
	}
	if tenant != "" {
		v["tenant"] = tenant
	}
	return v
}

func stringField(n int32) string { return "f" + strconv.Itoa(int(n)) }
func mapField(n int32) string    { return "m" + strconv.Itoa(int(n)) }

// bulk sends one bulk request of `n` writes, and answers an error for any it
// refused but those it is meant to: an older version than the index holds,
// and -- when `goneOK` -- one to an index removed since it was listed.
func (e *Engine) bulk(ctx context.Context, body []byte, n int, refresh string, goneOK bool) error {
	var v struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			Id     string `json:"_id"`
			Index  string `json:"_index"`
			Status int    `json:"status"`
			Error  *struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"error"`
		} `json:"items"`
	}
	if err := e.c.do(ctx, "POST", "/_bulk?require_alias=true&refresh="+refresh+"&timeout="+bulkTimeout(ctx), body, "application/x-ndjson", &v); err != nil {
		return err
	}
	if !v.Errors {
		return nil
	}
	failed, first, gone := 0, "", false
	for _, item := range v.Items {
		for _, r := range item {
			switch {
			case r.Error == nil:
			case r.Status == 409 && r.Error.Type == "version_conflict_engine_exception":
			case r.Error.Type == "index_not_found_exception":
				gone = true
				if !goneOK {
					failed++
					if first == "" {
						first = fmt.Sprintf("%s %s: %s", r.Index, r.Id, r.Error.Reason)
					}
				}
			default:
				failed++
				if first == "" {
					first = fmt.Sprintf("%s %s: %d %s: %s", r.Index, r.Id, r.Status, r.Error.Type, r.Error.Reason)
				}
			}
		}
	}
	if failed > 0 {
		if gone && !goneOK {
			return fmt.Errorf("%w (%s)", errGone, first)
		}
		return fmt.Errorf("searchopensearch: %d of %d writes refused, the first %s", failed, n, first)
	}
	return nil
}

// idOf is the identifier a document's `_id` is.
func idOf(s string) (pdid.Id, bool) {
	var id pdid.Id
	if len(s) != 2*len(id) {
		return pdid.Nil, false
	}
	for i := range id {
		b, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return pdid.Nil, false
		}
		id[i] = byte(b)
	}
	return id, true
}
