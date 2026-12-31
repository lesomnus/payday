package rename

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/protobuf-orm/ent/dialect"
)

// Member is one member of a message a column holds, which an earlier build
// wrote under another name.
//
// The names are the ones in the column, which are protobuf's JSON names: a
// field `date_expires` is stored as `dateExpires`, and that is what is written
// here. A field with a `json_name` of its own is stored by that one.
type Member struct {
	// Table is the table the column is on, and Column the column that holds
	// the message, each by the name it has now.
	Table  string
	Column string

	// Path goes from the column's message down to the message that holds the
	// member: each member gone into, by the name this build writes it under.
	// It is empty for a member of the column's own message.
	//
	// A member that is a list is gone into without a step of its own, into
	// each of its values: a JSON array is a repeated field and nothing else.
	// A map is an object, as a message is, and cannot be told from one, so it
	// takes a step that says so: "*", which is every value of it.
	Path []string

	// From is the name an earlier build wrote it under, and To the one this
	// build writes it under.
	From string
	To   string
}

// batch is how many rows one transaction of [Members] reads and writes: a
// table of any size is neither read into memory at once nor held in one
// transaction. A variable so that a test can lower it.
var batch = 1000

// Members carries each member of `vs` that a column of `db` holds under its
// old name to its new one, with its value, and does nothing where it finds
// none. So it is the same call on a database made by any earlier build, by
// this one, and on an empty one, as often as it is made.
//
// [PreviewMembers] counts the changes before a deployment runs this pass.
//
// # Why
//
// A message a field holds that is not an edge is kept in one column as its
// protobuf JSON, and the names in that JSON are the storage: a field renamed
// in the schema is a build that reads every row written before as never
// having had a value, since a name the message no longer has is skipped and
// not refused. Nothing fails. The column keeps its name, so [Columns] has
// nothing to move: what moved is inside it.
//
// # What it does
//
// For each column of `vs`, all its members in one pass of its rows. A row is
// read when its text holds one of the old names in quotes -- every row there
// is to change, and usually few others -- and NULL is not read. Each is
// decoded, walked down each member's path, and at the message the path
// reaches the member under its old name alone is renamed, its value as it
// was. One held under both names is a row a build after the rename wrote, and
// the new name is kept and the old dropped: the new one is what this build
// has been reading. A path that finds no such member, a null, or a value that
// is not an object where one is looked for changes nothing there: a row that
// never held the member is the common case.
//
// A row is written back only if it changed. No number is rewritten -- a
// 64-bit integer protobuf writes as a string stays one, and a double keeps
// every digit it was written with -- and nothing is escaped for HTML. The
// order of a row's members is not kept: `jsonb` keeps none, and protobuf
// reads by name.
//
// It is done here, a row at a time, and not in SQL: the two databases' JSON
// functions differ, and neither renames a member inside a list simply. A row
// is found again by its address, which needs nothing of the table's key:
// `ctid` on PostgreSQL, read `FOR UPDATE` in the transaction that writes it,
// and the rowid on SQLite, whatever its sign. SQLite calls that `rowid`,
// `_rowid_` and `oid`, and a column a table declares under one of them takes
// the name from it, unless it is the table's `INTEGER PRIMARY KEY`, which is
// the rowid; one the table leaves is used. A table `WITHOUT ROWID` is
// refused, and so is one that takes all three names, both before a row of any
// table of `vs` is changed. The rows are taken a thousand at a time by address, each batch one transaction, so a
// pass that stops halfway leaves the rest for the next call, which is the
// same call. On PostgreSQL a value is written back as the column's own type:
// `jsonb`, `json`, or text; a column of any other type is refused.
//
// A value that is not JSON is an error that names the table, the column and
// the row's address, and nothing of what it holds, which may be about a
// person.
//
// # What it does not do
//
// It does not know the schema. A table or a column `db` does not hold is a
// database no build made it in yet, and nothing is done; and a path that
// names nothing is silence, not an error. So an app holds its list to its
// descriptors with a test of its own: each path walked down the column's
// message descriptor by JSON name reaches a message with a field whose JSON
// name is To and none whose JSON name is From.
//
// It does not carry a rename inside a `google.protobuf.Any` or a `Struct`.
//
// And nothing refuses the old name after it. A process of the build before,
// still running once the pass is done, goes on writing the old name into the
// column -- where a renamed column fails it loudly -- and its rows read as
// without the member until the next migration's pass carries them. Where that
// matters, stop the old build first.
//
// It is run before a migration, by one process at a time, as the migration
// is, and after [Tables] and [Columns]: a column is found on its table by the
// name each has now.
func Members(ctx context.Context, db *sql.DB, d string, vs []Member) error {
	s, cols, err := memberColumns(ctx, db, d, vs)
	if err != nil {
		return err
	}
	for _, c := range cols {
		if err := members(ctx, db, s, c.table, c.column, c.rules); err != nil {
			return fmt.Errorf("members of column %s of %s: %w", c.column, c.table, err)
		}
	}
	return nil
}

