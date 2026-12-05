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
// replaced. Then it removes the old generation, and any index left with no
// marker, and no other: a generation begun meanwhile is another fill's.
//
// An error is answered only while the old generation still answers. Once the
// aliases are moved what is left is to remove the old one, and a failure there
// is a generation left beside the one that answers: [Engine.IndexState] says
// so, and the next Begin removes it. An error, here, would be read as "the old
// one still answers" and the new one abandoned -- which answers.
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
	// the write did not; see [Engine.heal].
	ctx, cancel = e.c.bound(context.WithoutCancel(ctx))
	defer cancel()
	s, err = e.list(ctx)
	if err != nil {
		return nil
	}
	_ = e.heal(ctx, s)
	left := []string{}
	for _, x := range s.gens {
		if x.gen == g.gen {
			continue
		}
		if (old != nil && x.gen == old.gen) || !x.marked {
			left = append(left, x.names(e)...)
		}
	}
	_ = e.drop(ctx, left)
	return nil
}

// Abandon removes the new generation, unless it answers: a Swap whose answer
// was an error may have moved the aliases all the same, and a generation that
// answers is not a fill's to remove.
func (f *fill) Abandon(ctx context.Context) error {
	ctx, cancel := f.e.c.bound(ctx)
	defer cancel()
	s, err := f.e.list(ctx)
	if err != nil {
		return err
	}
	g := s.of(f.gen)
	if g == nil || g.answers {
		return nil
	}
	return f.e.drop(ctx, g.names(f.e))
}

// Count is how many documents of each type the generation that answers holds,
// tombstones left out: one search, aggregated by type, which counts nothing a
// caller is answered.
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
// on the cluster. A delete is remembered by OpenSearch for `index.gc_deletes`,
// which these indexes set to nothing -- a removal is a tombstone here, and
// nothing reads a delete's version -- so a put of the tenant's back at an older
// version is taken at once.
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
