package rename

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/protobuf-orm/ent/dialect"
)

// ColumnStatus distinguishes a column with no matches from a name the
// database does not have yet.
type ColumnStatus string

const (
	ColumnPresent ColumnStatus = "present"
	TableMissing  ColumnStatus = "missing_table"
	ColumnMissing ColumnStatus = "missing_column"
)

// MemberCounts counts occurrences separately from the rows that hold them.
// A list can hold both names in several of its objects on a single row.
type MemberCounts struct {
	Rows         int64 // distinct rows that would change
	Matches      int64 // objects holding the old name, including Coexisting
	Coexisting   int64 // matches that also hold the new name, even with a null value
	RowsWithBoth int64 // distinct rows with at least one such match
}

// MemberPreview counts one rule at the point where [Members] would apply it.
type MemberPreview struct {
	Member
	MemberCounts
}

// ColumnPreview is one table and column from the input. A row matching
// several rules counts once in Rows. Matches and Coexisting count all the
// occurrences across those rules.
type ColumnPreview struct {
	Table, Column string
	Status        ColumnStatus
	MemberCounts
	Members []MemberPreview
}

// PreviewMembers reports what [Members] would change without writing or
// taking row locks. Pass the same list, with the table and column names
// the database will have when Members runs. Columns appear in order of
// first mention, and rules within a column in the order given.
//
// Missing tables and columns have their own status. An unreadable column
// or malformed candidate row fails the preview and returns no partial
// report. Neither the counts nor a decoding error includes stored values.
//
// Each batch reads the database as it stands then. Stop old writers before
// relying on the counts. Changes during or after a preview can make the
// eventual migration differ.
func PreviewMembers(ctx context.Context, db *sql.DB, d string, vs []Member) ([]ColumnPreview, error) {
	s, cols, err := memberColumns(ctx, db, d, vs)
	if err != nil {
		return nil, err
	}
	var out []ColumnPreview
	for _, c := range cols {
		p := ColumnPreview{Table: c.table, Column: c.column, Members: make([]MemberPreview, len(c.rules))}
		for i, m := range c.rules {
			m.Path = slices.Clone(m.Path)
			p.Members[i].Member = m
		}
		p.Status, err = columnStatus(ctx, db, d, s, c)
		if err == nil && p.Status == ColumnPresent {
			err = p.read(ctx, db, s, oldNames(c.rules))
		}
		if err != nil {
			return nil, fmt.Errorf("preview members of column %s of %s: %w", c.column, c.table, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// The migration skips either missing name. Only a preview needs the extra
// catalog lookup to tell the operator which name was missing.
func columnStatus(ctx context.Context, db *sql.DB, d string, s store, c memberColumn) (ColumnStatus, error) {
	_, ok, err := s.kind(ctx, db, c.table, c.column)
	if err != nil {
		return "", err
	}
	if ok {
		return ColumnPresent, nil
	}
	var exists bool
	if d == dialect.SQLite {
		exists, err = sqlite{}.exists(ctx, db, c.table)
	} else {
		exists, err = postgres{}.exists(ctx, db, c.table)
		if err == nil && exists {
			// information_schema.columns hides columns the reader cannot see.
			// Reporting one of those as missing would suggest there is no work.
			var hidden bool
			err = db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				WHERE n.nspname = current_schema() AND c.relname = $1 AND a.attname = $2
				AND a.attnum > 0 AND NOT a.attisdropped)`, c.table, c.column).Scan(&hidden)
			if err == nil && hidden {
				return "", errors.New("column is not visible to the reader")
			}
		}
	}
	if err != nil {
		return "", err
	}
	if !exists {
		return TableMissing, nil
	}
	return ColumnMissing, nil
}

func (p *ColumnPreview) read(ctx context.Context, db *sql.DB, s store, needles []string) error {
	after := s.start()
	for {
		// Use a plain SELECT even on a connection that would begin a writing
		// transaction. PostgreSQL refuses FOR UPDATE in a read-only transaction.
		rows, err := s.read(ctx, db, p.Table, p.Column, after, needles, batch, false)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// A driver or a Scan error can quote the value it tried to convert.
			return errors.New("could not read the rows")
		}
		for _, r := range rows {
			v, err := decode(r.v)
			if err != nil {
				return errors.New("a candidate row holds invalid JSON")
			}
			p.count(v)
		}
		if len(rows) < batch {
			return nil
		}
		after = rows[len(rows)-1].addr
	}
}

// Simulate the rules on one decoded value. Looking for each name in the
// original separately would miss a collision introduced by a prior rule.
func (p *ColumnPreview) count(v any) {
	var row MemberCounts
	for i := range p.Members {
		m := &p.Members[i]
		var found MemberCounts
		if walkMember(v, m.Path, m.From, m.To, &found) {
			m.addRow(found)
			row.Matches += found.Matches
			row.Coexisting += found.Coexisting
		}
	}
	p.addRow(row)
}

func (c *MemberCounts) addRow(row MemberCounts) {
	if row.Matches > 0 {
		c.Rows++
		c.Matches += row.Matches
	}
	if row.Coexisting > 0 {
		c.RowsWithBoth++
		c.Coexisting += row.Coexisting
	}
}
