package cli

// The search engine this app can name, `search.engine: opensearch`: the
// adapter registers the name as it is linked (payday#380). Without this line a
// deployment that names it is told the binary has no such engine.
//
// It is here and not in `cmd` for the reason the driver beside it is: `cmd` is
// imported by the sandbox for `Build`, and an adapter named there would be
// linked into the page, which names no engine and could not reach one --
// `TestTheSandboxCarriesNoEngine` says so when it slips.
import _ "github.com/lesomnus/payday/search/searchopensearch"
