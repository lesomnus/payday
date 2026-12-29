package pdcli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// TestThePagesRuntimeIsOfTheGeneratorGoModRequires: `protoc-gen-orm-ts` writes
// the declaration of each entity and `@protobuf-orm/runtime` reads it. The two
// are one repository's, each made to the other's shape, and neither has a
// release while the runtime's API is still moving. So payday names a commit,
// twice: go.mod requires the generator at one, and `ts/package.json` installs
// the runtime from one and packs it into payday's own package
// (`bundleDependencies`), which is why an app installs nothing from git.
//
// Nothing else holds the two to one commit. Where the shape of a declaration
// changed between them, `tsc` refuses the generated file, which is held to the
// runtime's `EntityDesc`. Where only what a property means did, everything
// builds: the page reads what a later or an earlier generator wrote, and what
// is wrong with it is found in a browser.
//
// This holds payday's own two. An app's generator is its own go.mod's, and
// `go get -tool` with no version takes the newest commit of that repository's
// main, while the runtime an app has is the one in the payday it installed.
//
// To move both to commit <c> of github.com/protobuf-orm/protoc-gen-orm-ts:
//
//	go get github.com/protobuf-orm/protoc-gen-orm-ts@<c> && go mod tidy
//	(cd ts && npm install 'github:protobuf-orm/protoc-gen-orm-ts#<c>')
//
// with <c> written whole in the second, which is what is compared. CLAUDE.md
// says how to try a checkout of that repository before a commit of it exists.
func TestThePagesRuntimeIsOfTheGeneratorGoModRequires(t *testing.T) {
	const (
		generator = "github.com/protobuf-orm/protoc-gen-orm-ts"
		runtime   = "@protobuf-orm/runtime"
		from      = "github:protobuf-orm/protoc-gen-orm-ts"
		how       = "move both: `go get " + generator + "@<commit> && go mod tidy`, and in ts `npm install '" + from + "#<commit>'`"
	)

	x := require.New(t)
	root := filepath.Join("..", "..")

	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	x.NoError(err)
	mod, err := modfile.Parse("go.mod", b, nil)
	x.NoError(err)
	version := ""
	for _, r := range mod.Require {
		if r.Mod.Path == generator {
			version = r.Mod.Version
		}
	}
	x.NotEmpty(version, "go.mod does not require %s, the generator `pd gen --ts` runs", generator)
	x.True(module.IsPseudoVersion(version),
		"go.mod requires %s at %s, which is a release and not a commit: this test holds two commits to one, and with a release the runtime is named by its version too -- hold those two together here instead",
		generator, version)
	rev, err := module.PseudoVersionRev(version)
	x.NoError(err)

	b, err = os.ReadFile(filepath.Join(root, "ts", "package.json"))
	x.NoError(err)
	var pkg struct {
		Dependencies       map[string]string `json:"dependencies"`
		BundleDependencies []string          `json:"bundleDependencies"`
	}
	x.NoError(json.Unmarshal(b, &pkg))
	spec := pkg.Dependencies[runtime]
	repo, commit, _ := strings.Cut(spec, "#")
	x.Equal(from, repo, "ts/package.json takes %s from %q, and the generator is of %s", runtime, spec, generator)
	x.Len(commit, 40, "ts/package.json names %s at %q: a branch or a short hash is another commit tomorrow, so it is a whole one", runtime, commit)
	x.True(strings.HasPrefix(commit, rev),
		"go.mod requires the generator at commit %s (%s) and ts/package.json installs the runtime at %s; %s",
		rev, version, commit, how)
	x.Contains(pkg.BundleDependencies, runtime,
		"%s is not on npm, so an app can install it only as part of payday's package: it is in ts/package.json's bundleDependencies", runtime)

	b, err = os.ReadFile(filepath.Join(root, "ts", "package-lock.json"))
	x.NoError(err)
	var lock struct {
		Packages map[string]struct {
			Resolved string `json:"resolved"`
		} `json:"packages"`
	}
	x.NoError(json.Unmarshal(b, &lock))
	locked, ok := lock.Packages["node_modules/"+runtime]
	x.True(ok, "ts/package-lock.json has no %s", runtime)
	x.True(strings.HasSuffix(locked.Resolved, "#"+commit),
		"ts/package.json names %s at %s and ts/package-lock.json, which is what `npm ci` installs, has it from %s; %s",
		runtime, commit, locked.Resolved, how)
}
