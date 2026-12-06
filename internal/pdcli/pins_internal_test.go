package pdcli

import "testing"

// TestAPinIsOfTheModuleADepNames: a dep of buf.yaml is a module and, after a
// colon, the label or commit it is taken at. A registry named with a port has
// a colon of its own, which is not that one: read as the reference, the
// module's pin was not found and an upgrade moved it to its label's newest.
func TestAPinIsOfTheModuleADepNames(t *testing.T) {
	for dep, want := range map[string]string{
		"buf.build/orm/orm":                   "buf.build/orm/orm",
		"buf.build/payday/payday:dev":         "buf.build/payday/payday",
		"buf.build/orm/orm:4015ba3ce642401a":  "buf.build/orm/orm",
		"bsr.acme.example:8443/acme/own":      "bsr.acme.example:8443/acme/own",
		"bsr.acme.example:8443/acme/own:main": "bsr.acme.example:8443/acme/own",
	} {
		if got := moduleOf(dep); got != want {
			t.Errorf("moduleOf(%q) = %q, not %q", dep, got, want)
		}
	}

	var app, payday bufLock
	app.Deps = append(app.Deps, struct {
		Name   string `yaml:"name"`
		Commit string `yaml:"commit"`
		Digest string `yaml:"digest"`
	}{Name: "bsr.acme.example:8443/acme/own", Commit: "0a"})
	got := pinned([]string{"bsr.acme.example:8443/acme/own:main"}, payday, app)
	if len(got) != 1 || got[0] != "bsr.acme.example:8443/acme/own:0a" {
		t.Errorf("an app's own module at a registry with a port is pinned %q, not where it was", got)
	}
}
