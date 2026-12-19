package tidbmeta

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestListUserSchemasExcludesSystemAndControlSchemas(t *testing.T) {
	var gotQuery string
	var gotArgs []string
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		gotQuery = query
		gotArgs = stringArgs(args)
		return rowsOf([]string{"schema_name"},
			[]driver.Value{"db1"},
			[]driver.Value{"db2"},
		), nil
	})
	got, err := ListUserSchemas(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "db1" || got[1] != "db2" {
		t.Fatalf("schemas = %v", got)
	}
	if !strings.Contains(gotQuery, "information_schema.schemata") || !strings.Contains(gotQuery, "LOWER(schema_name) NOT IN") {
		t.Fatalf("unexpected query: %s", gotQuery)
	}
	wantArgs := map[string]bool{
		"information_schema": true, "mysql": true, "performance_schema": true,
		"metrics_schema": true, "inspection_schema": true, "partition_admin": true,
	}
	if len(gotArgs) != len(wantArgs) {
		t.Fatalf("args = %v", gotArgs)
	}
	for _, a := range gotArgs {
		if !wantArgs[a] {
			t.Fatalf("unexpected arg %q in %v", a, gotArgs)
		}
	}
}

func TestListUserSchemasPropagatesQueryError(t *testing.T) {
	db := fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("boom")
	})
	if _, err := ListUserSchemas(context.Background(), db); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected boom error, got %v", err)
	}
}

func TestListRangePartitionedTables(t *testing.T) {
	called := false
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		called = true
		if !strings.Contains(query, "information_schema.partitions") || !strings.Contains(query, "RANGE COLUMNS") {
			t.Fatalf("unexpected query: %s", query)
		}
		got := stringArgs(args)
		if len(got) != 2 || got[0] != "db1" || got[1] != "db2" {
			t.Fatalf("schema args = %v", got)
		}
		return rowsOf([]string{"table_schema", "table_name"},
			[]driver.Value{"db1", "t1"},
			[]driver.Value{"db2", "t2"},
		), nil
	})
	got, err := ListRangePartitionedTables(context.Background(), db, []string{"db1", "db2"})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("query was not executed")
	}
	if len(got) != 2 || got[0].Schema != "db1" || got[0].Table != "t1" || got[1].Schema != "db2" || got[1].Table != "t2" {
		t.Fatalf("tables = %+v", got)
	}
}

func TestListRangePartitionedTablesEmptySchemasSkipsQuery(t *testing.T) {
	db := fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		t.Fatal("query must not run for empty schemas")
		return nil, nil
	})
	got, err := ListRangePartitionedTables(context.Background(), db, nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestListRangePartitionedTablesPropagatesError(t *testing.T) {
	db := fakeDB(func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("partitions unavailable")
	})
	if _, err := ListRangePartitionedTables(context.Background(), db, []string{"db1"}); err == nil || !strings.Contains(err.Error(), "partitions unavailable") {
		t.Fatalf("expected error, got %v", err)
	}
}

func TestLoadRangeTablesUsesBulkQueries(t *testing.T) {
	ctx := context.Background()
	queries := 0
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		queries++
		got := stringArgs(args)
		switch {
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			if len(got) != 1 || got[0] != "db1" {
				t.Fatalf("schema args = %v", got)
			}
			return rowsOf([]string{"table_schema", "table_name"},
				[]driver.Value{"db1", "t1"},
				[]driver.Value{"db1", "t20"},
			), nil
		case strings.Contains(query, "information_schema.columns"):
			if len(got) != 3 || got[0] != "db1" || got[1] != "t1" || got[2] != "t20" {
				t.Fatalf("column args = %v", got)
			}
			return rowsOf([]string{"table_name", "column_name", "data_type"},
				[]driver.Value{"t1", "Created_At", "DATETIME"},
				[]driver.Value{"t20", "c1", "INT"},
			), nil
		case strings.Contains(query, "information_schema.partitions"):
			if len(got) != 3 || got[0] != "db1" || got[1] != "t1" || got[2] != "t20" {
				t.Fatalf("partition args = %v", got)
			}
			cols := []string{"table_name", "partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}
			return rowsOf(cols,
				[]driver.Value{"t1", "p1", "RANGE COLUMNS", "`created_at`", "'2026-12-17'", int64(1), int64(5), int64(1)},
				[]driver.Value{"t1", "p2", "RANGE COLUMNS", "`created_at`", "'2026-12-18'", int64(2), int64(6), int64(2)},
				[]driver.Value{"t20", "p0", "RANGE", "`c1`", "0", int64(1), int64(0), int64(1)},
			), nil
		}
		t.Fatalf("unexpected query: %s", query)
		return nil, nil
	})
	got, err := LoadRangeTables(ctx, db, "db1")
	if err != nil {
		t.Fatal(err)
	}
	if queries != 3 {
		t.Fatalf("queries = %d, want 3", queries)
	}
	if len(got) != 2 || got[0].Table != "t1" || got[1].Table != "t20" {
		t.Fatalf("tables = %+v", got)
	}
	t1 := got[0]
	if !t1.Exists || !t1.Partitioned || t1.Method != "RANGE COLUMNS" || t1.Expression != "`created_at`" || len(t1.Partitions) != 2 {
		t.Fatalf("t1 meta = %+v", t1)
	}
	if c, ok := t1.Columns["created_at"]; !ok || c.Name != "Created_At" || c.DataType != "datetime" {
		t.Fatalf("t1 columns = %+v", t1.Columns)
	}
	if got[1].Table != "t20" || !got[1].Partitioned || len(got[1].Partitions) != 1 {
		t.Fatalf("t20 meta = %+v", got[1])
	}
}

func TestLoadRangeTablesHandlesEmptySchema(t *testing.T) {
	calls := 0
	db := fakeDB(func(query string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if !strings.Contains(query, "GROUP BY table_schema, table_name") {
			t.Fatalf("unexpected query: %s", query)
		}
		return rowsOf([]string{"table_schema", "table_name"}), nil
	})
	got, err := LoadRangeTables(context.Background(), db, "empty")
	if err != nil || len(got) != 0 || calls != 1 {
		t.Fatalf("got %v err=%v calls=%d", got, err, calls)
	}
}
