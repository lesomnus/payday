package pdid

import (
	"encoding/hex"
	"errors"
	"maps"
	"testing"

	"github.com/lesomnus/payday/internal/vectors"
)

// TestVectorsOfAnIdentifier: the bytes and the written forms the page's half
// reads too.
func TestVectorsOfAnIdentifier(t *testing.T) {
	vs := vectors.Load(t)

	// is holds `v`, `err` to what `c` says of them.
	is := func(t *testing.T, c vectors.Id, v Id, err error) {
		t.Helper()

		if c.Refused != "" {
			if err == nil {
				t.Fatalf("%q was read as %s", c.In, v)
			}
			// Text that is no UUID is refused by the standard library, in an error
			// of its own; what is one and not ours is this package's.
			if got, want := errors.Is(err, ErrNotAnId), c.Refused == "not-ours"; got != want {
				t.Fatalf("%q is refused as %s, and this is: %v", c.In, c.Refused, err)
			}
			return
		}

		if err != nil {
			t.Fatalf("%q: %v", c.In, err)
		}
		if d, ok := Of(v.Uuid()); !ok || d != Domain(c.Domain) || v.Domain() != d {
			t.Fatalf("%q names domain %d, %v, and not %d", c.In, d, ok, c.Domain)
		}
		if v.String() != c.Out {
			t.Fatalf("%q is written %s, and not %s", c.In, v, c.Out)
		}
	}

	for _, c := range vs.IdBytes {
		c.Run(t, func(t *testing.T) {
			b, err := hex.DecodeString(c.In)
			if err != nil {
				t.Fatal(err)
			}

			v, err := From(b)
			is(t, c, v, err)
			if err == nil && hex.EncodeToString(v.Bytes()) != c.In {
				t.Fatalf("%s came back as %x", c.In, v.Bytes())
			}
		})
	}
	for _, c := range vs.IdText {
		c.Run(t, func(t *testing.T) {
			v, err := Parse(c.In)
			is(t, c, v, err)
		})
	}
}

// TestVectorsOfTheRegistry: what is declared, by one app or by two, and what a
// name answers after it.
func TestVectorsOfTheRegistry(t *testing.T) {
	for _, c := range vectors.Load(t).Registry {
		c.Run(t, func(t *testing.T) {
			fresh(t)

			for _, s := range c.Steps {
				call := map[string]func(string, Domain, string){"register": Register, "formerly": Formerly}[s.Call]
				if call == nil {
					t.Fatalf("no call %q", s.Call)
				}
				if s.Refused != "" && s.Refused != "schema" {
					t.Fatalf("a declaration is refused as schema, and not as %q", s.Refused)
				}
				if d := Domain(s.Domain); int(d) != s.Domain {
					t.Fatalf("%d is no domain, so this vector is one Go skips", s.Domain)
				}
				if p := panics(func() { call(s.Entity, Domain(s.Domain), s.Name) }); (p != nil) != (s.Refused != "") {
					t.Fatalf("%s(%q, %d, %q): panicked with %v", s.Call, s.Entity, s.Domain, s.Name, p)
				}
			}

			answers := func(what string, f func(string) (Domain, bool), want map[string]*uint8) {
				for k, w := range want {
					d, ok := f(k)
					if ok != (w != nil) || ok && d != Domain(*w) {
						t.Errorf("%s(%q) answers %d, %v", what, k, d, ok)
					}
				}
			}
			answers("Lookup", Lookup, c.Lookup)
			answers("DomainOf", DomainOf, c.DomainOf)

			for d, want := range c.Name {
				if got := Domain(d).String(); got != want {
					t.Errorf("domain %d is called %q, and not %q", d, got, want)
				}
			}
			got := map[uint8]string{}
			for d, n := range Domains() {
				got[uint8(d)] = n
			}
			if !maps.Equal(got, c.Domains) {
				t.Errorf("lists %v, and not %v", got, c.Domains)
			}
		})
	}
}

func panics(f func()) (v any) {
	defer func() { v = recover() }()
	f()
	return nil
}

// fresh gives this test a registry that holds nothing, and puts back the one
// the other tests registered into.
func fresh(t *testing.T) {
	registry.Lock()
	defer registry.Unlock()

	byEntity, byName, ambiguous := registry.byEntity, registry.byName, registry.ambiguous
	names, shared := registry.names, registry.shared
	formerEntity, formerName, formerAmbiguous := registry.formerEntity, registry.formerName, registry.formerAmbiguous
	t.Cleanup(func() {
		registry.Lock()
		defer registry.Unlock()

		registry.byEntity, registry.byName, registry.ambiguous = byEntity, byName, ambiguous
		registry.names, registry.shared = names, shared
		registry.formerEntity, registry.formerName, registry.formerAmbiguous = formerEntity, formerName, formerAmbiguous
	})

	registry.byEntity, registry.byName, registry.ambiguous = map[string]Domain{}, map[string]Domain{}, map[string]bool{}
	registry.names, registry.shared = map[Domain]string{}, map[Domain]bool{}
	registry.formerEntity, registry.formerName, registry.formerAmbiguous = map[string]Domain{}, map[string]Domain{}, map[string]bool{}
}
