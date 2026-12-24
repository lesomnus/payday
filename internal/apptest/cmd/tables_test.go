package cmd_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	entmigrate "github.com/lesomnus/payday/internal/apptest/internal/ent/migrate"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
	"github.com/lesomnus/payday/pdid"
	pdtables "github.com/lesomnus/payday/tables"
)

// TestEveryTableIsListedOnce: `pd.Tables` is the tables a migration makes, each
// once, payday's among them, and in the order their rows can be deleted in. A
// table payday adds is one of them here, or this fails, before any app that
// purges by the list has it.
func TestEveryTableIsListedOnce(t *testing.T) {
	x := require.New(t)

	at := map[string]int{}
	listed := []string{}
	of := map[string]pdtables.Of{}
	for i, v := range pd.Tables {
		at[v.Name], of[v.Name] = i, v.Of
		listed = append(listed, v.Name)
		x.Contains([]pdtables.Of{pdtables.OfTenant, pdtables.Global, pdtables.OfPayday}, v.Of, v.Name)
	}

	made := []string{}
	for _, v := range entmigrate.Tables {
		made = append(made, v.Name)
		for _, k := range v.ForeignKeys {
			if k.RefTable.Name != v.Name {
				x.Less(at[v.Name], at[k.RefTable.Name], "%s holds a key to %s", v.Name, k.RefTable.Name)
			}
		}
	}
	x.ElementsMatch(made, listed)

	domains := []pdid.Domain{}
	for _, v := range pd.Tables {
		domains = append(domains, v.Domain)
	}
	slices.Sort(domains)
	x.Len(slices.Compact(domains), len(pd.Tables), "a domain is one table's")

	// Written out, so that a table that changes hands is somebody's decision.
	theirs := []string{}
	for k, v := range of {
		if v == pdtables.OfPayday {
			theirs = append(theirs, k)
		}
	}
	x.ElementsMatch([]string{"access", "archived", "audit", "outbox", "owed", "rowseal", "searchstale", "storemark"}, theirs)
	for _, v := range []string{"tenant", "holder", "event", "fact", "notificationrecord", "notificationreceiptrecord", "entitlement", "robot", "reading"} {
		x.Equal(pdtables.OfTenant, of[v], v)
	}
	x.Equal(pdtables.Global, of["fleet"])
}
