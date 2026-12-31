package rename_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/protobuf-orm/ent/dialect"
	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/rename"
)

// jsonType is the type a message's column has where the store makes it:
// `jsonb` on PostgreSQL, and on SQLite `json`, which is text.
func jsonType(d string) string {
	if d == dialect.Postgres {
		return "jsonb"
	}
	return "json"
}

// texts is what `column` of `table` holds, by `id`, as text: NULL is absent.
func texts(t *testing.T, db *sql.DB, table, column string) map[string]string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), `SELECT id, CAST(`+column+` AS text) FROM `+table)
	require.NoError(t, err)
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var id string
		var v sql.NullString
		require.NoError(t, rows.Scan(&id, &v))
		if v.Valid {
			out[id] = v.String
		}
	}
	require.NoError(t, rows.Err())

	return out
}

// stamps is what moves when a row of `table` is written, by `id`: on
// PostgreSQL the transaction that wrote it and where it is, which an UPDATE
// moves whatever it writes; on SQLite the bytes `column` holds, which this
// test writes as nothing re-encoding them would.
func stamps(t *testing.T, db *sql.DB, d, table, column string) map[string]string {
	t.Helper()

	q := `SELECT id, COALESCE(` + column + `, 'NULL') FROM ` + table
	if d == dialect.Postgres {
		q = `SELECT id, xmin::text || ' ' || ctid::text FROM ` + table
	}
	rows, err := db.QueryContext(t.Context(), q)
	require.NoError(t, err)
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var id, v string
		require.NoError(t, rows.Scan(&id, &v))
		out[id] = v
	}
	require.NoError(t, rows.Err())

	return out
}

// plans is a table of the test's own, its column `v` of `kind`, holding
// `vs` by id.
func plans(t *testing.T, db *sql.DB, kind string, vs map[string]string) {
	t.Helper()

	exec(t, db, `CREATE TABLE plan (id text NOT NULL, v `+kind+` NULL)`)
	for id, v := range vs {
		_, err := db.ExecContext(t.Context(), `INSERT INTO plan (id, v) VALUES ('`+id+`', `+v+`)`)
		require.NoError(t, err, v)
	}
}

// lit is `v` as an SQL literal.
func lit(v string) string {
	return `'` + strings.ReplaceAll(v, `'`, `''`) + `'`
}

// equal holds what `column` of `table` holds to `want`, as JSON: a value
// whose members are the same is the same, whatever their order and spacing.
func equal(t *testing.T, db *sql.DB, table, column string, want map[string]string) {
	t.Helper()

	got := texts(t, db, table, column)
	require.Len(t, got, len(want), "%v", got)
	for id, w := range want {
		g, ok := got[id]
		require.True(t, ok, "row %s holds nothing", id)
		require.JSONEq(t, w, g, "row %s", id)
	}
}

var expires = rename.Member{Table: "plan", Column: "v", From: "dateExpires", To: "dateExpired"}

