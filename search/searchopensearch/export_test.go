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
