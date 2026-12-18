package tidbmeta

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

type fakeConnector struct {
	query func(query string, args []driver.NamedValue) (driver.Rows, error)
}

func (c fakeConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeConn{query: c.query}, nil
}

func (c fakeConnector) Driver() driver.Driver { return fakeDriver{} }

type fakeDriver struct{}

func (fakeDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("not used")
}

type fakeConn struct {
	query func(query string, args []driver.NamedValue) (driver.Rows, error)
}

func (c *fakeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (c *fakeConn) Close() error              { return nil }
func (c *fakeConn) Begin() (driver.Tx, error) { return nil, errors.New("begin not supported") }
func (c *fakeConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(query, args)
}

type fakeRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	for i, v := range r.rows[r.idx] {
		if i < len(dest) {
			dest[i] = v
		}
	}
	r.idx++
	return nil
}

func rowsOf(cols []string, rows ...[]driver.Value) driver.Rows {
	return &fakeRows{cols: cols, rows: rows}
}

func fakeDB(fn func(query string, args []driver.NamedValue) (driver.Rows, error)) *sql.DB {
	return sql.OpenDB(fakeConnector{query: fn})
}

func stringArgs(args []driver.NamedValue) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i], _ = a.Value.(string)
	}
	return out
}

func TestReorganizeSupportedVersions(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"5.7.25-TiDB-v6.5.12", false},
		{"8.0.11-TiDB-v7.0.0", true},
		{"8.0.11-TiDB-v7.1.0", true},
		{"8.0.11-TiDB-v9.0.0-beta.1", true},
		{"8.0.11-TiDB-v10.0.0", true},
		{"MySQL 8.0.30", true},
		{"5.7.25-TiDB-vX.Y", true},
	}
	for _, tc := range cases {
		db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
			if query != "SELECT VERSION()" {
				t.Fatalf("unexpected query: %s", query)
			}
			return rowsOf([]string{"v"}, []driver.Value{tc.version}), nil
		})
		ok, ver, err := ReorganizeSupported(context.Background(), db)
		if err != nil || ok != tc.want || ver != tc.version {
			t.Fatalf("version %q: got ok=%v ver=%q err=%v", tc.version, ok, ver, err)
		}
		db.Close()
	}

	db := fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("permission denied")
	})
	ok, ver, err := ReorganizeSupported(context.Background(), db)
	if err == nil || !ok || ver != "" {
		t.Fatalf("query failure should return error and fail open: ok=%v ver=%q err=%v", ok, ver, err)
	}
	db.Close()
}

func TestCheckMaxValue(t *testing.T) {
	ctx := context.Background()
	noQuery := func(string, []driver.NamedValue) (driver.Rows, error) {
		t.Fatal("query should not be executed")
		return nil, nil
	}

	db := fakeDB(noQuery)
	if err := CheckMaxValue(ctx, db, nil); err != nil {
		t.Fatalf("nil meta: %v", err)
	}
	if err := CheckMaxValue(ctx, db, &TableMeta{}); err != nil {
		t.Fatalf("empty meta: %v", err)
	}
	if err := CheckMaxValue(ctx, db, &TableMeta{Schema: "db", Table: "t", Partitions: []PartitionMeta{
		{Name: "p1", Ordinal: 1, Description: "MAXVALUE"},
		{Name: "p2", Ordinal: 2, Description: "'2026-01-02'"},
	}}); err != nil {
		t.Fatalf("non-max last partition: %v", err)
	}
	db.Close()

	var captured string
	db = fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		captured = query
		return rowsOf([]string{"1"}), nil
	})
	meta := &TableMeta{Schema: "db", Table: "t", Partitions: []PartitionMeta{
		{Name: "p1", Ordinal: 1, Description: "'2026-01-01'"},
		{Name: "pmax", Ordinal: 3, Description: " maxvalue "},
		{Name: "p2", Ordinal: 2, Description: "'2026-01-02'"},
	}}
	if err := CheckMaxValue(ctx, db, meta); err != nil {
		t.Fatal(err)
	}
	if captured != "SELECT 1 FROM `db`.`t` PARTITION (`pmax`) LIMIT 1" {
		t.Fatalf("unexpected probe SQL: %s", captured)
	}
	if !meta.MaxValueChecked || meta.MaxValueHasRows {
		t.Fatalf("empty MAXVALUE partition misdetected: %+v", meta)
	}
	db.Close()

	db = fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		return rowsOf([]string{"1"}, []driver.Value{int64(1)}), nil
	})
	meta = &TableMeta{Schema: "db", Table: "t", Partitions: []PartitionMeta{{Name: "pmax", Ordinal: 1, Description: "MAXVALUE"}}}
	if err := CheckMaxValue(ctx, db, meta); err != nil {
		t.Fatal(err)
	}
	if !meta.MaxValueChecked || !meta.MaxValueHasRows {
		t.Fatalf("non-empty MAXVALUE partition misdetected: %+v", meta)
	}
	db.Close()

	db = fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("SELECT command denied")
	})
	meta = &TableMeta{Schema: "db", Table: "t", Partitions: []PartitionMeta{{Name: "pmax", Ordinal: 1, Description: "MAXVALUE"}}}
	if err := CheckMaxValue(ctx, db, meta); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected probe error, got %v", err)
	}
	if meta.MaxValueChecked {
		t.Fatal("failed probe must not mark checked")
	}
	db.Close()
}

