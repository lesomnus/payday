package searchopensearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
)

// beginWait bounds how long Begin waits for a new index's shard: a cluster
// that cannot allocate one in that long has no room for it, which is an error
// a reindex is tried again after, not a wait with no end.
const beginWait = 2 * time.Minute

// IndexState is the generation that answers, as [search.Reindexer] says it:
// Exists when there is one, Shape what its Begin was told, and Filling when
// any other generation of this deployment's is there -- one being filled, or
// what a fill that stopped left.
//
// A generation that neither answers nor is being filled -- one a Swap put out
// and could not remove, or a Begin was removing when it stopped -- is nobody's
// and holds documents nobody will read; it is removed here first, as by a
// Swap (see [Engine.sweep]), and answered as Filling only if that fails. Left
// to the next Begin, it would read as a fill that stopped part way, and the
// loop would hold every removal's second write until somebody reindexed.
//
// A generation made by a build whose mapping is not this one's ([mappingVersion])
// answers a Shape that is not the one it was told, with the mapping it was made
// with after it: payday compares it with its own and makes the index again, as
// it would for a schema that changed, since such an index holds documents this
// build would not find the same way.
func (e *Engine) IndexState(ctx context.Context) (search.IndexState, error) {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	s, err := e.list(ctx)
	if err != nil {
		return search.IndexState{}, err
	}
	s = e.sweep(ctx, s, "")
	st := search.IndexState{}
	var a *generation
	for _, g := range s.gens {
		switch {
		case !g.answers:
			st.Filling = true
		case a != nil:
			return st, fmt.Errorf("searchopensearch: two generations answer, %s and %s; a reindex leaves one", a.gen, g.gen)
		default:
			a = g
		}
	}
	if a == nil {
		return st, nil
	}

	v := map[string]struct {
		Mappings struct {
			Meta struct {
				Payday struct {
					Shape   string `json:"shape"`
					Mapping int    `json:"mapping"`
				} `json:"payday"`
			} `json:"_meta"`
		} `json:"mappings"`
	}{}
	name := e.marker(a.gen)
	if err := e.c.call(ctx, "GET", "/"+url.PathEscape(name)+"/_mapping", nil, &v); err != nil {
		return st, err
	}
	m := v[name].Mappings.Meta.Payday
	st.Exists, st.Shape = true, m.Shape
	if m.Mapping != mappingVersion {
		st.Shape = fmt.Sprintf("%s (searchopensearch mapping %d; this build's is %d)", m.Shape, m.Mapping, mappingVersion)
	}
	return st, nil
}

// Begin makes a new generation beside the one that answers: first it removes
// every other generation there is -- what a fill that stopped part way left,
// in this process or another, or one another fill is still filling -- then
// makes the new one's marker, with `shape` in it and the alias
// [Engine.filling] on it, and an empty index of each type the one that answers
// has, and answers once their shards can take a write (bounded by
// [beginWait]). Every [Engine.Write] that begins after it answers lists the
// marker and writes to the new generation as well; see there.
//
// One fill at a time, which payday keeps where it has a lease
// ([search.Indexer.Reindex]); where it has none, a second Begin removes the
// first's generation, whose Write and Swap then fail, and a generation the
// first swapped in after this listed it is left to answer ([Engine.besides]).
func (e *Engine) Begin(ctx context.Context, shape string) (search.Fill, error) {
	ctx, cancel := context.WithTimeout(ctx, beginWait)
	defer cancel()

	s, err := e.besides(ctx)
	if err != nil {
		return nil, fmt.Errorf("searchopensearch: remove the indexes beside the one that answers: %w", err)
	}
	a := s.answer()
	last := ""
	for _, g := range s.gens {
		last = max(last, g.gen)
	}

	// Later than every generation there is, whatever this host's clock says:
	// the order of generations is only ever read to list them, but a new one
	// named as an old one would be one.
	gen := genOf(time.Now())
	if gen <= last {
		n, _ := strconv.ParseUint(last, 10, 64)
		gen = fmt.Sprintf("%020d", n+1)
	}

	body, err := e.body(shape, true, []string{e.filling()})
	if err != nil {
		return nil, err
	}
	if _, err := e.create(ctx, e.marker(gen), body); err != nil {
		return nil, err
	}
	f := &fill{e: e, gen: gen}
	if a != nil {
		for _, typ := range slices.Sorted(maps.Keys(a.types)) {
			body, err := e.body("", false, []string{writer(e.index(typ, gen))})
			if err != nil {
				return nil, err
			}
			if _, err := e.create(ctx, e.index(typ, gen), body); err != nil {
				_ = f.Abandon(context.WithoutCancel(ctx))
				return nil, err
			}
		}
	}
	return f, nil
}

