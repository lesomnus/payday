package pdcli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestGeneratedRows runs each case in the app's cmd package, on the database
// supplied to this run. Three different schemas declare Spool, two declare
// Cog and two declare Grade. Everything else can share a generation, a
// compilation and a vet. Each inner test still builds its own server and DB.
func TestGeneratedRows(t *testing.T) {
	t.Run("indexes", func(t *testing.T) {
		l := runRows(t, map[string]string{"bobbin": bobbin, "spool": spool, "spindle": spindle}, map[string]string{
			"TestABobbinIsWrittenAndRead": bobbinTest,
			"TestASpoolIsNamedByAZero":    spoolTest,
			"TestASpindleHoldsItsEnums":   spindleTest,
		})
		checkHiddenIndexes(t, l)
	})
	t.Run("fields", func(t *testing.T) {
		runRows(t, map[string]string{"spool": spoolOfKeywords, "gadget": gadget, "grade": grade, "sieve": sieve}, map[string]string{
			"TestASpoolOfKeywordsIsNamedByThem":  spoolOfKeywordsTest,
			"TestAGadgetIsWrittenAndRead":        gadgetTest,
			"TestAnEnumOfAnotherFileNamesASieve": sieveTest,
		})
	})
	t.Run("orders", func(t *testing.T) {
		l := runRows(t, map[string]string{"named": orderedSpool(t), "cog": cog, "tag": tag}, map[string]string{
			"TestASpoolIsListedInItsOrder": spoolReelTest,
			"TestAnEnumNamesACog":          cogTest,
			"TestATagIsAppliedByItsSlug":   tagTest,
		})
		t.Run("the page's TypeScript", func(t *testing.T) {
			pageBuilds(t, l, []string{"cog_pb.ts", "cog_svc_pb.ts"}, "export const Cog = {")
		})
	})
}

func runRows(t *testing.T, schemas, tests map[string]string) pdcli.Layout {
	t.Helper()
	x := require.New(t)
	l := genApp(t)
	for name, src := range schemas {
		x.NoError(os.WriteFile(filepath.Join(l.Root, "proto", "app", name+".proto"), []byte(src), 0o644))
	}
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

	var names []string
	for name, src := range tests {
		x.NoError(os.WriteFile(filepath.Join(l.Root, "cmd", name+"_test.go"), []byte(src), 0o644))
		names = append(names, name)
	}
	run := exec.CommandContext(t.Context(), "go", "test", "./cmd", "-run", "^("+strings.Join(names, "|")+")$", "-count=1", "-v")
	run.Dir = l.Root
	run.WaitDelay = 2 * time.Second
	out, err := run.CombinedOutput()
	x.NoError(err, "%s", out)
	for _, name := range names {
		x.Contains(string(out), "--- PASS: "+name+" ", "%s", out)
	}

	vet := exec.CommandContext(t.Context(), "go", "vet", ".", "./server/...", "./internal/ent/...")
	vet.Dir = l.Root
	out, err = vet.CombinedOutput()
	x.NoError(err, "%s", out)
	return l
}