func TestLoadTableMetadata(t *testing.T) {
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "information_schema.tables"):
			if got := stringArgs(args); len(got) != 2 || got[0] != "db" || got[1] != "t" {
				t.Fatalf("unexpected table args: %v", got)
			}
			return rowsOf([]string{"table_name"}, []driver.Value{"t"}), nil
		case strings.Contains(query, "information_schema.columns"):
			return rowsOf([]string{"column_name", "data_type"},
				[]driver.Value{"Created_At", "DATETIME"},
				[]driver.Value{"id", "BIGINT"},
			), nil
		case strings.Contains(query, "information_schema.partitions"):
			return rowsOf([]string{"partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"},
				[]driver.Value{"p1", "RANGE COLUMNS", "`created_at`", "'2026-01-01'", int64(1), int64(100), int64(12345)},
				[]driver.Value{"pmax", "RANGE COLUMNS", "`created_at`", "MAXVALUE", int64(2), int64(5), int64(12346)},
			), nil
		default:
			t.Fatalf("unexpected query: %s", query)
			return nil, nil
		}
	})
	defer db.Close()

	meta, err := Load(context.Background(), db, "db", "t")
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Exists || !meta.Partitioned || meta.Method != "RANGE COLUMNS" || meta.Expression != "`created_at`" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if len(meta.Columns) != 2 {
		t.Fatalf("unexpected columns: %+v", meta.Columns)
	}
	col, ok := meta.Columns["created_at"]
	if !ok || col.Name != "Created_At" || col.DataType != "datetime" {
		t.Fatalf("column normalization mismatch: %+v", meta.Columns)
	}
	if len(meta.Partitions) != 2 {
		t.Fatalf("unexpected partitions: %+v", meta.Partitions)
	}
	p := meta.Partitions[0]
	if p.Name != "p1" || p.Description != "'2026-01-01'" || p.Ordinal != 1 || p.Rows != 100 || p.PartitionID != 12345 {
		t.Fatalf("unexpected first partition: %+v", p)
	}
	if meta.Partitions[1].Name != "pmax" || meta.Partitions[1].Description != "MAXVALUE" {
		t.Fatalf("unexpected second partition: %+v", meta.Partitions[1])
	}
}

func TestLoadTableMissingAndUnpartitioned(t *testing.T) {
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "information_schema.tables") {
			return rowsOf([]string{"table_name"}), nil
		}
		t.Fatalf("unexpected query for missing table: %s", query)
		return nil, nil
	})
	meta, err := Load(context.Background(), db, "db", "missing")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Exists || meta.Partitioned || meta.Columns == nil || len(meta.Columns) != 0 {
		t.Fatalf("unexpected missing meta: %+v", meta)
	}
	db.Close()

	db = fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "information_schema.tables"):
			return rowsOf([]string{"table_name"}, []driver.Value{"t"}), nil
		case strings.Contains(query, "information_schema.columns"):
			return rowsOf([]string{"column_name", "data_type"}, []driver.Value{"id", "BIGINT"}), nil
		case strings.Contains(query, "information_schema.partitions"):
			return rowsOf([]string{"partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}), nil
		default:
			t.Fatalf("unexpected query: %s", query)
			return nil, nil
		}
	})
	defer db.Close()
	meta, err = Load(context.Background(), db, "db", "t")
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Exists || meta.Partitioned || meta.Method != "" || len(meta.Partitions) != 0 {
		t.Fatalf("unexpected unpartitioned meta: %+v", meta)
	}
}

func TestLoadQueryErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		fail  string
		calls int
	}{
		{name: "tables error", fail: "information_schema.tables"},
		{name: "columns error", fail: "information_schema.columns"},
		{name: "partitions error", fail: "information_schema.partitions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(query, tc.fail) {
					return nil, errors.New("query failed")
				}
				switch {
				case strings.Contains(query, "information_schema.tables"):
					return rowsOf([]string{"table_name"}, []driver.Value{"t"}), nil
				case strings.Contains(query, "information_schema.columns"):
					return rowsOf([]string{"column_name", "data_type"}), nil
				default:
					return rowsOf([]string{"partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}), nil
				}
			})
			defer db.Close()
			if _, err := Load(ctx, db, "db", "t"); err == nil || !strings.Contains(err.Error(), "query failed") {
				t.Fatalf("expected query error, got %v", err)
			}
		})
	}
}
