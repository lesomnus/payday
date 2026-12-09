package searchopensearch

import (
	"context"
	"errors"
	"net/url"
	"time"
)

// Version is [version], for the tests.
func Version(t time.Time) (int64, error) { return version(t) }

// MappingVersion is [mappingVersion].
const MappingVersion = mappingVersion

// MadeWithMapping says the generation that answers was made with mapping `v`,
// as a build with another mapping would have made it.
func (e *Engine) MadeWithMapping(ctx context.Context, v int) error {
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	a := s.answer()
	if a == nil {
		return errors.New("no generation answers")
	}
	var m map[string]struct {
		Mappings struct {
			Meta map[string]map[string]any `json:"_meta"`
		} `json:"mappings"`
	}
	name := e.marker(a.gen)
	if err := e.c.call(ctx, "GET", "/"+url.PathEscape(name)+"/_mapping", nil, &m); err != nil {
		return err
	}
	meta := m[name].Mappings.Meta
	meta["payday"]["mapping"] = v
	return e.c.call(ctx, "PUT", "/"+url.PathEscape(name)+"/_mapping", map[string]any{"_meta": meta}, nil)
}

// Indexes is the name of every index of this deployment's, by generation.
func (e *Engine) Indexes(ctx context.Context) (map[string][]string, error) {
	s, err := e.list(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, g := range s.gens {
		out[g.gen] = g.names(e)
	}
	return out, nil
}

// Unaliased takes the aliases of the generation that answers off its index of
// `typ`, as a Write that made the index while the generation was being swapped
// in leaves it, until a Write or a Swap heals it.
func (e *Engine) Unaliased(ctx context.Context, typ string) error {
	s, err := e.list(ctx)
	if err != nil {
		return err
	}
	a := s.answer()
	if a == nil {
		return errors.New("no generation answers")
	}
	ix := e.index(typ, a.gen)
	return e.c.call(ctx, "POST", "/_aliases", map[string]any{"actions": []any{
		map[string]any{"remove": map[string]any{"index": ix, "alias": e.answering()}},
		map[string]any{"remove": map[string]any{"index": ix, "alias": e.typeAlias(typ)}},
	}}, nil)
}

// Window makes the indexes `e` makes hold a result window of `n`
// (`index.max_result_window`) and `e` ask no more of one search than that: the
// window a deployment has at ten thousand, made short enough to fill.
func (e *Engine) Window(n int) {
	e.IndexWindow(n)
	e.window = n
}

// IndexWindow makes the indexes `e` makes hold a result window of `n`, and
// leaves what `e` asks as it is: an index whose window an operator lowered.
func (e *Engine) IndexWindow(n int) {
	if e.settings == nil {
		e.settings = map[string]any{}
	}
	e.settings["max_result_window"] = n
}

// IndexSetting makes the indexes `e` makes hold `index.<k>` as `v`.
func (e *Engine) IndexSetting(k string, v any) {
	if e.settings == nil {
		e.settings = map[string]any{}
	}
	e.settings[k] = v
}