// besides removes every generation but the one that answers, and answers the
// state it acted on.
//
// What it removes, it removes in one request of aliases: the alias
// [Engine.filling] taken off the marker of each fill's generation, required to
// be there, and every index of those generations but their markers
// (`remove_index`); a marker goes after, in a request of its own, as the
// cluster refuses an alias taken off an index the same request removes. A Swap
// of one of them that came first has taken the alias off already, and the
// request fails whole and removes nothing: listed again, that generation
// answers and is left. One whose marker carries neither alias -- one whose
// removal stopped before its marker went -- cannot be swapped in, since Swap
// requires the alias too, and is removed outright.
//
// A generation removed by something else between the list and the request
// fails it as well; either way it is listed again and tried, a few times.
func (e *Engine) besides(ctx context.Context) (state, error) {
	for try := 1; ; try++ {
		s, err := e.list(ctx)
		if err != nil {
			return s, err
		}
		actions := []any{}
		markers := []string{}
		for _, g := range s.gens {
			if g.answers {
				continue
			}
			names := g.names(e)
			if g.filling {
				actions = append(actions, map[string]any{"remove": map[string]any{
					"index": e.marker(g.gen), "alias": e.filling(), "must_exist": true,
				}})
				markers = append(markers, names[0])
				names = names[1:]
			}
			for _, n := range names {
				actions = append(actions, map[string]any{"remove_index": map[string]any{"index": n}})
			}
		}
		if len(actions) == 0 {
			return s, nil
		}
		err = e.c.call(ctx, "POST", "/_aliases", map[string]any{"actions": actions}, nil)
		switch {
		case err == nil:
			// Swapped in by nobody from here: a marker without the alias
			// is no fill's ([fill.Swap]), and no Write's ([state.live]).
			return s, e.drop(ctx, markers)
		case try < 5 && (isStatus(err, 404) || isStatus(err, 400)):
			// The alias gone, or an index: another Swap, Begin or
			// RemoveIndexes acted since the list. (A required alias that is
			// missing when the cluster applies the request is a 400, one
			// missing when it reads it a 404.)
			continue
		default:
			return s, err
		}
	}
}

// fill is a generation being filled: [Engine.Begin]'s.
type fill struct {
	e   *Engine
	gen string
}

// Write writes `ops` to the new generation alone, at their versions, as
// [Engine.Write] does, without waiting for them to be found: nothing searches
// a generation before it is swapped in, and Swap makes what it holds found
// first. A generation that is not there any more is an error.
func (f *fill) Write(ctx context.Context, ops []search.Op) error {
	ctx, cancel := f.e.c.bound(ctx)
	defer cancel()
	if len(ops) == 0 {
		return nil
	}
	if err := check(ops); err != nil {
		return err
	}
	s, err := f.e.list(ctx)
	if err != nil {
		return err
	}
	g := s.of(f.gen)
	if g == nil || !g.filling {
		return errGone
	}
	return f.e.write(ctx, s, []*generation{g}, ops, "false", false)
}