type memberColumn struct {
	table, column string
	rules         []Member
}

// Both passes must group the same rules in the same order. The first
// rename in a row can change what the next one finds.
func memberColumns(ctx context.Context, db *sql.DB, d string, vs []Member) (store, []memberColumn, error) {
	if len(vs) == 0 {
		return nil, nil, nil
	}
	var s store
	switch d {
	case dialect.Postgres:
		s = pgStore{}
	case dialect.SQLite:
		v, err := newSqliteStore(ctx, db, vs)
		if err != nil {
			return nil, nil, err
		}
		s = v
	default:
		return nil, nil, fmt.Errorf("nothing here rewrites the members of a %q database", d)
	}
	type at struct{ table, column string }
	var cols []memberColumn
	index := map[at]int{}
	for _, v := range vs {
		k := at{v.Table, v.Column}
		i, ok := index[k]
		if !ok {
			i = len(cols)
			index[k] = i
			cols = append(cols, memberColumn{table: v.Table, column: v.Column})
		}
		cols[i].rules = append(cols[i].rules, v)
	}
	return s, cols, nil
}

// store is what reading and writing a column's rows by address takes on one
// kind of database.
type store interface {
	// kind is how a value is written back to the column, and false for a
	// column `db` does not hold.
	kind(ctx context.Context, db *sql.DB, table, column string) (string, bool, error)

	// start is what `after` is for the first batch, which reads from the
	// first row on.
	start() string

	// read is up to `n` rows after the address `after` whose text holds one
	// of `needles`, in address order, as addresses and their text. Only
	// the writing pass requests row locks, on the transaction that writes.
	read(ctx context.Context, db querier, table, column, after string, needles []string, n int, lock bool) ([]row, error)

	// write puts `v` back into the row at `addr`, as `kind`.
	write(ctx context.Context, tx *sql.Tx, table, column, kind, addr, v string) error

	// address is what the address of a row of `table` is called, for an
	// error.
	address(table string) string
}

type row struct {
	addr string
	v    string
}

func members(ctx context.Context, db *sql.DB, s store, table, column string, vs []Member) error {
	kind, ok, err := s.kind(ctx, db, table, column)
	if err != nil {
		return err
	}
	if !ok {
		// A database no build made it in yet.
		return nil
	}

	needles := oldNames(vs)
	after := s.start()
	for {
		n, last, err := pass(ctx, db, s, table, column, kind, after, needles, vs)
		if err != nil {
			return err
		}
		if n < batch {
			return nil
		}
		after = last
	}
}

func oldNames(vs []Member) []string {
	// Each old name in quotes, which is how the text holds it as a member's
	// name. Looked for as it is, and not as a pattern, so there is nothing to
	// escape.
	needles := []string{}
	seen := map[string]bool{}
	for _, v := range vs {
		n := `"` + v.From + `"`
		if !seen[n] {
			seen[n] = true
			needles = append(needles, n)
		}
	}
	return needles
}

