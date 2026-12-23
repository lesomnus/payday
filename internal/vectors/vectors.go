// Package vectors is the rules of `pdid` and `slug` as inputs and what each
// comes to: one file, vectors.json, that the Go tests and the TypeScript ones
// both read.
//
// Those rules are written twice, in `pdid/` and `slug/` and in `ts/src/pdid`
// and `ts/src/slug`, and a table beside each says only that each agrees with
// itself. A name one side takes and the other refuses is a row a page writes
// and the server never finds. So what both have to answer is here, and beside
// each is only what is that side's own.
//
// It is a directory of its own because it is neither side's. The Go tests have
// it embedded and `ts/src/vectors.test.ts` imports it by its path in the
// repository, so nothing is built or copied first. It is in no release: only
// tests import this package, and the npm package is `ts/` alone.
//
// # What a vector says
//
// `why` is what it is for, and what a failure is called. The rest is an input
// and what it comes to -- or `refused`, which names the kind of refusal and
// never its sentence, since the two languages word theirs for two readers:
//
//   - not-a-uuid: text that is no written form of a UUID
//   - not-ours: a UUID, or bytes, that no payday app makes
//   - schema: a declaration that contradicts itself, a panic in Go
//   - alias, tenant: a string that is no alias, and which part of a slug it was
//   - no-such-domain: a word of a slug that names no kind here
//   - domain: a slug that says it names another kind
//
// `skip` is a vector one side cannot be given: `go` or `ts`, and the reason,
// which that side's run prints.
package vectors

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"testing"
)

//go:embed vectors.json
var file []byte

// File is vectors.json.
type File struct {
	AliasMaxLen int    `json:"aliasMaxLen"`
	Alphabet    string `json:"alphabet"`

	// IdBytes are sixteen bytes in hexadecimal, or some other number of them.
	IdBytes []Id `json:"idBytes"`
	// IdText are the written forms.
	IdText []Id `json:"idText"`

	// Registry are declarations made into a registry that holds none, and what
	// it answers then.
	Registry []Registry `json:"registry"`

	AliasGrammar []Alias `json:"aliasGrammar"`
	AliasTrim    []Alias `json:"aliasTrim"`
	AliasFold    []Alias `json:"aliasFold"`

	// SlugDomains is what is declared before the slugs below are read.
	SlugDomains []Declare `json:"slugDomains"`
	SlugParse   []Slug    `json:"slugParse"`
	SlugNew     []Slug    `json:"slugNew"`
	SlugExpect  []Slug    `json:"slugExpect"`
	SlugIs      []Is      `json:"slugIs"`
}

// Case is what every vector says of itself.
type Case struct {
	Why     string            `json:"why"`
	Refused string            `json:"refused"`
	Skip    map[string]string `json:"skip"`
}

// Run runs `f` as the test of this vector, or says why Go cannot.
func (c Case) Run(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	t.Run(c.Why, func(t *testing.T) {
		for side, why := range c.Skip {
			if side != "go" && side != "ts" || why == "" {
				t.Fatalf("skip says %q: %q; it is a side, and why that side cannot run this", side, why)
			}
		}
		if why, ok := c.Skip["go"]; ok {
			t.Skip(why)
		}
		f(t)
	})
}

// Id is an identifier: the domain it names, and how it is written.
type Id struct {
	Case
	In     string `json:"in"`
	Domain uint8  `json:"domain"`
	Out    string `json:"out"`
}

// Declare is one call generated code makes. The domain is an int so that the
// file can hold a number no domain is.
type Declare struct {
	Call    string `json:"call"`
	Entity  string `json:"entity"`
	Domain  int    `json:"domain"`
	Name    string `json:"name"`
	Refused string `json:"refused"`
}

// Registry is what a registry answers after `Steps`. A null is a name it says
// nothing to; `Domains` is the whole of what it lists.
type Registry struct {
	Case
	Steps    []Declare         `json:"steps"`
	Lookup   map[string]*uint8 `json:"lookup"`
	DomainOf map[string]*uint8 `json:"domainOf"`
	Name     map[uint8]string  `json:"name"`
	Domains  map[uint8]string  `json:"domains"`
}

// Alias is a string, whether it is an alias as it is, and the alias it is read
// as.
type Alias struct {
	Case
	In    string `json:"in"`
	Valid bool   `json:"valid"`
	Out   string `json:"out"`
}

// Slug is a slug's text or its parts, and how it is written back.
type Slug struct {
	Case
	In     string `json:"in"`
	Tenant string `json:"tenant"`
	Alias  string `json:"alias"`
	Domain uint8  `json:"domain"`
	Out    string `json:"out"`
}

// Is is whether a string is marked as a slug.
type Is struct {
	Case
	In  string `json:"in"`
	Out bool   `json:"out"`
}

// Load reads the file. A group of it that holds nothing fails `t`, and so does
// a field nothing here reads: a loop over neither is a test that passes.
func Load(t testing.TB) *File {
	t.Helper()

	d := json.NewDecoder(bytes.NewReader(file))
	d.DisallowUnknownFields()

	v := &File{}
	if err := d.Decode(v); err != nil {
		t.Fatalf("vectors.json: %v", err)
	}

	r := reflect.ValueOf(v).Elem()
	for i := range r.NumField() {
		if f := r.Field(i); f.IsZero() || f.Kind() == reflect.Slice && f.Len() == 0 {
			t.Fatalf("vectors.json: %s holds nothing", r.Type().Field(i).Name)
		}
	}

	return v
}