// Swap makes the new generation the one that answers, in one request that
// moves every alias Find and an operator read -- `P-_answering` and each
// type's -- off the old generation's indexes and onto the new one's, so that a
// search answers from the old or from the new and never from neither, and
// takes [Engine.filling] off its marker. Each alias it takes off is required
// to be there: a generation another Begin removed, or is removing, is not
// swapped in, and neither is one in place of an old one another Swap already
// replaced. Then it removes the old generation, and every other that neither
// answers nor is being filled ([Engine.sweep]), and no other: a generation
// begun meanwhile is another fill's.
//
// An error is answered only while the old generation still answers. Once the
// aliases are moved what is left is to remove the old one, and a failure there
// is a generation left beside the one that answers, with what it holds: said
// in the log, and removed by the next [Engine.IndexState] -- which the loop
// asks at least once a minute while removals wait -- or Begin, or Swap. An
// error, here, would be read as "the old one still answers" and the new one
// abandoned -- which answers.
//
// The aliases are moved in one request of the cluster's, which the cluster
// manager applies whole or not at all, and one at a time with every other:
// each alias it takes off is required to be there (`must_exist`), so of this
// and a Begin, an Abandon or another Swap acting on the same generation, the
// second fails and changes nothing. Its answer lost, the request may still be
// applied after: see [fill.Abandon] for why that leaves something answering.
func (f *fill) Swap(ctx context.Context) error {
	e := f.e
	bounded, cancel := e.c.bound(ctx)
	defer cancel()
	ctx = bounded
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	g := s.of(f.gen)
	if g == nil || !g.filling {
		return errGone
	}
	names := g.names(e)
	if err := e.c.call(ctx, "POST", "/"+escapeAll(names)+"/_refresh", nil, nil); err != nil {
		return fmt.Errorf("searchopensearch: make what the new index holds found: %w", err)
	}

	actions := []any{map[string]any{"remove": map[string]any{"index": e.marker(g.gen), "alias": e.filling(), "must_exist": true}}}
	old := s.answer()
	if old != nil && old != g {
		actions = append(actions, map[string]any{"remove": map[string]any{"index": e.marker(old.gen), "alias": e.answering(), "must_exist": true}})
		for _, typ := range slices.Sorted(maps.Keys(old.types)) {
			if !old.types[typ] {
				continue
			}
			ix := e.index(typ, old.gen)
			actions = append(actions,
				map[string]any{"remove": map[string]any{"index": ix, "alias": e.answering()}},
				map[string]any{"remove": map[string]any{"index": ix, "alias": e.typeAlias(typ)}},
			)
		}
	}
	actions = append(actions, map[string]any{"add": map[string]any{"index": e.marker(g.gen), "alias": e.answering()}})
	for _, typ := range slices.Sorted(maps.Keys(g.types)) {
		ix := e.index(typ, g.gen)
		actions = append(actions,
			map[string]any{"add": map[string]any{"index": ix, "alias": e.answering()}},
			map[string]any{"add": map[string]any{"index": ix, "alias": e.typeAlias(typ)}},
		)
	}
	if err := e.c.call(ctx, "POST", "/_aliases", map[string]any{"actions": actions}, nil); err != nil {
		// An answer lost on the way back is a swap that may have been made:
		// the cluster says which.
		s, lerr := e.list(context.WithoutCancel(ctx))
		if lerr != nil || s.answer() == nil || s.answer().gen != g.gen {
			return fmt.Errorf("searchopensearch: swap the new index in: %w", err)
		}
	}

	// From here the new generation answers, and nothing is an error. An index
	// of a type a write made while the aliases were moved is given them, if
	// the write did not -- and if not here, by the next Write; see
	// [Engine.heal].
	ctx, cancel = e.c.bound(context.WithoutCancel(ctx))
	defer cancel()
	s, err = e.list(ctx)
	if err != nil {
		e.log.WarnContext(ctx, "searchopensearch: a new index was swapped in, and the one it replaced could not be listed to be removed; the next search status, Begin or Swap removes it",
			slog.String("index", e.prefix), slog.String("error", err.Error()))
		return nil
	}
	_ = e.heal(ctx, s)
	e.sweep(ctx, s, g.gen)
	return nil
}

// sweep removes every generation of `s` that neither answers nor is being
// filled but `keep`, and answers `s` without them, or with them when they
// could not be removed, which it says in the log.
//
// Such a generation is nobody's: the one a Swap put out, a fill's whose Begin
// or Abandon took its alias off and stopped before its indexes went, or an
// index made by a Write after its generation's marker was removed. None is
// written to ([state.live]) and none answers, so nothing reads what they hold,
// and nothing will remove them but a Begin, or this. A fill begun meanwhile
// in another process carries [Engine.filling] from the request that made its
// marker, and a generation swapped in meanwhile carries [Engine.answering], so
// neither is one of these: the one list that `s` is, is one state of the
// cluster's.
//
// Called by Swap, for the generation it put out, and by IndexState, which the
// loop and `search status` ask: a Swap whose removal failed -- a node that
// blinked, a context that ended -- leaves stored data that the next of those
// removes. Its failing is not the caller's error: the index that answers is
// right either way. It is said in the log, which is all that could be done
// about it here.
func (e *Engine) sweep(ctx context.Context, s state, keep string) state {
	names := []string{}
	kept := state{}
	for _, g := range s.gens {
		if g.gen == keep || g.answers || g.filling {
			kept.gens = append(kept.gens, g)
			continue
		}
		names = append(names, g.names(e)...)
	}
	if len(names) == 0 {
		return s
	}
	if err := e.drop(ctx, names); err != nil {
		e.log.WarnContext(ctx, "searchopensearch: indexes that neither answer nor are being filled were left behind, with what they hold; the next search status, Begin or Swap removes them",
			slog.Any("indexes", names), slog.String("error", err.Error()))
		return s
	}
	return kept
}

