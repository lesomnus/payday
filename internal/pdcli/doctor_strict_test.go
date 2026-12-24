package pdcli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestStrictFailsOnWhatIsNotAccepted: advice fails `pd doctor --strict` until
// its first line is in the file `--accept` names, and never without `--strict`.
// It is asked of the app payday is tried against, which generates and of which
// there is advice.
func TestStrictFailsOnWhatIsNotAccepted(t *testing.T) {
	x := require.New(t)
	dir := filepath.Join("..", "apptest")

	var advice []string
	for _, v := range pdcli.Doctor(t.Context(), must(pdcli.Discover(dir))) {
		x.False(v.Fatal, v.What)
		what, _, _ := strings.Cut(v.What, "\n")
		advice = append(advice, what)
	}
	x.NotEmpty(advice, "with no advice this holds nothing")

	run, accept := doctoring(t, dir)

	out, err := run()
	x.NoError(err)
	x.Contains(out, advice[0])

	out, err = run("--strict")
	x.ErrorContains(err, "--strict")
	x.Contains(out, advice[0])

	// All but one.
	out, err = run("--strict", "--accept", accept(advice[1:]...))
	x.ErrorContains(err, "1 found")
	x.Contains(out, advice[0])

	// All, beside a comment, and a sentence no finding says: which is told, and
	// fails nothing.
	list := accept(append([]string{"# read, and decided", "", "  what was fixed since"}, advice...)...)
	out, err = run("--strict", "--accept", list)
	x.NoError(err)
	x.NotContains(out, advice[0])
	x.Contains(out, "nothing found says it: what was fixed since\n")
	x.NotContains(out, "read, and decided")

	_, err = run("--accept", list)
	x.ErrorContains(err, "there is no --strict")
	_, err = run("--strict", "--accept", list+".none")
	x.ErrorIs(err, os.ErrNotExist)
}

// TestWhatStopsAGenerationIsNotAccepted: a buf.yaml that depends on nothing payday
// imports fails whatever the file says.
func TestWhatStopsAGenerationIsNotAccepted(t *testing.T) {
	x := require.New(t)
	dir, l := scaffold(t, x)
	x.NoError(os.WriteFile(filepath.Join(dir, "buf.yaml"), []byte("version: v2\n"), 0o644))

	var all []string
	for _, v := range pdcli.Doctor(t.Context(), l) {
		what, _, _ := strings.Cut(v.What, "\n")
		all = append(all, what)
	}

	run, accept := doctoring(t, dir)
	out, err := run("--strict", "--accept", accept(all...))
	x.ErrorContains(err, "would stop a generation")
	x.NotContains(out, "nothing found says it")
}

// doctoring is `pd doctor` on `dir`, with what it printed, and a file for
// `--accept` that holds some lines.
func doctoring(t *testing.T, dir string) (run func(args ...string) (string, error), accept func(lines ...string) string) {
	list := filepath.Join(t.TempDir(), "accepted")

	run = func(args ...string) (string, error) {
		out := &strings.Builder{}
		c := pdcli.NewCmdRoot()
		c.Writer = out
		err := c.Run(t.Context(), append(append([]string{"doctor"}, args...), dir))

		return out.String(), err
	}
	accept = func(lines ...string) string {
		require.NoError(t, os.WriteFile(list, []byte(strings.Join(lines, "\n")+"\n"), 0o644))

		return list
	}

	return run, accept
}
