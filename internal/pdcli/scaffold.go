package pdcli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/lesomnus/payday/internal/pdgen"
)

// Entity writes a new entity into the app's schema.
//
// # Why this is a command rather than a paragraph in a README
//
// Almost nothing here saves typing. What it saves is the two things a person
// adding the fourth entity to a schema gets wrong, and both of them fail in the
// way payday exists to prevent:
//
//   - **A domain that is already taken.** Two entities sharing one makes an
//     identifier lie about what it names, and it is caught at generation -- but
//     only after the schema is written and only if the generation is run.
//     Picking a free one is a thing a machine should do.
//   - **Tenancy left unsaid.** Generation refuses it, which is the point, but a
//     scaffold that emitted the option without it would be a scaffold whose
//     first output does not build.
//
// So what it writes is the shape that is hard to get right, and it leaves the
// fields -- which are the app's whole reason for existing and which nothing can
// guess -- as a `TODO`.
type Entity struct {
	Layout Layout

	// Name is the message, in the case a proto message is written in: `Robot`.
	Name string

	// File is the .proto it goes in, relative to the schema directory. Empty is
	// one named after the entity.
	File string

	// Tenanted and Global are the two an app chooses between, and saying
	// neither is Tenanted: see [Entity.Add].
	Tenanted bool
	Global   bool

	// Tenant is the third tenancy the schema has and the one no app writes,
	// because payday ships the tenant. It is carried here rather than dropped
	// at the command line so that somebody who asked for it is told why;
	// [Entity.Add] refuses it.
	Tenant bool

	// Watch adds a `watch:` and the version field it needs.
	Watch bool
}

