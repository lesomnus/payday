package compat_test

import (
	"testing"

	"github.com/lesomnus/payday/internal/compat"
	"github.com/stretchr/testify/require"
)

func TestGone(t *testing.T) {
	before := "a: func A()\na: func B()\n"
	require.Empty(t, compat.Gone(before, before+"a: func C()\n"), "an addition is nothing gone")
	require.Equal(t, []string{"a: func B()"}, compat.Gone(before, "a: func A()\na: func B(int)\n"), "a changed signature is the old one gone")
	require.Empty(t, compat.Gone("", "a: func A()\n"), "a main with no record has nothing to lose")
}

func TestJudge(t *testing.T) {
	generated := compat.Change{Generated: []string{"internal/apptest/server/pd/pd.g.go"}, Before: 3, After: 3}
	gone := compat.Change{Gone: []string{"github.com/lesomnus/payday/gate: func Wrap(x int)"}, Before: 3, After: 3}
	module := compat.Change{Modules: []string{"github.com/protobuf-orm/protoc-gen-orm-ent a -> b"}, Before: 3, After: 3}

	t.Run("nothing changed", func(t *testing.T) {
		require.NoError(t, compat.Judge(compat.Change{Before: 3, After: 3}))
	})
	for name, c := range map[string]compat.Change{"generated": generated, "gone": gone, "module": module} {
		t.Run(name+", unanswered", func(t *testing.T) {
			err := compat.Judge(c)
			require.Error(t, err)
			require.ErrorContains(t, err, "Raise version.Contract to 4")
			require.ErrorContains(t, err, compat.Record)
		})
		t.Run(name+", the contract raised", func(t *testing.T) {
			c := c
			c.After = 4
			require.NoError(t, compat.Judge(c))
		})
		t.Run(name+", recorded", func(t *testing.T) {
			c := c
			c.Recorded = []string{"## gate.Wrap takes an int"}
			require.NoError(t, compat.Judge(c))
		})
	}
	t.Run("the failure says what changed", func(t *testing.T) {
		require.ErrorContains(t, compat.Judge(generated), "internal/apptest/server/pd/pd.g.go")
		require.ErrorContains(t, compat.Judge(gone), "gate: func Wrap(x int)")
		require.ErrorContains(t, compat.Judge(module), "protoc-gen-orm-ent a -> b")
	})
	t.Run("the contract goes back", func(t *testing.T) {
		require.ErrorContains(t, compat.Judge(compat.Change{Before: 3, After: 2}), "never goes back")
	})
	t.Run("the contract moves by more than one", func(t *testing.T) {
		require.ErrorContains(t, compat.Judge(compat.Change{Before: 3, After: 5, Generated: generated.Generated}), "moves by one")
	})
}
