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
