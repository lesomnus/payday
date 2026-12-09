package pdcli

import (
	"fmt"
	"strings"
)

// assetPkg is the files' runtime.
const assetPkg = "github.com/lesomnus/payday/asset"

// doctorAssets says when the schema has columns that are files and nothing
// compares them with what the store holds (payday#416): `pd.AssetSweeping`
// is called nowhere in the app's own Go.
//
// Quiet in the direction that costs room and not files. An app wired before
// the comparison was written runs `asset.Sweeping`, which sweeps the uploads
// nobody claimed and nothing else: every file a row lets go of -- a row erased
// for good, a field changed or cleared, a write that failed after its claim
// -- stays in its tenant's namespace for good, downloadable by whoever kept
// its digest, and nothing says so.
//
// Read off the app's own Go, as the meters' are ([doctorMeters]): whether
// the generated function is called, outside the app's tests. Not which store
// it is handed, nor whether what it answers reaches a spin list: the call is
// the line the fix is, and an app that calls it and does not spin it has
// written something stranger than a line left over from an earlier payday.
// `cols` is the schema's, by [pdgen.Schema.AssetColumns].
func doctorAssets(l Layout, cols []string) []Finding {
	if len(cols) == 0 {
		return nil
	}

	w := readWiring(l, assetPkg, "", "AssetSweeping")
	if w.called {
		return nil
	}

	return []Finding{{
		What: fmt.Sprintf("the schema has files -- %s -- and nothing compares them with what the rows refer to: "+
			"`pd.AssetSweeping` is called nowhere, so a file a row lets go of stays in its tenant's namespace for good "+
			"(`asset.Sweeping` sweeps the uploads and nothing else)", strings.Join(cols, ", ")),
		Fix: `s.Spin = append(s.Spin, pd.AssetSweeping(client, s.Assets, c.Assets.Every))

in place of asset.Sweeping(s.Assets, c.Assets.Every). A digest the app keeps in a
column of its own is said with pd.AssetsReferredBy; docs/migrating.md has the rest.`,
	}}
}