// pass carries one batch, in one transaction: how many rows it read, and the
// address of the last.
func pass(ctx context.Context, db *sql.DB, s store, table, column, kind, after string, needles []string, vs []Member) (int, string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()

	rows, err := s.read(ctx, tx, table, column, after, needles, batch, true)
	if err != nil {
		return 0, "", fmt.Errorf("read the rows: %w", err)
	}
	for _, r := range rows {
		v, err := decode(r.v)
		if err != nil {
			// Not the decoder's error, which quotes what it could not read.
			return 0, "", fmt.Errorf("the row at %s %s holds what is not JSON", s.address(table), r.addr)
		}

		changed := false
		for _, m := range vs {
			if walk(v, m.Path, m.From, m.To) {
				changed = true
			}
		}
		if !changed {
			continue
		}

		out, err := encode(v)
		if err != nil {
			return 0, "", fmt.Errorf("the row at %s %s: %w", s.address(table), r.addr, err)
		}
		if err := s.write(ctx, tx, table, column, kind, r.addr, out); err != nil {
			return 0, "", fmt.Errorf("write the row at %s %s: %w", s.address(table), r.addr, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}

	if len(rows) == 0 {
		return 0, after, nil
	}
	return len(rows), rows[len(rows)-1].addr, nil
}

// walk carries the member `from` to `to` in `v`, at `path` below it, and says
// whether it changed anything.
func walk(v any, path []string, from, to string) bool {
	return walkMember(v, path, from, to, nil)
}

// A count is requested only by PreviewMembers. Count the presence of
// the two keys before moving either, even when the new value is null.
func walkMember(v any, path []string, from, to string, count *MemberCounts) bool {
	switch v := v.(type) {
	case []any:
		// A repeated field, gone into without a step: each of its values.
		changed := false
		for _, e := range v {
			if walkMember(e, path, from, to, count) {
				changed = true
			}
		}
		return changed

	case map[string]any:
		if len(path) == 0 {
			old, ok := v[from]
			if !ok {
				return false
			}
			// Under both, the new one is what this build has been reading.
			_, both := v[to]
			if count != nil {
				count.Matches++
				if both {
					count.Coexisting++
				}
			}
			if !both {
				v[to] = old
			}
			delete(v, from)
			return true
		}

		if path[0] == "*" {
			changed := false
			for _, e := range v {
				if walkMember(e, path[1:], from, to, count) {
					changed = true
				}
			}
			return changed
		}

		e, ok := v[path[0]]
		if !ok {
			return false
		}
		return walkMember(e, path[1:], from, to, count)

	default:
		// A null, or a value that is no object where one is looked for.
		return false
	}
}

// decode is one JSON value, its numbers kept as they were written.
func decode(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one value")
	}

	return v, nil
}

// encode is `v` as JSON, with nothing escaped for HTML.
func encode(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}

	return strings.TrimSuffix(b.String(), "\n"), nil
}

// holds is the condition that a column's text holds one of `n` needles,
// written by `one` for the needle at the placeholder it is given.
func holds(n int, first int, one func(p int) string) string {
	ps := make([]string, n)
	for i := range ps {
		ps[i] = one(first + i)
	}

	return "(" + strings.Join(ps, " OR ") + ")"
}

type pgStore struct{}

func (pgStore) kind(ctx context.Context, db *sql.DB, table, column string) (string, bool, error) {
	// The schema the migration works in, which is the one its search path
	// finds. The type underneath a domain is what `udt_name` says.
	var udt, name string
	err := db.QueryRowContext(ctx,
		`SELECT udt_name, data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`,
		table, column).Scan(&udt, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find the column: %w", err)
	}

	switch udt {
	case "jsonb", "json":
		return udt, true, nil
	case "text", "varchar", "bpchar":
		return "text", true, nil
	default:
		return "", false, fmt.Errorf("nothing here rewrites a member of a %s column", name)
	}
}

func (pgStore) start() string         { return "(0,0)" }
func (pgStore) address(string) string { return "ctid" }

func (pgStore) read(ctx context.Context, db querier, table, column, after string, needles []string, n int, lock bool) ([]row, error) {
	col := quote(column) + "::text"
	// The address is ordered by as the table's own column, said with the
	// table: `ctid::text` is an output column PostgreSQL also calls `ctid`,
	// and an ORDER BY of a bare name takes the output column first -- the
	// text, in which (0,10) comes before (0,2), so a batch would end at an
	// address past rows it never read.
	q := "SELECT ctid::text AS addr, " + col + " AS held FROM " + quote(table) +
		" WHERE ctid > $1::text::tid AND " +
		holds(len(needles), 2, func(p int) string { return "position($" + strconv.Itoa(p) + "::text in " + col + ") > 0" }) +
		" ORDER BY " + quote(table) + ".ctid LIMIT " + strconv.Itoa(n)
	if lock {
		q += " FOR UPDATE"
	}

	args := []any{after}
	for _, v := range needles {
		args = append(args, v)
	}

	return scan(ctx, db, q, args, func(rs *sql.Rows) (row, error) {
		var r row
		err := rs.Scan(&r.addr, &r.v)
		return r, err
	})
}

func (pgStore) write(ctx context.Context, tx *sql.Tx, table, column, kind, addr, v string) error {
	_, err := tx.ExecContext(ctx,
		"UPDATE "+quote(table)+" SET "+quote(column)+" = $1::text::"+kind+" WHERE ctid = $2::text::tid", v, addr)
	return err
}

// sqliteStore is, by table, the name its rowid is read and written by.
type sqliteStore map[string]string

