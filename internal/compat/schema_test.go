package compat_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/lesomnus/payday/pdpb"
	"github.com/lesomnus/payday/version"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// root is the repository, from this package.
var root = filepath.Join("..", "..")

// breaking is what `buf.yaml` says of `buf breaking`.
type breaking struct {
	Use        []string            `yaml:"use"`
	Except     []string            `yaml:"except"`
	Ignore     []string            `yaml:"ignore"`
	IgnoreOnly map[string][]string `yaml:"ignore_only"`
}

func readBreaking(t *testing.T) breaking {
	t.Helper()

	b, err := os.ReadFile(filepath.Join(root, "buf.yaml"))
	require.NoError(t, err)

	var v struct {
		Breaking breaking `yaml:"breaking"`
	}
	require.NoError(t, yaml.Unmarshal(b, &v))

	return v.Breaking
}

// TestPaydaysSchemaIsHeldToFile.
//
// `docs/migrating.md` says which changes to payday's own schema a client
// another app generated survives, and CI's `buf breaking` holds that with buf's
// `FILE` rules: each weaker category lets through a change the rule does not
// keep (the page says which). So the category is part of the rule, and a rule
// excepted from it is a hole in it for every file at once, where
// `ignore_only` names one change.
func TestPaydaysSchemaIsHeldToFile(t *testing.T) {
	v := readBreaking(t)
	require.Equal(t, []string{"FILE"}, v.Use,
		"buf.yaml's breaking.use is what holds docs/migrating.md#what-paydays-own-schema-keeps-for-a-client-another-app-generated; "+
			"a change meant to break goes in breaking.ignore_only, for that change")
	require.Empty(t, v.Except,
		"buf.yaml's breaking.except turns a rule off for every file; a change meant to break goes in breaking.ignore_only, for that change")
}

// standing is the section of `docs/migrating.md` that states the rule, which
// shows the form of an entry and is not one.
const standing = "## What payday's own schema keeps for a client another app generated"

// upgradeFirst is what an entry for a break of payday's own schema says.
const upgradeFirst = "upgrade that app first"

// entries are the sections of `migrating` that are entries, which is every
// one but [standing].
func entries(migrating string) []string {
	var vs []string
	for _, v := range strings.Split("\n"+migrating, "\n## ")[1:] {
		v = "## " + v
		if strings.HasPrefix(v, standing+"\n") {
			continue
		}
		vs = append(vs, v)
	}

	return vs
}

// breaks counts the entries of `migrating` that enter a break of payday's own
// schema.
func breaks(migrating string) int {
	n := 0
	for _, v := range entries(migrating) {
		if strings.Contains(strings.ToLower(v), upgradeFirst) {
			n++
		}
	}

	return n
}

// TestTheSchemaNumberCountsTheBreaks.
//
// `version.Schema` is what a client another app generated is stamped with, and
// what `pd doctor` compares it to: a client at a lower number was generated
// before a break and does not fit. So it moves at every break and at nothing
// else, and a break is what `docs/migrating.md` enters as one -- which
// [TestABreakOfPaydaysSchemaIsEntered] makes an exception in `buf.yaml` wait
// for.
func TestTheSchemaNumberCountsTheBreaks(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(root, "docs", "migrating.md"))
	require.NoError(t, err)

	n := breaks(string(b))
	require.Equal(t, 1+n, version.Schema,
		"docs/migrating.md enters %d breaks of payday's own schema, so version.Schema is %d: "+
			"a break raises it by one in the pull request that enters it, and nothing else moves it", n, 1+n)
}

// unentered answers with each file of payday's own schema that `b` excepts
// from `buf breaking` and no entry of `migrating` names together with
// [upgradeFirst].
func unentered(b breaking, migrating string) []string {
	entries := entries(migrating)

	var paths []string
	paths = append(paths, b.Ignore...)
	for _, vs := range b.IgnoreOnly {
		paths = append(paths, vs...)
	}

	var vs []string
	for _, p := range paths {
		p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
		if p != "proto" && !strings.HasPrefix(p, "proto/") {
			continue
		}
		if slices.Contains(vs, p) {
			continue
		}

		entered := slices.ContainsFunc(entries, func(e string) bool {
			return strings.Contains(e, p) && strings.Contains(strings.ToLower(e), upgradeFirst)
		})
		if !entered {
			vs = append(vs, p)
		}
	}

	return vs
}