// Add writes the entity and answers with the file it went in.
func (e Entity) Add() (string, error) {
	if !valid.MatchString(e.Name) {
		return "", fmt.Errorf("%q is not a message name; it begins with a capital and holds letters and digits", e.Name)
	}

	// Before the tenancy count, so that the answer to `--tenant` is the reason
	// rather than a list of flags one of which is this one.
	if e.Tenant {
		// payday ships the tenant. `pd gen` copies `schema/payday/*.proto`
		// into every app under the app's own package name, so `Tenant` is in
		// this schema before the app has written a line of it -- and a second
		// entity saying `tenant: {}` is refused by generation, reading a file
		// this wrote and blaming the app for it.
		//
		// Unconditional rather than a search of the tree, because it is a fact
		// about payday and not about the app: the copy is not optional, and
		// the refusal spans the whole generation, a second proto package
		// included. There is no app shape where it generates, so there is
		// nothing to go looking for.
		//
		// The flag is kept and answered rather than removed, because `unknown
		// flag` sends the same person to write `tenant: {}` by hand -- the
		// same refused schema, arriving later from a generator and with
		// nowhere to go next. What they wanted is one of the two below.
		return "", fmt.Errorf(
			"payday ships the tenant, and an app does not declare a second: a wall is made of one thing.\n\n"+
				"It is copied into this app as %s. Fields of your own go on it through an overlay at %s, "+
				"and an entity that *belongs* to a tenant is --tenanted",
			filepath.ToSlash(filepath.Join(e.Layout.DirPd(), "tenant.proto")),
			filepath.ToSlash(filepath.Join(DirExt, "payday", "tenant.ext.proto")))
	}

	switch n := count(e.Tenanted, e.Global); {
	case n == 0:
		// Behind the wall, which is what saying nothing means in the schema too.
		// The two answers that are not the ordinary one are the ones written
		// down, here and there for the same reason: getting tenancy wrong hides
		// every row in one direction and shows every row to everybody in the
		// other, and only the first is ever noticed.
		e.Tenanted = true
	case n > 1:
		return "", fmt.Errorf("an entity is behind the wall or it is not; pick one of --tenanted, --global")
	}

	// Before the directory is made, so that a refusal leaves nothing behind.
	at, ships, err := e.held()
	if err != nil {
		return "", err
	}
	switch {
	case ships && e.Layout.Past != nil && slices.ContainsFunc(pastFiles, func(v pastFile) bool { return v.Message == e.Name }):
		// The past's, which is payday's in an app that declares one and
		// nobody's in one that does not: a calendar's `Event` is its own.
		return "", fmt.Errorf(
			"payday writes a message %s into this app, for the past %s declares; add to it with an overlay at %s",
			e.Name, e.Layout.Past.At,
			filepath.ToSlash(filepath.Join(DirExt, "payday", strings.ToLower(e.Name)+".ext.proto")))
	case ships:
		// Named as payday's rather than by the path it will be copied to: in
		// an app that has not generated yet there is no such file to open, and
		// the thing to know is that this name is not the app's to take.
		return "", fmt.Errorf("payday ships a message %s, and its entities are copied into this app's package", e.Name)
	case at != "":
		return "", fmt.Errorf("%s already holds a message %s", e.Layout.rel(at), e.Name)
	}

	// Beside this app's other entities, which is the directory named after its
	// proto package rather than after the one `pd new` happens to write. An app
	// that renamed its package would otherwise get a second one here, and
	// generation refuses two -- correctly, and after the file is written.
	dir := e.Layout.Path(DirProto, e.Layout.ProtoPkg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	name := e.File
	if name == "" {
		name = snake(e.Name) + ".proto"
	}
	if !strings.HasSuffix(name, ".proto") {
		name += ".proto"
	}

	p := filepath.Join(dir, name)

	domain, err := e.free()
	if err != nil {
		return "", err
	}

	b, err := os.ReadFile(p)
	switch {
	case err == nil:
		b = append(b, '\n')
		b = append(b, e.message(domain)...)

	case os.IsNotExist(err):
		b = append([]byte(e.head()), e.message(domain)...)

	default:
		return "", err
	}

	return p, os.WriteFile(p, b, 0o644)
}

// held is the file already holding a message called [Entity.Name], and empty
// if nothing holds one. The second answer says that file is payday's, which is
// a different thing to tell somebody: it is not the app's to rename.
//
// The whole schema and not the one file about to be written into, because a
// second message of one name collides wherever it is put. Inside a package
// protoc refuses it outright; across an app's two packages the Go package is
// still one, so it becomes a duplicate type instead -- and generation refuses
// two entities written the same way before either of those gets a chance. A
// check narrowed to one file misses all three and writes the file anyway.
//
// Every message and not only every entity. A request message in a service
// overlay takes the name just as thoroughly, and nothing here has parsed the
// schema well enough to tell one from the other.
func (e Entity) held() (string, bool, error) {
	at, ships := "", false
	declared := regexp.MustCompile(`(?m)^message ` + regexp.QuoteMeta(e.Name) + `[\s{]`)

	err := e.each(func(p string, own bool, b []byte) {
		if at != "" || !declared.Match(b) {
			return
		}

		at, ships = p, own
	})

	return at, ships, err
}

// protoDir is somewhere a name or a domain may already be spoken for.
type protoDir struct {
	at string

	// own says payday ships these rather than the app having written them.
	own bool
}

// each reads every .proto whose messages land in this app's proto package.
//
// The second directory is the half a person doing this by hand forgets, and it
// is why both [Entity.free] and [Entity.held] go through here: payday's own
// entities are copied into the app under the app's package name, so what they
// hold is held here -- in an app that has never generated and has nothing on
// disk to show for it.
//
// `own` says the file is payday's rather than the app's, which is a different
// sentence to say about it: the app cannot edit it and did not write it.
func (e Entity) each(fn func(p string, own bool, b []byte)) error {
	dirs := []protoDir{{at: e.Layout.Path(DirProto)}}

	// Best effort. A tree whose module graph cannot be asked still has its own
	// schema to read, and half an answer beats refusing to scaffold anything.
	if d, err := SchemaDir(); err == nil {
		dirs = append(dirs, protoDir{at: d, own: true})
	}

	// And the past, in an app that declares one: copied in by the next
	// generation, so held here before there is a copy on disk to show for it.
	if e.Layout.Past != nil {
		if d, err := PastDir(); err == nil {
			dirs = append(dirs, protoDir{at: d, own: true})
		}
	}

	if e.Layout.Notify != nil {
		if d, err := NotifyDir(); err == nil {
			dirs = append(dirs, protoDir{at: d, own: true})
		}
	}

	if e.Layout.Entitlements != nil {
		if d, err := EntitleDir(); err == nil {
			dirs = append(dirs, protoDir{at: d, own: true})
		}
	}

	if e.Layout.SearchQueue != nil {
		if d, err := SearchDir(); err == nil {
			dirs = append(dirs, protoDir{at: d, own: true})
		}
	}

	for _, d := range dirs {
		err := filepath.WalkDir(d.at, func(p string, _ os.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(p, ".proto") {
				return nil
			}

			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}

			fn(p, d.own, b)

			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	return nil
}

// free is a domain nothing else in this schema has.
//
// It reads every `domain:` in the app's schema and in payday's, which is the
// half a person doing this by hand forgets: payday's own entities hold the low
// numbers, and an app that started at 1 collides with Tenant on its first
// entity.
//
// It is what goes into the file this writes, and nothing else reads it.
// Generation does not allocate: an entity with no `(payday.entity)` is refused
// and told what to write. So this is a first draft that somebody edits, not an
// assignment somebody inherits.
func (e Entity) free() (int, error) {
	taken := map[int]bool{}

	if err := e.each(func(_ string, _ bool, b []byte) {
		for _, m := range domainAt.FindAllSubmatch(b, -1) {
			if n, err := strconv.Atoi(string(m[1])); err == nil {
				taken[n] = true
			}
		}
	}); err != nil {
		return 0, err
	}

	// The past's, which no file says until the next generation writes the
	// copies: the template's own `domain:` is a placeholder, and the number is
	// in the declaration.
	if p := e.Layout.Past; p != nil {
		taken[int(p.Event)] = true
		taken[int(p.Fact)] = true
	}

	if n := e.Layout.Notify; n != nil {
		taken[int(n.Notification)] = true
		taken[int(n.Receipt)] = true
	}

	if n := e.Layout.Entitlements; n != nil {
		taken[int(n.Domain)] = true
	}

	if n := e.Layout.SearchQueue; n != nil {
		taken[int(n.Domain)] = true
	}

	// One past the highest, rather than the lowest that is free, and starting
	// at 7 -- payday keeps the low numbers for what it ships, and the gap means
	// an entity added to payday later does not have to take one an app uses.
	//
	// **Past the highest** because a number is only free in the file. A domain
	// outlives the row it named: an identifier in an audit trail says what kind
	// of thing it was long after the row is gone, so handing a deleted entity's
	// number to the next one makes those rows say the wrong word. Nothing
	// detects that, before or after.
	//
	// Which is a reason to not offer the number, not a reason to refuse it.
	// Reuse is a decision an app can make -- the number is written in its own
	// schema, in plain sight -- and one it should make on purpose rather than
	// by accepting what this suggested.
	//
	// It only goes as far as the schema can say. A schema holds what it is, not
	// what it used to be, so a number is skipped while something above it
	// survives and comes back when the highest-numbered entity is the one that
	// went. Closing that needs a record of every number ever allocated, which
	// is a second file to keep in step with the first.
	//
	// And below payday's top ones ([PaydaysFromTop]): what payday added once
	// apps had numbered up from 7 -- a row's seal, at 255 -- it numbered down
	// from the top, where no app's entity is, so the highest of those is not
	// the one an app's next is past.
	//
	// Nor are the numbers an app gave payday's Archived and Access (payday#163),
	// for the same reason: they are payday's entities, wherever the app put
	// them, and an app that put them at 240 has not used everything below it.
	// So they are skipped -- never offered -- and nothing else. They are in
	// `taken` once a generation has written the copies and not before, which
	// is why they are held apart, from the declaration, whatever the files say.
	skip := map[int]bool{}
	for _, n := range numberedFiles {
		if d, ok := e.Layout.Domains.Domain(n.Own); ok {
			skip[int(d)] = true
		}
	}

	next := 6
	for n := range taken {
		if n > next && n < PaydaysFromTop && !skip[n] {
			next = n
		}
	}
	next++
	for skip[next] {
		next++
	}
	if next < PaydaysFromTop {
		return next, nil
	}

	return 0, fmt.Errorf("the highest domain an app's entity may have is %d, and this would be the next one: %d to 255 are payday's own", PaydaysFromTop-1, PaydaysFromTop)
}

// PaydaysFromTop is the lowest of the domains payday numbers its own entities
// down from the top with: the ones it added after apps were numbering theirs
// up from 7. An app's entity takes a number below it, and so does its past.
const PaydaysFromTop = pdgen.AppDomainMax + 1

var domainAt = regexp.MustCompile(`(?m)^\s*domain:\s*(\d+)`)

var valid = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

// head is the top of a new .proto: what this app's other entities say, read off
// the layout rather than written out.
//
// All three of these were the template's defaults hard-coded, and all three are
// wrong for any app that moved: the package, the Go the messages land in, and
// the import. The last one was wrong even at the defaults -- payday's entities
// are copied **into** the app's package, so the tenant is at
// `app/payday/tenant.proto` and never at `payday/tenant.proto`. What is at the
// second path is nothing; it is the shape of a schema payday stopped writing
// when two payday apps first had to share a process.
func (e Entity) head() string {
	return fmt.Sprintf(`edition = "2023";

package %s;

import "%s/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = %q;
`, e.Layout.ProtoPkg, e.Layout.ProtoPkg, e.Layout.GoPackage())
}

func (e Entity) message(domain int) string {
	b := &strings.Builder{}

	fmt.Fprintf(b, "\n// %s is TODO: say what one of these is, and why it exists.\nmessage %s {\n", e.Name, e.Name)
	b.WriteString("  bytes id = 1 [(orm.field) = {\n    type: TYPE_UUID\n    key: true\n    default: \"\"\n  }];\n")

	if e.Tenanted {
		b.WriteString("\n  Tenant tenant = 2 [(orm.edge) = {immutable: true}];\n")
	}

	b.WriteString("\n  // The name a person writes this as. Every write of it is folded and\n")
	b.WriteString("  // checked on the way in, so \"  Arm-01 \" and \"arm-01\" are one row,\n")
	b.WriteString("  // and one that was not given is made up.\n")
	b.WriteString("  //\n")
	b.WriteString("  // Delete it if nothing here is named by a person -- a measurement, a\n")
	b.WriteString("  // sample, a row of a log. There is no switch to turn off: `alias` is\n")
	b.WriteString("  // found by name, so an entity without one gets no naming and no slug.\n")
	b.WriteString("  string alias = 4;\n")
	b.WriteString("\n  // 5 is `name`, 6 is `desc`, 7 is `map<string, string> labels`. They are\n")
	b.WriteString("  // the header: what anything can read off a row it has no type for.\n")
	b.WriteString("  // Declare the ones this entity wants, at those numbers, and leave the\n")
	b.WriteString("  // rest empty.\n")
	b.WriteString("\n  // 3 is yours, and payday will not spend it. It is where a set smaller\n")
	b.WriteString("  // than a tenant goes -- a site, a cell, a region -- so that a reader\n")
	// A full URL rather than a repository path: this lands in somebody else's
	// repository, where `docs/` is theirs and not payday's.
	b.WriteString("  // with no type for this row can still find it.\n")
	b.WriteString("  // https://github.com/lesomnus/payday/blob/main/docs/guide/permissions.md\n")
	b.WriteString("\n  // TODO: this entity's own fields, in 8..12 and from 16.\n")

	// Not behind a flag, because there is no entity that says nothing about
	// erasure: generation refuses one holding neither an `erased:` field nor
	// `erase: {hard: {}}`, and a scaffold whose output is refused is a scaffold
	// whose first user reads a generated error. Which is the one that is
	// written is the same choice made in the same direction as tenancy -- the
	// answer that keeps the row is assumed, and the one that loses it has to be
	// typed.
	b.WriteString("\n  // Erased softly, which is what saying nothing about erasure means: the\n")
	b.WriteString("  // row is stamped and stays, so it cannot be read or changed, its alias\n")
	b.WriteString("  // comes free again, and the trail can still say what it held. Delete\n")
	b.WriteString("  // this and say `erase: {hard: {}}` if losing the row is the point --\n")
	b.WriteString("  // a table of readings cannot be one nothing may be removed from.\n")
	b.WriteString("  google.protobuf.Timestamp date_erased = 14 [(orm.field) = {erased: {}}];\n")

	if e.Watch {
		b.WriteString("\n  // Stamped on every write and refused to a patch document, so it is a\n")
		b.WriteString("  // version and not a field. A `watch:` is refused without one: a watch\n")
		b.WriteString("  // sends state, so two answers about one row have to be orderable or a\n")
		b.WriteString("  // late one erases an early one that was newer.\n")
		b.WriteString("  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];\n")
	}

	b.WriteString("\n  google.protobuf.Timestamp date_created = 15 [(orm.field) = {\n    immutable: true\n    default: \"\"\n  }];\n")

	// Each verb by its name: a schema says the verbs it means.
	b.WriteString("\n  option (orm.message) = {\n    rpc: {\n      add: {}\n      get: {}\n      patch: {}\n      erase: {}\n    }\n")
	if e.Watch {
		b.WriteString("    indexes: [\n")
		b.WriteString("      // The order a List reads in. Generation warns without it, because\n")
		b.WriteString("      // the read it names would scan the table and sort what it found.\n")
		if e.Tenanted {
			// The tenant first: every read is narrowed to one, and an index
			// that begins with the order reads every tenant's rows to find
			// it -- fast for the tenant that owns most of them and nobody
			// else (lesomnus/rove#122).
			b.WriteString("      // The tenant first, since every read is narrowed to one.\n")
		}
		b.WriteString("      {\n        name: \"page\"\n        refs: [\n")
		if e.Tenanted {
			b.WriteString("          {\n            name: \"tenant\"\n            number: 2\n          },\n")
		}
		b.WriteString("          {\n            name: \"date_created\"\n            number: 15\n          },\n")
		b.WriteString("          {\n            name: \"id\"\n            number: 1\n          }\n")
		b.WriteString("        ]\n      }\n")
		b.WriteString("    ]\n")
	}
	b.WriteString("  };\n")

	fmt.Fprintf(b, "  option (payday.entity) = {\n    domain: %d\n", domain)
	switch {
	case e.Tenanted:
		// Nothing, which is the declaration. What is written out is the answer
		// that leaks when it is wrong.
		b.WriteString("\n    // Nothing about tenancy, which is the declaration: behind the\n")
		b.WriteString("    // wall, by the edge called `tenant`. `global: {}` is the other\n")
		b.WriteString("    // answer and it has to be written, because that is the one that\n")
		b.WriteString("    // shows every row to everybody when it is wrong.\n")
	case e.Global:
		b.WriteString("\n    // Read by a caller of any tenant, and its generated writes refused to\n")
		b.WriteString("    // every one. `global: {writes: {}}` opens them, to any tenant too.\n")
		b.WriteString("    global: {}\n")
	}
	if e.Watch {
		b.WriteString("\n    list: {\n      order: [{field: {name: \"date_created\"}}, {field: {name: \"id\"}}]\n")
		b.WriteString("\n      // What a caller may filter by. \"ref\" is naming a row outright,\n")
		b.WriteString("      // and a watch is refused without it: a watch says which rows it\n")
		b.WriteString("      // is about, and a reference is how one is named.\n")
		b.WriteString("      by: [{name: \"ref\"}]\n")
		b.WriteString("\n      size: 20\n      max: 100\n    }\n")
		b.WriteString("    watch: {}\n")
	}
	b.WriteString("  };\n}\n")

	return b.String()
}

func count(vs ...bool) int {
	n := 0
	for _, v := range vs {
		if v {
			n++
		}
	}

	return n
}

// snake is a message name as a file name: `RobotArm` is `robot_arm`.
func snake(v string) string {
	b := &strings.Builder{}
	for i, c := range v {
		if unicode.IsUpper(c) {
			if i > 0 {
				b.WriteByte('_')
			}

			b.WriteRune(unicode.ToLower(c))
			continue
		}

		b.WriteRune(c)
	}

	return b.String()
}

// Domains is every domain this schema has taken, for a reader who wants to
// know.
func Domains(l Layout) (map[int]string, error) {
	vs := map[int]string{}

	err := filepath.WalkDir(l.Path(DirProto), func(p string, _ os.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(p, ".proto") {
			return nil
		}

		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}

		for _, m := range messageAt.FindAllSubmatch(b, -1) {
			name := string(m[1])
			if d := domainAt.FindSubmatch(m[2]); d != nil {
				if n, err := strconv.Atoi(string(d[1])); err == nil {
					vs[n] = name
				}
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return vs, nil
}

// messageAt is one message and its body, which is enough to pair a name with
// the domain declared inside it.
var messageAt = regexp.MustCompile(`(?s)message ([A-Za-z0-9_]+) \{(.*?)\n\}`)

// SortedDomains is [Domains] in order, for printing.
func SortedDomains(vs map[int]string) []int {
	ns := make([]int, 0, len(vs))
	for n := range vs {
		ns = append(ns, n)
	}
	sort.Ints(ns)

	return ns
}