func TestMembers(t *testing.T) {
	t.Run("a member of the column's own message is carried, with its value", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"dateExpires":"2026-12-01T00:00:00Z","name":"a"}`),
			"b": lit(`{"name":"b"}`),
		})

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"dateExpired":"2026-12-01T00:00:00Z","name":"a"}`,
			"b": `{"name":"b"}`,
		})

		t.Run("and carrying it again changes nothing", func(t *testing.T) {
			x := require.New(t)
			was := stamps(t, db, d, "plan", "v")
			x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
			x.Equal(was, stamps(t, db, d, "plan", "v"))
		})
	})

	t.Run("one two objects down", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"device":{"probation":{"dateEnds":"2026-12-01T00:00:00Z","why":"new"}},"dateEnds":"top"}`),
		})

		v := rename.Member{Table: "plan", Column: "v", Path: []string{"device", "probation"}, From: "dateEnds", To: "dateEnded"}
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{v}))
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"device":{"probation":{"dateEnded":"2026-12-01T00:00:00Z","why":"new"}},"dateEnds":"top"}`,
		})
	})

	t.Run("one inside a list, in every value of it", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"tier":{"plans":[{"dateEnds":"1"},{"name":"none"},{"dateEnds":"3"}]}}`),
			// A column that holds a list of messages is a list at the top.
			"b": lit(`[{"dateEnds":"1"},{"dateEnds":"2"}]`),
		})

		v := rename.Member{Table: "plan", Column: "v", Path: []string{"tier", "plans"}, From: "dateEnds", To: "dateEnded"}
		top := rename.Member{Table: "plan", Column: "v", From: "dateEnds", To: "dateEnded"}
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{v, top}))
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"tier":{"plans":[{"dateEnded":"1"},{"name":"none"},{"dateEnded":"3"}]}}`,
			"b": `[{"dateEnded":"1"},{"dateEnded":"2"}]`,
		})
	})

	t.Run("one inside a map, in every value of it", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"byName":{"x":{"dateEnds":"1"},"y":{"dateEnds":"2"},"z":{}},"dateEnds":"top"}`),
		})

		v := rename.Member{Table: "plan", Column: "v", Path: []string{"byName", "*"}, From: "dateEnds", To: "dateEnded"}
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{v}))
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"byName":{"x":{"dateEnded":"1"},"y":{"dateEnded":"2"},"z":{}},"dateEnds":"top"}`,
		})
	})

	t.Run("one held under both names keeps the new one", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"dateExpires":"before","dateExpired":"after"}`),
		})

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		equal(t, db, "plan", "v", map[string]string{"a": `{"dateExpired":"after"}`})
	})

	t.Run("a row it does not change is not written", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			// Written as nothing re-encoding it would, so that on SQLite a
			// write shows in its bytes.
			"never": lit(`{ "name" : "never",  "z": 1, "a": 2 }`),
			// The name, at another path, and as a value.
			"elsewhere": lit(`{ "other" : { "dateExpires" : "x" }, "note": "dateExpires" }`),
			"null":      `NULL`,
			"changed":   lit(`{"dateExpires":"x"}`),
		})
		was := stamps(t, db, d, "plan", "v")

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		now := stamps(t, db, d, "plan", "v")
		for _, id := range []string{"never", "elsewhere", "null"} {
			x.Equal(was[id], now[id], "row %s was written", id)
		}
		x.NotEqual(was["changed"], now["changed"])

		got := texts(t, db, "plan", "v")
		x.NotContains(got, "null", "NULL is no longer NULL")
		x.JSONEq(`{"other":{"dateExpires":"x"},"note":"dateExpires"}`, got["elsewhere"])
		x.JSONEq(`{"dateExpired":"x"}`, got["changed"])
	})

	t.Run("a null or a scalar where an object is looked for changes nothing there", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		// Each holds the old name in quotes, so each is read.
		vs := map[string]string{
			"null":   `{"device":null,"note":"dateEnds"}`,
			"string": `{"device":"dateEnds"}`,
			"number": `{"device":{"probation":7},"note":"dateEnds"}`,
			"list":   `{"device":[1,"dateEnds",null]}`,
			"json":   `null`,
		}
		rows := map[string]string{}
		for id, v := range vs {
			rows[id] = lit(v)
		}
		plans(t, db, jsonType(d), rows)
		was := stamps(t, db, d, "plan", "v")

		v := rename.Member{Table: "plan", Column: "v", Path: []string{"device", "probation"}, From: "dateEnds", To: "dateEnded"}
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{v}))
		x.Equal(was, stamps(t, db, d, "plan", "v"))
		equal(t, db, "plan", "v", vs)
	})

	t.Run("two members of one column are carried in one call", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(`{"dateExpires":"1","device":{"dateSeen":"2"}}`),
			"b": lit(`{"device":{"dateSeen":"3"}}`),
		})

		seen := rename.Member{Table: "plan", Column: "v", Path: []string{"device"}, From: "dateSeen", To: "dateLastSeen"}
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires, seen}))
		equal(t, db, "plan", "v", map[string]string{
			"a": `{"dateExpired":"1","device":{"dateLastSeen":"2"}}`,
			"b": `{"device":{"dateLastSeen":"3"}}`,
		})
	})

	t.Run("no number is rewritten", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		literals := map[string]string{
			"asString": `"9007199254740993"`,
			"big":      `12345678901234567890123`,
			"double":   `0.1000000000000000055511151231257827`,
		}
		plans(t, db, jsonType(d), map[string]string{
			"a": lit(fmt.Sprintf(`{"dateExpires":"x","asString":%s,"big":%s,"double":%s}`,
				literals["asString"], literals["big"], literals["double"])),
		})

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		got := texts(t, db, "plan", "v")["a"]

		dec := json.NewDecoder(strings.NewReader(got))
		dec.UseNumber()
		v := map[string]any{}
		x.NoError(dec.Decode(&v))
		x.Equal("x", v["dateExpired"])
		x.Equal("9007199254740993", v["asString"])
		x.Equal(json.Number(literals["big"]), v["big"])
		x.Equal(json.Number(literals["double"]), v["double"])
		if d == dialect.SQLite {
			// What this wrote, as it wrote it.
			for k, l := range literals {
				x.Contains(got, `"`+k+`":`+l)
			}
		}
	})

	t.Run("more rows than one batch are all carried", func(t *testing.T) {
		x := require.New(t)
		defer rename.Batch(3)()
		db, d := open(t)
		rows := map[string]string{}
		want := map[string]string{}
		for i := range 11 {
			id := fmt.Sprintf("r%02d", i)
			if i%4 == 1 {
				rows[id] = lit(`{"name":"` + id + `"}`)
				want[id] = `{"name":"` + id + `"}`
				continue
			}
			rows[id] = lit(`{"dateExpires":"` + id + `"}`)
			want[id] = `{"dateExpired":"` + id + `"}`
		}
		plans(t, db, jsonType(d), rows)

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		equal(t, db, "plan", "v", want)

		t.Run("and carrying them again changes nothing", func(t *testing.T) {
			x := require.New(t)
			was := stamps(t, db, d, "plan", "v")
			x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
			x.Equal(was, stamps(t, db, d, "plan", "v"))
		})
	})

	t.Run("a database that holds none of them is left as it is", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}), "no table")
		exec(t, db, `CREATE TABLE plan (id text NOT NULL, other text NULL)`)
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}), "no column")
		x.NoError(rename.Members(t.Context(), db, d, nil))
		x.Equal([]string{"id", "other"}, columnsOf(t, db, d, "plan"))
	})

	t.Run("a value that is not JSON is refused, and what it holds is not said", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, "text", map[string]string{
			"a": lit(`{"dateExpires": Ada Lovelace}`),
		})

		err := rename.Members(t.Context(), db, d, []rename.Member{expires})
		x.Error(err)
		x.ErrorContains(err, "plan")
		x.ErrorContains(err, "column v")
		x.ErrorContains(err, "not JSON")
		if d == dialect.Postgres {
			x.ErrorContains(err, "ctid (0,1)")
		} else {
			x.ErrorContains(err, "rowid 1")
		}
		x.NotContains(err.Error(), "Ada")
		x.NotContains(err.Error(), "Lovelace")
	})

	t.Run("a text column is carried as text", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		plans(t, db, "text", map[string]string{"a": lit(`{"dateExpires":"x"}`)})

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		x.Equal(map[string]string{"a": `{"dateExpired":"x"}`}, texts(t, db, "plan", "v"))
	})

	t.Run("a json column of PostgreSQL's is carried as json", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		if d != dialect.Postgres {
			t.Skip("SQLite's json is text, which the rest of this test is")
		}
		plans(t, db, "json", map[string]string{"a": lit(`{"dateExpires":"x","n":1.50}`)})

		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		x.Equal(map[string]string{"a": `{"dateExpired":"x","n":1.50}`}, texts(t, db, "plan", "v"))
	})

	t.Run("a column of bytes is not one this rewrites", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		if d == dialect.Postgres {
			plans(t, db, "bytea", map[string]string{"a": `convert_to('{"dateExpires":"x"}', 'UTF8')`})
			_, err := rename.PreviewMembers(t.Context(), db, d, []rename.Member{expires})
			x.ErrorContains(err, "bytea")
			x.ErrorContains(rename.Members(t.Context(), db, d, []rename.Member{expires}), "nothing here rewrites a member of a bytea column")
			return
		}

		// SQLite has no column type to refuse; a value of bytes is not read.
		plans(t, db, "blob", map[string]string{"a": `CAST('{"dateExpires":"x"}' AS BLOB)`})
		was := stamps(t, db, d, "plan", "v")
		preview, err := rename.PreviewMembers(t.Context(), db, d, []rename.Member{expires})
		x.NoError(err)
		x.Zero(preview[0].MemberCounts)
		x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
		x.Equal(was, stamps(t, db, d, "plan", "v"))
	})

	t.Run("a table of SQLite's without a rowid is refused", func(t *testing.T) {
		x := require.New(t)
		db, d := open(t)
		if d != dialect.SQLite {
			t.Skip("PostgreSQL finds every row by its ctid")
		}
		exec(t, db, `CREATE TABLE plan (id text PRIMARY KEY, v json NULL) WITHOUT ROWID`)

		_, err := rename.PreviewMembers(t.Context(), db, d, []rename.Member{expires})
		x.ErrorContains(err, "WITHOUT ROWID")
		x.ErrorContains(rename.Members(t.Context(), db, d, []rename.Member{expires}), "WITHOUT ROWID")
	})

	t.Run("a column of SQLite's named as the rowid is not what a row is found by", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			cols string
			// set is the columns both rows hold 7 in.
			set []string
		}{
			{"rowid", `rowid integer`, []string{"rowid"}},
			{"in another case", `RowID integer`, []string{"RowID"}},
			{"rowid and _rowid_", `rowid integer, _rowid_ integer`, []string{"rowid", "_rowid_"}},
			{"rowid and oid", `rowid integer, oid integer`, []string{"rowid", "oid"}},
			{"generated", `n integer, rowid integer GENERATED ALWAYS AS (n) VIRTUAL`, []string{"n"}},
			{"all three, one of them the key", `rowid integer, _rowid_ integer, oid INTEGER PRIMARY KEY`, []string{"rowid", "_rowid_"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				x := require.New(t)
				db, d := open(t)
				if d != dialect.SQLite {
					t.Skip("PostgreSQL finds every row by its ctid")
				}
				exec(t, db, `CREATE TABLE plan (id text NOT NULL, v json NULL, `+tc.cols+`)`)
				into := `INSERT INTO plan (id, v, ` + strings.Join(tc.set, ", ") + `) VALUES (`
				sevens := strings.Repeat(", 7", len(tc.set)) + `)`
				exec(t, db, into+`'a', '{"dateExpires":"x","name":"a"}'`+sevens)
				exec(t, db, into+`'b', '{ "name" : "b" }'`+sevens)
				exec(t, db, into+`'c', '{"dateExpires":"z","name":"c"}'`+sevens)

				want := map[string]string{
					"a": `{"dateExpired":"x","name":"a"}`,
					"b": `{ "name" : "b" }`,
					"c": `{"dateExpired":"z","name":"c"}`,
				}
				// In batches of one, so that rows found by a value they share
				// would be passed over as well. The second changes nothing.
				defer rename.Batch(1)()
				preview, err := rename.PreviewMembers(t.Context(), db, d, []rename.Member{expires})
				x.NoError(err)
				x.EqualValues(2, preview[0].Rows)
				for range 2 {
					x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
					x.Equal(want, texts(t, db, "plan", "v"))
				}
			})
		}
	})

	t.Run("a table of SQLite's that leaves the rowid no name is refused before any is changed", func(t *testing.T) {
		for _, tc := range []struct{ name, cols string }{
			{"three ordinary columns", `rowid integer, _rowid_ integer, oid integer`},
			// Which SQLite does not make the rowid, for all its type says.
			{"a descending key", `rowid INTEGER PRIMARY KEY DESC, _rowid_ integer, oid integer`},
			{"a key of two columns", `rowid integer, _rowid_ integer, oid integer, PRIMARY KEY (rowid, oid)`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				x := require.New(t)
				db, d := open(t)
				if d != dialect.SQLite {
					t.Skip("PostgreSQL finds every row by its ctid")
				}
				plans(t, db, "json", map[string]string{"a": lit(`{"dateExpires":"x"}`)})
				exec(t, db, `CREATE TABLE taken (id text NOT NULL, v json NULL, `+tc.cols+`)`)
				exec(t, db, `INSERT INTO taken (id, v, rowid, _rowid_, oid) VALUES ('a', '{"dateExpires":"x"}', 7, 7, 7)`)

				taken := expires
				taken.Table = "taken"
				err := rename.Members(t.Context(), db, d, []rename.Member{expires, taken})
				x.ErrorContains(err, "column v of taken")
				x.ErrorContains(err, "rowid, _rowid_ and oid")

				was := map[string]string{"a": `{"dateExpires":"x"}`}
				x.Equal(was, texts(t, db, "taken", "v"))
				x.Equal(was, texts(t, db, "plan", "v"), "the table before it was changed")
			})
		}
	})

	t.Run("a row of SQLite's is carried whatever the sign of its key", func(t *testing.T) {
		// All in one batch, and with 0 the last of a batch, the first of one,
		// and one of its own.
		for _, n := range []int{1000, 3, 2, 1} {
			t.Run(fmt.Sprintf("in batches of %d", n), func(t *testing.T) {
				x := require.New(t)
				defer rename.Batch(n)()
				db, d := open(t)
				if d != dialect.SQLite {
					t.Skip("PostgreSQL finds every row by its ctid")
				}
				exec(t, db, `CREATE TABLE plan (id INTEGER PRIMARY KEY, v json NULL)`)
				want := map[string]string{}
				for _, id := range []string{"-9223372036854775808", "-1", "0", "1", "9223372036854775807"} {
					exec(t, db, `INSERT INTO plan (id, v) VALUES (`+id+`, '{"dateExpires":"`+id+`"}')`)
					want[id] = `{"dateExpired":"` + id + `"}`
				}

				preview, err := rename.PreviewMembers(t.Context(), db, d, []rename.Member{expires})
				x.NoError(err)
				x.EqualValues(len(want), preview[0].Rows)
				// The second changes nothing.
				for range 2 {
					x.NoError(rename.Members(t.Context(), db, d, []rename.Member{expires}))
					x.Equal(want, texts(t, db, "plan", "v"))
				}
			})
		}
	})

	t.Run("a database of another kind is refused", func(t *testing.T) {
		x := require.New(t)
		db, _ := open(t)

		x.ErrorContains(rename.Members(t.Context(), db, dialect.MySql, []rename.Member{expires}), "mysql")
	})
}

func TestWalk(t *testing.T) {
	for _, tc := range []struct {
		name     string
		in       string
		path     []string
		from, to string
		want     string
		changed  bool
	}{
		{"a member of the message", `{"a":1,"b":2}`, nil, "a", "c", `{"c":1,"b":2}`, true},
		{"its value whatever it is", `{"a":{"x":[1,{"y":null}]}}`, nil, "a", "c", `{"c":{"x":[1,{"y":null}]}}`, true},
		{"both held keeps the new one", `{"a":1,"c":2}`, nil, "a", "c", `{"c":2}`, true},
		{"the new one alone is left", `{"c":2}`, nil, "a", "c", `{"c":2}`, false},
		{"neither is left", `{"b":2}`, nil, "a", "c", `{"b":2}`, false},
		{"down a path", `{"p":{"q":{"a":1}},"a":0}`, []string{"p", "q"}, "a", "c", `{"p":{"q":{"c":1}},"a":0}`, true},
		{"not at another path", `{"p":{"a":1}}`, []string{"q"}, "a", "c", `{"p":{"a":1}}`, false},
		{"not above the path", `{"a":1,"p":{}}`, []string{"p"}, "a", "c", `{"a":1,"p":{}}`, false},
		{"a list is gone into", `{"p":[{"a":1},{"b":2},{"a":3}]}`, []string{"p"}, "a", "c", `{"p":[{"c":1},{"b":2},{"c":3}]}`, true},
		{"a list at the top", `[{"a":1},{"a":2}]`, nil, "a", "c", `[{"c":1},{"c":2}]`, true},
		{"a list on the way", `{"p":[{"q":{"a":1}},{"q":null}]}`, []string{"p", "q"}, "a", "c", `{"p":[{"q":{"c":1}},{"q":null}]}`, true},
		{"a map's every value", `{"m":{"x":{"a":1},"y":{"a":2},"z":3}}`, []string{"m", "*"}, "a", "c", `{"m":{"x":{"c":1},"y":{"c":2},"z":3}}`, true},
		{"a map's key is not a member", `{"m":{"a":{"b":1}}}`, []string{"m", "*"}, "a", "c", `{"m":{"a":{"b":1}}}`, false},
		{"a null on the way", `{"p":null}`, []string{"p"}, "a", "c", `{"p":null}`, false},
		{"a scalar on the way", `{"p":"a"}`, []string{"p"}, "a", "c", `{"p":"a"}`, false},
		{"a scalar at the top", `7`, nil, "a", "c", `7`, false},
		{"a null at the top", `null`, nil, "a", "c", `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := require.New(t)

			dec := json.NewDecoder(strings.NewReader(tc.in))
			dec.UseNumber()
			var v any
			x.NoError(dec.Decode(&v))

			x.Equal(tc.changed, rename.Walk(v, tc.path, tc.from, tc.to))
			out, err := json.Marshal(v)
			x.NoError(err)
			x.JSONEq(tc.want, string(out))
		})
	}
}