// TestABreakOfPaydaysSchemaIsEntered.
//
// An exception in `buf.yaml` is how a change that breaks payday's own schema
// gets past CI on purpose. For a file under `proto/` that change breaks every
// client another app generated before it, and the app that links one has to
// upgrade that app first -- which it learns from `docs/migrating.md` or not at
// all. So the exception does not pass without the entry.
func TestABreakOfPaydaysSchemaIsEntered(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(root, "docs", "migrating.md"))
	require.NoError(t, err)

	vs := unentered(readBreaking(t), string(b))
	require.Empty(t, vs,
		"buf.yaml excepts these files of payday's own schema from buf breaking, and docs/migrating.md has no entry naming them that says %q; "+
			"enter the break as docs/migrating.md#when-it-is-not-kept shows", upgradeFirst)
}

func TestUnentered(t *testing.T) {
	entry := `## Grant's scope is a list

**It applies to you** if your app links the Go client of another app built on
payday.

**Upgrade that app first**: ... proto/payday/token.proto ...
`
	page := "# Migrating\n\n" + standing + "\n\nproto/payday/token.proto, " + upgradeFirst + "\n\n"
	b := breaking{IgnoreOnly: map[string][]string{
		"FIELD_SAME_NAME": {"proto/payday/token.proto"},
		// Not payday's own schema: the app payday is tried against.
		"FIELD_NO_DELETE": {"internal/apptest/proto/app/robot.proto"},
	}}

	t.Run("an exception with no entry", func(t *testing.T) {
		// The section stating the rule names the file and the words, and
		// is still no entry.
		require.Equal(t, []string{"proto/payday/token.proto"}, unentered(b, page))
	})
	t.Run("an exception with its entry", func(t *testing.T) {
		require.Empty(t, unentered(b, page+entry))
	})
	t.Run("an entry that does not say to upgrade the other app", func(t *testing.T) {
		v := strings.ReplaceAll(entry, "**Upgrade that app first**", "Generate again")
		require.Equal(t, []string{"proto/payday/token.proto"}, unentered(b, page+v))
	})
	t.Run("an entry is a break of payday's schema when it says so", func(t *testing.T) {
		require.Equal(t, 0, breaks(page))
		require.Equal(t, 1, breaks(page+entry))
	})
	t.Run("an exception of the whole module", func(t *testing.T) {
		b := breaking{Ignore: []string{"./proto/"}}
		require.Equal(t, []string{"proto"}, unentered(b, page))
	})
}

// TestAnOptionKeepsItsNumber.
//
// An option an app's schema sets is in its client's descriptor as bytes under
// the extension's number, and payday reads it back by that number -- `gate`
// reads `(payday.method)` off every method it serves. So a number that moves
// is an option every earlier client set and the later payday does not see.
// buf does not report it: it knows an extension by its name, and a name that
// stays with a new number is no change to it.
//
// A new option goes in the table, which asks nothing of an app. A number
// changed in the table is a break: enter it as `docs/migrating.md` says, and
// say in its pull request why.
func TestAnOptionKeepsItsNumber(t *testing.T) {
	want := map[protoreflect.FullName]protoreflect.FieldNumber{
		"payday.entity":       46001,
		"payday.event":        46002,
		"payday.notification": 46003,
		"payday.resource":     46004,
		"payday.field":        46101,
		"payday.app":          46201,
		"payday.method":       46301,
	}

	// Through a type of the package, so that every file of it is registered
	// whatever else this test links.
	_ = pdpb.File_payday_proto

	got := map[protoreflect.FullName]protoreflect.FieldNumber{}
	protoregistry.GlobalFiles.RangeFilesByPackage("payday", func(f protoreflect.FileDescriptor) bool {
		xs := f.Extensions()
		for i := range xs.Len() {
			x := xs.Get(i)
			got[x.FullName()] = x.Number()
		}
		return true
	})

	for name, n := range got {
		w, ok := want[name]
		require.Truef(t, ok, "(%s) = %d is a new option: add it to this table, which asks nothing of an app", name, n)
		require.Equalf(t, w, n, fmt.Sprintf("(%s) moved from %d to %d, and every client generated before reads as not setting it: "+
			"enter the break as docs/migrating.md#when-it-is-not-kept shows", name, w, n))
	}
	for name := range want {
		_, ok := got[name]
		require.Truef(t, ok, "(%s) is gone; buf breaking reports that, and docs/migrating.md#when-it-is-not-kept says what then", name)
	}
}