// Abandon removes the new generation, unless it answers: a Swap whose answer
// was an error may have moved the aliases all the same, and a generation that
// answers is not a fill's to remove.
//
// As [Engine.besides] removes one: [Engine.filling] taken off its marker,
// required to be there, in the request that removes its indexes, and the
// marker after. A Swap's answer lost on the way back is a request the cluster
// may not have applied yet -- waiting in the cluster manager's queue -- when
// Swap lists the aliases again, finds the old generation answering, and
// answers an error; and an Abandon that listed the same and then deleted the
// new generation outright could do so just after that request was applied,
// leaving nothing to answer. The cluster manager applies requests of aliases
// one at a time, each whole or not at all, and both this and the Swap's
// require the alias on the marker: whichever is applied second fails and
// changes nothing. So the late Swap either answers -- and this, listing
// again, leaves it -- or is refused, and the old generation answers.
func (f *fill) Abandon(ctx context.Context) error {
	e := f.e
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	for try := 1; ; try++ {
		s, err := e.list(ctx)
		if err != nil {
			return err
		}
		g := s.of(f.gen)
		switch {
		case g == nil || g.answers:
			return nil
		case !g.filling:
			// Being removed already, by a Begin or an Abandon that stopped
			// before its marker went: nobody can swap it in.
			return e.drop(ctx, g.names(e))
		}
		actions := []any{map[string]any{"remove": map[string]any{"index": e.marker(g.gen), "alias": e.filling(), "must_exist": true}}}
		for _, typ := range slices.Sorted(maps.Keys(g.types)) {
			actions = append(actions, map[string]any{"remove_index": map[string]any{"index": e.index(typ, g.gen)}})
		}
		err = e.c.call(ctx, "POST", "/_aliases", map[string]any{"actions": actions}, nil)
		switch {
		case err == nil:
			return e.drop(ctx, []string{e.marker(g.gen)})
		case try < 5 && (isStatus(err, 404) || isStatus(err, 400)):
			// The alias gone, or an index: a Swap or a Begin acted since
			// the list. Listed again, it says which.
			continue
		default:
			return err
		}
	}
}

// Count is how many documents of each type the generation that answers holds,
// tombstones left out: one search, aggregated by type, which counts nothing a
// caller is answered.
//
// A search counts what was last refreshed, so a count can be a second behind
// the writes; it is not refreshed first, since nothing is decided by it --
// `search status` shows it beside the rows -- and a refresh of every index for
// a number shown to an operator is a cost to every search meanwhile.
func (e *Engine) Count(ctx context.Context) (map[string]int, error) {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	var v struct {
		Aggs struct {
			Types struct {
				Buckets []struct {
					Key   string `json:"key"`
					Count int    `json:"doc_count"`
				} `json:"buckets"`
			} `json:"types"`
		} `json:"aggregations"`
	}
	q := map[string]any{
		"size":             0,
		"track_total_hits": false,
		"query":            map[string]any{"bool": map[string]any{"must_not": []any{removed()}}},
		"aggs":             map[string]any{"types": map[string]any{"terms": map[string]any{"field": "type", "size": 10000}}},
	}
	if err := e.c.call(ctx, "POST", "/"+url.PathEscape(e.answering())+"/_search", q, &v); err != nil {
		if isStatus(err, 404) {
			return nil, fmt.Errorf("%w: %w", search.ErrNoIndex, err)
		}
		return nil, err
	}
	out := map[string]int{}
	for _, b := range v.Aggs.Types.Buckets {
		out[b.Key] = b.Count
	}
	return out, nil
}

