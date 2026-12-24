package pdcli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAClosedWriteNothingRefusesIsSaid: the schema closes a verb, and the
// layer that refuses it is on no stack of the app's.
func TestAClosedWriteNothingRefusesIsSaid(t *testing.T) {
	x := require.New(t)
	l := Layout{Work: t.TempDir(), Module: "github.com/acme/thing"}
	l.Root = l.Work
	write := func(name, call string) {
		x.NoError(os.WriteFile(filepath.Join(l.Work, name), []byte(`package cmd

import "github.com/acme/thing/server/pd"

var stack = []any{pd.AuditBuild(), `+call+`}
`), 0o644))
	}

	write("serve.go", "pd.GateBuild()")
	write("serve_test.go", "pd.ClosedBuild()")
	x.Empty(doctorClosed(l, nil), "a schema that closes nothing is asked nothing")
	vs := doctorClosed(l, []string{"Stint.Add"})
	x.Len(vs, 1)
	x.Contains(vs[0].String(), "Stint.Add")

	write("serve.go", "pd.ClosedBuild()")
	x.Empty(doctorClosed(l, []string{"Stint.Add"}))
}
