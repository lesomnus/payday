package slug_test

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/internal/vectors"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/slug"
)

// refused holds `err` to the kind of refusal a vector names. Each is also what
// a handler answers with, so each says InvalidArgument.
func refused(t *testing.T, kind string, err error) {
	t.Helper()

	got := ""
	var alias *slug.AliasError
	switch {
	case err == nil:
	case errors.As(err, &alias) && errors.Is(err, slug.ErrAlias):
		got = alias.Part // "alias" or "tenant"
	case errors.Is(err, slug.ErrNoSuchDomain):
		got = "no-such-domain"
	case errors.Is(err, pdid.ErrDomain):
		got = "domain"
	default:
		got = err.Error()
	}
	if got != kind {
		t.Fatalf("refused as %q, and not as %q", got, kind)
	}
	if err != nil && status.Code(err) != codes.InvalidArgument {
		t.Fatalf("answers %s", status.Code(err))
	}
}

// TestVectorsOfAnAlias: the strings the page's half is given too.
func TestVectorsOfAnAlias(t *testing.T) {
	vs := vectors.Load(t)
	if slug.AliasMaxLen != vs.AliasMaxLen || slug.Alphabet != vs.Alphabet {
		t.Fatalf("an alias is up to %d long and a made-up one is of %q, and not %d and %q",
			slug.AliasMaxLen, slug.Alphabet, vs.AliasMaxLen, vs.Alphabet)
	}

	for name, g := range map[string][]vectors.Alias{"grammar": vs.AliasGrammar, "trim": vs.AliasTrim, "fold": vs.AliasFold} {
		t.Run(name, func(t *testing.T) {
			for _, c := range g {
				c.Run(t, func(t *testing.T) {
					kind := "alias"
					if c.Valid {
						kind = ""
					}
					refused(t, kind, slug.Validate(c.In))

					v, err := slug.ParseAlias(c.In)
					refused(t, c.Refused, err)
					if v != c.Out {
						t.Fatalf("%q is read as %q, and not as %q", c.In, v, c.Out)
					}
				})
			}
		})
	}
}

// TestVectorsOfASlug: the slugs the page's half is given too, read where the
// same kinds are declared.
func TestVectorsOfASlug(t *testing.T) {
	vs := vectors.Load(t)
	for _, v := range vs.SlugDomains {
		switch v.Call {
		case "register":
			pdid.Register(v.Entity, pdid.Domain(v.Domain), v.Name)
		case "formerly":
			pdid.Formerly(v.Entity, pdid.Domain(v.Domain), v.Name)
		default:
			t.Fatalf("no call %q", v.Call)
		}
	}

	written := func(t *testing.T, c vectors.Slug, v slug.Slug) {
		t.Helper()
		if v.String() != c.Out {
			t.Fatalf("%q is written %q, and not %q", c.In, v, c.Out)
		}
	}

	t.Run("parse", func(t *testing.T) {
		for _, c := range vs.SlugParse {
			c.Run(t, func(t *testing.T) {
				v, err := slug.Parse(c.In)
				refused(t, c.Refused, err)
				if err != nil {
					return
				}

				if v.Tenant() != c.Tenant || v.Alias() != c.Alias || v.Domain() != pdid.Domain(c.Domain) {
					t.Fatalf("%q is read as %q, %q and %d", c.In, v.Tenant(), v.Alias(), v.Domain())
				}
				if v.HasTenant() != (c.Tenant != "") || v.HasDomain() != (c.Domain != 0) {
					t.Fatalf("%q has a tenant: %v, and a domain: %v", c.In, v.HasTenant(), v.HasDomain())
				}
				written(t, c, v)

				// What is written reads back, unless its kind has no word to be
				// written with.
				if d, ok := pdid.DomainOf(v.Domain().String()); v.HasDomain() && (!ok || d != v.Domain()) {
					return
				}
				if u, err := slug.Parse(v.String()); err != nil || u != v {
					t.Fatalf("%q does not read back: %q, %v", v, u, err)
				}
			})
		}
	})
	t.Run("new", func(t *testing.T) {
		for _, c := range vs.SlugNew {
			c.Run(t, func(t *testing.T) {
				v, err := slug.New(c.Tenant, c.Alias, pdid.Domain(c.Domain))
				refused(t, c.Refused, err)
				written(t, c, v)
			})
		}
	})
	t.Run("expect", func(t *testing.T) {
		for _, c := range vs.SlugExpect {
			c.Run(t, func(t *testing.T) {
				v, err := slug.MustParse(c.In).Expect(pdid.Domain(c.Domain))
				refused(t, c.Refused, err)
				written(t, c, v)
			})
		}
	})
	t.Run("is", func(t *testing.T) {
		for _, c := range vs.SlugIs {
			c.Run(t, func(t *testing.T) {
				if slug.Is(c.In) != c.Out {
					t.Fatalf("%q is marked as a slug: %v", c.In, !c.Out)
				}
			})
		}
	})
}