// newSqliteStore finds that name for each table of `vs` that `db` holds with
// its column. It is done for all of them before any is changed, so that a
// table refused is refused with nothing changed.
func newSqliteStore(ctx context.Context, db *sql.DB, vs []Member) (sqliteStore, error) {
	s := sqliteStore{}
	for _, v := range vs {
		if _, ok := s[v.Table]; ok {
			continue
		}
		_, ok, err := s.kind(ctx, db, v.Table, v.Column)
		if err == nil && ok {
			s[v.Table], err = sqliteRowid(ctx, db, v.Table)
		}
		if err != nil {
			return nil, fmt.Errorf("members of column %s of %s: %w", v.Column, v.Table, err)
		}
	}

	return s, nil
}

// sqliteRowid is a name that means the rowid of `table`, and not a column that
// has nothing to do with it: two rows can hold one value in such a column, and
// a write by it would put one row's value into the other.
func sqliteRowid(ctx context.Context, db *sql.DB, table string) (string, error) {
	wr := 0
	if err := db.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list(?) WHERE schema = 'main'`, table).Scan(&wr); err != nil {
		return "", fmt.Errorf("find the table: %w", err)
	}
	if wr != 0 {
		return "", errors.New("the table is WITHOUT ROWID, and nothing here can find its rows again without knowing its key")
	}

	for _, name := range []string{"rowid", "_rowid_", "oid"} {
		// `table_xinfo` and not `table_info`, which leaves out a generated
		// column. A primary key is the rowid itself exactly where SQLite made
		// no index for it; its type does not say, since an `INTEGER PRIMARY
		// KEY DESC` is an ordinary column.
		n := 0
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_xinfo(?) WHERE lower(name) = ?
			AND (pk = 0 OR EXISTS (SELECT 1 FROM pragma_index_list(?) WHERE origin = 'pk'))`,
			table, name, table).Scan(&n); err != nil {
			return "", fmt.Errorf("find the table's columns: %w", err)
		}
		if n == 0 {
			return name, nil
		}
	}

	return "", errors.New("the table has columns of its own named rowid, _rowid_ and oid, which leaves no name for the address of a row, and nothing here can find its rows again without one")
}

func (sqliteStore) kind(ctx context.Context, db *sql.DB, table, column string) (string, bool, error) {
	n := 0
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		return "", false, fmt.Errorf("find the column: %w", err)
	}

	return "text", n > 0, nil
}

// start is no address: a rowid is any 64-bit integer, so none is before every
// row's.
func (sqliteStore) start() string                 { return "" }
func (s sqliteStore) address(table string) string { return s[table] }

func (s sqliteStore) read(ctx context.Context, db querier, table, column, after string, needles []string, n int, _ bool) ([]row, error) {
	col := quote(column)
	id := s[table]
	q := "SELECT " + id + ", " + col + " FROM " + quote(table) + " WHERE "
	args := []any{}
	if after != "" {
		from, err := strconv.ParseInt(after, 10, 64)
		if err != nil {
			return nil, err
		}
		q += id + " > ? AND "
		args = append(args, from)
	}
	q += "typeof(" + col + ") = 'text' AND " +
		holds(len(needles), 0, func(int) string { return "instr(" + col + ", ?) > 0" }) +
		" ORDER BY " + id + " LIMIT " + strconv.Itoa(n)
	for _, v := range needles {
		args = append(args, v)
	}

	return scan(ctx, db, q, args, func(rs *sql.Rows) (row, error) {
		var id int64
		var r row
		if err := rs.Scan(&id, &r.v); err != nil {
			return r, err
		}
		r.addr = strconv.FormatInt(id, 10)
		return r, nil
	})
}

func (s sqliteStore) write(ctx context.Context, tx *sql.Tx, table, column, _, addr, v string) error {
	id, err := strconv.ParseInt(addr, 10, 64)
	if err != nil {
		return err
	}

	// A string, which SQLite keeps as text, as the row was.
	_, err = tx.ExecContext(ctx, "UPDATE "+quote(table)+" SET "+quote(column)+" = ? WHERE "+s[table]+" = ?", v, id)
	return err
}

// scan is every row `q` answers, read whole before anything is written: a
// connection reads one statement's rows at a time.
func scan(ctx context.Context, db querier, q string, args []any, one func(*sql.Rows) (row, error)) ([]row, error) {
	rs, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()

	out := []row{}
	for rs.Next() {
		r, err := one(rs)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}

	return out, rs.Err()
}
