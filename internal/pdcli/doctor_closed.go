package pdcli

import (
	"fmt"
	"strings"
)

// doctorClosed says when the schema closes writes to callers and no stack has
// the layer that refuses them, so a caller is served what the schema says none
// is. `closes` is [pdgen.Schema.Closes].
//
// It asks whether `pd.ClosedBuild` is called at all, and not on which stack:
// which of them refuses is the app's to choose.
func doctorClosed(l Layout, closes []string) []Finding {
	if len(closes) == 0 || readWiring(l, "", "", "ClosedBuild").called {
		return nil
	}

	return []Finding{{
		What: fmt.Sprintf("the schema says callers do not make these writes -- %s -- and nothing refuses them: "+
			"`pd.ClosedBuild` is called nowhere", strings.Join(closes, ", ")),
		Fix: "stacked, err := app.Build(walled.WithWatch(w), /* your layers */ pd.AuditBuild(), pd.GateBuild(pd.GateAssets(assets)), pd.ClosedBuild())",
	}}
}