// RemoveIndexes removes every index this deployment made -- every generation,
// whatever it holds -- and the aliases go with them. What is listed is what
// parses as this deployment's ([Engine.list]), never another's that shares
// the prefix's start.
func (e *Engine) RemoveIndexes(ctx context.Context) error {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	names := []string{}
	for _, g := range s.gens {
		names = append(names, g.names(e)...)
	}
	return e.drop(ctx, names)
}

// RemoveTenant takes out every document of `tenant`, its tombstones included,
// from every generation there is: what was held of the tenant is forgotten, so
// that a tenant put back is written again at the versions its rows carry.
//
// Found a thousand at a time and deleted in bulk, rather than with
// `_delete_by_query`, whose scroll the security plugin counts as a permission
// on the cluster. The documents are found by a search, which sees what was
// last refreshed, so every index is refreshed first: a fill's puts, which do
// not wait for a refresh, are found and taken out with the rest. A write that
// lands after that refresh began after this did, and is not this call's.
//
// # A delete's version, forgotten at once
//
// OpenSearch remembers a deleted document's version, and refuses a put older
// than it, while the node's clock has not moved on by `index.gc_deletes` since
// the delete -- and the clock it reads is one it updates every 200
// milliseconds (`thread_pool.estimated_time_interval`). Set to nothing, as it
// once was, the window was not nothing: a put that landed in the same tick as
// the delete was refused, and a tenant put back the moment it was taken out --
// by a fast client next to the node -- lost every row so put until each was
// written again. These indexes set `gc_deletes` to -1ms, the least the
// cluster takes, which forgets a delete's version within the tick it is made
// in. Nothing here reads a delete's version: a removal is a tombstone, and the
// only deletes are this method's, of what is meant to be forgotten.
//
// # A tombstone with no tenant
//
// A tombstone keeps the tenant of what it replaced ([Engine.Write]), and is
// taken out with it. One that replaced nothing has none, and stays: a removal
// written to an index that held nothing of its row -- a fill's index that had
// not been written the row yet, which a fill whose row was erased as it read
// never writes. If its tenant is taken out and put back with that row at a
// version older than the removal, the row's put is refused as older, and the
// row is not found until it is written again or the index made again. What
// stays is a type, an identifier and a version, and nothing of the row. An
// operator who restores a tenant reindexes after (docs/guide/search.md).
func (e *Engine) RemoveTenant(ctx context.Context, tenant pdid.Id) error {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	names := []string{}
	for _, g := range s.gens {
		for _, typ := range slices.Sorted(maps.Keys(g.types)) {
			names = append(names, e.index(typ, g.gen))
		}
	}
	if len(names) == 0 {
		return nil
	}
	path := "/" + escapeAll(names)

	// What a fill wrote is found once it is refreshed, which a fill's writes
	// do not wait for; refreshed first, so that the tenant's documents a fill
	// wrote before this began are found and taken out with the rest.
	if err := e.c.call(ctx, "POST", path+"/_refresh?ignore_unavailable=true", nil, nil); err != nil {
		return err
	}
	q := map[string]any{
		"size":             1000,
		"_source":          false,
		"track_total_hits": false,
		"query":            map[string]any{"bool": map[string]any{"filter": []any{term("tenant", search.ID(tenant))}}},
	}
	path += "/_search?ignore_unavailable=true"
	for {
		var v struct {
			Hits struct {
				Hits []struct {
					Index string `json:"_index"`
					Id    string `json:"_id"`
				} `json:"hits"`
			} `json:"hits"`
		}
		if err := e.c.call(ctx, "POST", path, q, &v); err != nil {
			return err
		}
		if len(v.Hits.Hits) == 0 {
			return nil
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		for _, h := range v.Hits.Hits {
			if err := enc.Encode(map[string]any{"delete": map[string]any{"_index": h.Index, "_id": h.Id}}); err != nil {
				return err
			}
		}
		// Refreshed, so that the next search does not find what was just
		// deleted, and the deletes' versions are forgotten.
		var r struct {
			Errors bool `json:"errors"`
		}
		if err := e.c.do(ctx, "POST", "/_bulk?refresh=true&timeout="+bulkTimeout(ctx), b.Bytes(), "application/x-ndjson", &r); err != nil {
			return err
		}
		if r.Errors {
			return errors.New("searchopensearch: some of a tenant's documents were not deleted")
		}
	}
}

func escapeAll(names []string) string {
	out := make([]string, len(names))
	for i, v := range names {
		out[i] = url.PathEscape(v)
	}
	return strings.Join(out, ",")
}
