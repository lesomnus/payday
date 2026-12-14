package compat

import (
	"fmt"
	"strings"
)

// Files the guard reads, relative to the repository.
const (
	// App is the reference app, whose generated Go is the generator's output
	// the guard reads.
	App = "internal/apptest"

	// SurfaceFile records the runtime's surface; see [Surface].
	SurfaceFile = "internal/compat/testdata/surface.txt"

	// Record is where a change that keeps the contract says why.
	Record = "internal/compat/compatible.md"

	// VersionFile declares [version.Contract].
	VersionFile = "version/version.go"
)

// Change is what a pull request changed of what generated code relies on,
// against the main before it.
type Change struct {
	// Generated are the generated Go files of [App] that changed: the
	// generator writes something else for the same schema.
	Generated []string

	// Gone are the lines of [SurfaceFile] that are no longer there: the
	// runtime took away or changed something generated code could use. A
	// line added is not here, since earlier generated code does not use what
	// was not there when it was generated.
	Gone []string

	// Modules are the modules generated code imports a runtime of besides
	// payday's -- protobuf-orm's -- whose version payday requires moved.
	Modules []string

	// Before and After are [version.Contract] at the main before, and now.
	Before, After int

	// Recorded are the entries added to [Record], by their headings.
	Recorded []string

	// Skips are the tests an entry added to [Record] names with `skip:`:
	// tests of the base's reference app that do not pass on this runtime for
	// a reason the entry gives, and are left out of running that app's code
	// on it.
	Skips []string

	// SchemaChanged says the reference app's own schema changed as well, so
	// that [Change.Generated] is the schema's change and the generator's
	// together; `-regen` reads the generator's alone.
	SchemaChanged bool
}

// Empty says nothing generated code relies on changed.
func (c Change) Empty() bool {
	return len(c.Generated) == 0 && len(c.Gone) == 0 && len(c.Modules) == 0
}

// Judge answers with why `c` may not go in, and nil when it may.
//
// The contract never goes back and moves by one. When nothing generated code
// relies on changed there is nothing to ask. Otherwise the change raises the
// contract, saying earlier generated code is refused from now on, or records
// in [Record] why earlier generated code runs on this runtime as it did --
// either, and nothing else, is an answer.
func Judge(c Change) error {
	switch {
	case c.After < c.Before:
		return fmt.Errorf("version.Contract went from %d back to %d: it never goes back, or code generated at %d is taken for code it is not",
			c.Before, c.After, c.Before)
	case c.After > c.Before+1:
		return fmt.Errorf("version.Contract went from %d to %d: it moves by one, at the change that asks it to", c.Before, c.After)
	}

	if c.Empty() || c.After == c.Before+1 || len(c.Recorded) > 0 {
		return nil
	}

	var b strings.Builder
	b.WriteString("this changes what code payday generated relies on in payday's runtime, and neither raises version.Contract nor says in " +
		Record + " why code generated before it runs on it as it did.\n")
	if len(c.Generated) > 0 {
		fmt.Fprintf(&b, "\nThe generator writes something else for %s:\n", App)
		for _, v := range c.Generated {
			b.WriteString("    " + v + "\n")
		}
		if c.SchemaChanged {
			fmt.Fprintf(&b, "  and so does the schema, which changed too: `-regen` reads the generator's change alone.\n")
		}
	}
	if len(c.Gone) > 0 {
		b.WriteString("\nThe runtime no longer has what generated code could use (" + SurfaceFile + "):\n")
		for _, v := range c.Gone {
			b.WriteString("    " + v + "\n")
		}
	}
	if len(c.Modules) > 0 {
		b.WriteString("\npayday requires another version of a runtime generated code imports:\n")
		for _, v := range c.Modules {
			b.WriteString("    " + v + "\n")
		}
	}
	fmt.Fprintf(&b, `
Answer one way:

  - Code generated before this would be wrong on this runtime: it uses what
    is gone or changed, the runtime relies on what only this generator
    writes, or the generator fixes what earlier code must not go on running
    without. Raise version.Contract to %d in %s and enter it in
    docs/migrating.md: every app's server is refused until it is generated
    again, and an app running another app's server upgrades that app first.

  - It runs as it did: add an entry to %s saying what
    changed and why code generated before it does not notice. It is
    reviewed with the rest of the change.
`, c.Before+1, VersionFile, Record)

	return fmt.Errorf("%s", b.String())
}

// Gone is the lines of `before` that `after` does not have.
func Gone(before, after string) []string {
	have := map[string]bool{}
	for _, v := range strings.Split(after, "\n") {
		have[v] = true
	}

	var vs []string
	for _, v := range strings.Split(before, "\n") {
		if v != "" && !have[v] {
			vs = append(vs, v)
		}
	}

	return vs
}
