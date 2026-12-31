package rename_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/rename"
)

func TestPreviewMembers(t *testing.T) {
	t.Run("count rows once across paths and occurrences at each path", func(t *testing.T) {
		defer rename.Batch(1)()
		db, d := open(t)
		ctx := t.Context()
		x := require.New(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"list":[{"old":1},{"old":2,"new":4}],"map":{"x":{"old":3,"new":null}}}`),
			"b": lit(`{"list":[{"old":4},null,{"new":1}]}`),
			"c": lit(`{"elsewhere":{"old":20},"value":"old"}`),
			"d": "NULL",
		})
		rules := []rename.Member{
			{Table: "plan", Column: "v", Path: []string{"list"}, From: "old", To: "new"},
			{Table: "plan", Column: "v", Path: []string{"map", "*"}, From: "old", To: "new"},
		}
		before := stamps(t, db, d, "plan", "v")
		// Comparing the contents alone would let a dry run write and roll
		// back. PostgreSQL also refuses SELECT FOR UPDATE in this mode.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		on, off := "PRAGMA query_only = ON", "PRAGMA query_only = OFF"
		if d == dialect.Postgres {
			on, off = "SET default_transaction_read_only = on", "SET default_transaction_read_only = off"
		}
		exec(t, db, on)
		report, err := rename.PreviewMembers(ctx, db, d, rules)
		exec(t, db, off)
		x.NoError(err)
		x.Equal(before, stamps(t, db, d, "plan", "v"))
		x.Len(report, 1)
		v := report[0]
		x.Equal("plan", v.Table)
		x.Equal("v", v.Column)
		x.Equal(rename.ColumnPresent, v.Status)
		x.Equal(rename.MemberCounts{Rows: 2, Matches: 4, Coexisting: 2, RowsWithBoth: 1}, v.MemberCounts)
		x.Len(v.Members, 2)
		x.Equal(rules[0], v.Members[0].Member)
		x.Equal(rules[1], v.Members[1].Member)
		x.Equal(rename.MemberCounts{Rows: 2, Matches: 3, Coexisting: 1, RowsWithBoth: 1}, v.Members[0].MemberCounts)
		x.Equal(rename.MemberCounts{Rows: 1, Matches: 1, Coexisting: 1, RowsWithBoth: 1}, v.Members[1].MemberCounts)
		x.NoError(rename.Members(ctx, db, d, rules))
		after := stamps(t, db, d, "plan", "v")
		var written int64
		for id, b := range before {
			if after[id] != b {
				written++
			}
		}
		x.Equal(v.Rows, written)
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"list":[{"new":1},{"new":4}],"map":{"x":{"new":null}}}`,
			"b": `{"list":[{"new":4},null,{"new":1}]}`,
			"c": `{"elsewhere":{"old":20},"value":"old"}`,
		})
		again, err := rename.PreviewMembers(ctx, db, d, rules)
		x.NoError(err)
		x.Equal(rename.ColumnPresent, again[0].Status)
		x.Zero(again[0].MemberCounts)
		x.Equal(after, stamps(t, db, d, "plan", "v"))
	})
	t.Run("a later rule sees what an earlier one would do", func(t *testing.T) {
		db, d := open(t)
		ctx := t.Context()
		x := require.New(t)
		plans(t, db, "text", map[string]string{"a": lit(`{"first":1,"last":2}`)})
		exec(t, db, "ALTER TABLE plan ADD COLUMN other text", "UPDATE plan SET other = v")
		rules := []rename.Member{
			{Table: "plan", Column: "v", From: "first", To: "middle"},
			{Table: "plan", Column: "other", From: "middle", To: "last"},
			{Table: "plan", Column: "v", From: "middle", To: "last"},
			{Table: "plan", Column: "v", From: "middle", To: "last"},
		}
		got, err := rename.PreviewMembers(ctx, db, d, rules)
		x.NoError(err)
		x.Len(got, 2)
		x.Equal("v", got[0].Column)
		x.Equal("other", got[1].Column)
		x.Zero(got[1].MemberCounts)
		x.Len(got[0].Members, 3)
		x.Equal(rename.MemberCounts{Rows: 1, Matches: 2, Coexisting: 1, RowsWithBoth: 1}, got[0].MemberCounts)
		x.EqualValues(1, got[0].Members[1].Coexisting)
		x.Zero(got[0].Members[2].MemberCounts)
		equal(t, db, "plan", "v", map[string]string{"a": `{"first":1,"last":2}`})
		x.NoError(rename.Members(ctx, db, d, rules))
		equal(t, db, "plan", "v", map[string]string{"a": `{"last":2}`})
	})
	t.Run("missing table, missing column and zero matches", func(t *testing.T) {
		db, d := open(t)
		x := require.New(t)
		plans(t, db, "text", map[string]string{"a": lit(`{"name":"private-value","nested":{"dateExpires":"private-value"}}`)})
		rules := []rename.Member{
			{Table: "absent", Column: "v", From: "old", To: "new"},
			{Table: "plan", Column: "absent", From: "old", To: "new"},
			expires,
		}
		got, err := rename.PreviewMembers(t.Context(), db, d, rules)
		x.NoError(err)
		x.Len(got, 3)
		for i, st := range []rename.ColumnStatus{rename.TableMissing, rename.ColumnMissing, rename.ColumnPresent} {
			x.Equal(st, got[i].Status)
			x.Zero(got[i].MemberCounts)
			x.Len(got[i].Members, 1)
			x.Equal(rules[i], got[i].Members[0].Member)
		}
		x.NotContains(fmt.Sprint(got), "private-value")
	})
	t.Run("a failed preview has no partial counts or personal values", func(t *testing.T) {
		db, d := open(t)
		ctx := t.Context()
		x := require.New(t)
		plans(t, db, "text", map[string]string{"a": lit(`{"dateExpires":private-value}`)})
		exec(t, db, "ALTER TABLE plan ADD COLUMN good text", `UPDATE plan SET good = '{"dateExpires":"private-value"}'`)
		before := stamps(t, db, d, "plan", "v")
		first := expires
		first.Column = "good"
		result, err := rename.PreviewMembers(ctx, db, d, []rename.Member{first, expires})
		x.Nil(result)
		x.ErrorContains(err, "plan")
		x.ErrorContains(err, "column v")
		x.ErrorContains(err, "JSON")
		x.NotContains(err.Error(), "private-value")
		x.Equal(before, stamps(t, db, d, "plan", "v"))
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err = rename.PreviewMembers(canceled, db, d, []rename.Member{expires})
		x.ErrorIs(err, context.Canceled)
	})
	t.Run("no rules and an unknown dialect", func(t *testing.T) {
		got, err := rename.PreviewMembers(t.Context(), nil, "", nil)
		require.NoError(t, err)
		require.Empty(t, got)
		_, err = rename.PreviewMembers(t.Context(), nil, dialect.MySql, []rename.Member{expires})
		require.ErrorContains(t, err, "mysql")
	})
}
