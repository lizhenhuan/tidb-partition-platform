package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
	"partition-platform/internal/store"
)

type pcFakeHandler struct {
	query func(query string, args []driver.NamedValue) (driver.Rows, error)
	exec  func(query string, args []driver.NamedValue) (driver.Result, error)
	begin int
}

type pcConnector struct{ h *pcFakeHandler }

func (c pcConnector) Connect(context.Context) (driver.Conn, error) { return &pcConn{h: c.h}, nil }
func (c pcConnector) Driver() driver.Driver                        { return pcDriver{} }

type pcDriver struct{}

func (pcDriver) Open(string) (driver.Conn, error) { return nil, errors.New("not used") }

type pcConn struct{ h *pcFakeHandler }

func (c *pcConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (c *pcConn) Close() error { return nil }
func (c *pcConn) Begin() (driver.Tx, error) {
	c.h.begin++
	return pcTx{}, nil
}
func (c *pcConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.h.query == nil {
		return nil, errors.New("unexpected query: " + query)
	}
	return c.h.query(query, args)
}
func (c *pcConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.h.exec == nil {
		return pcResult{}, nil
	}
	return c.h.exec(query, args)
}

type pcTx struct{}

func (pcTx) Commit() error   { return nil }
func (pcTx) Rollback() error { return nil }

type pcResult struct{ lastID, affected int64 }

func (r pcResult) LastInsertId() (int64, error) { return r.lastID, nil }
func (r pcResult) RowsAffected() (int64, error) { return r.affected, nil }

type pcRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *pcRows) Columns() []string { return r.cols }
func (r *pcRows) Close() error      { return nil }
func (r *pcRows) Next(dest []driver.Value) error {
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

func pcRowsOf(cols []string, rows ...[]driver.Value) driver.Rows {
	return &pcRows{cols: cols, rows: rows}
}

func newPCService(t *testing.T, h *pcFakeHandler) *Service {
	t.Helper()
	db := sql.OpenDB(pcConnector{h: h})
	t.Cleanup(func() { _ = db.Close() })
	loc := shanghai(t)
	return New(db, store.New(db, loc), loc, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func argStrings(args []driver.NamedValue) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if s, ok := a.Value.(string); ok {
			out[i] = s
		}
	}
	return out
}

func TestRequireSecondReview(t *testing.T) {
	cases := map[string]bool{
		"1": true, "true": true, "TRUE": true, "yes": true, " yes ": true,
		"0": false, "false": false, "": false, "no": false,
	}
	for val, want := range cases {
		t.Setenv("PRECREATE_REQUIRE_SECOND_REVIEW", val)
		if got := requireSecondReview(); got != want {
			t.Fatalf("requireSecondReview(%q) = %v, want %v", val, got, want)
		}
	}
}

func TestValidatePrecreateSchemas(t *testing.T) {
	ctx := context.Background()
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "information_schema.schemata") {
			return pcRowsOf([]string{"schema_name"},
				[]driver.Value{"db3"}, []driver.Value{"db1"}, []driver.Value{"db2"}), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	svc := newPCService(t, h)

	if _, err := svc.validatePrecreateSchemas(ctx, nil); err == nil || !strings.Contains(err.Error(), "请至少选择一个数据库 schema") {
		t.Fatalf("empty schemas error = %v", err)
	}
	got, err := svc.validatePrecreateSchemas(ctx, []string{" db2 ", "db1", "db1", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "db1" || got[1] != "db2" {
		t.Fatalf("validated schemas = %v", got)
	}
	if _, err := svc.validatePrecreateSchemas(ctx, []string{"db1", "secret"}); err == nil || !strings.Contains(err.Error(), "无效或不允许预创建的 schema") {
		t.Fatalf("invalid schema error = %v", err)
	}
	if _, err := svc.validatePrecreateSchemas(ctx, []string{" ", ""}); err == nil || !strings.Contains(err.Error(), "请至少选择一个数据库 schema") {
		t.Fatalf("blank schemas error = %v", err)
	}

	errSvc := newPCService(t, &pcFakeHandler{query: func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("db down")
	}})
	if _, err := errSvc.validatePrecreateSchemas(ctx, []string{"db1"}); err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("query error = %v", err)
	}
}

func partitionRowsFor(schema, table string) driver.Rows {
	cols := []string{"partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}
	switch table {
	case "t1":
		return pcRowsOf(cols,
			[]driver.Value{"p20261217", "RANGE COLUMNS", "`created_at`", "'2026-12-17'", int64(1), int64(100), int64(1)},
			[]driver.Value{"p20261218", "RANGE COLUMNS", "`created_at`", "'2026-12-18'", int64(2), int64(100), int64(2)},
		)
	case "tw":
		return pcRowsOf(cols,
			[]driver.Value{"pW20261207", "RANGE COLUMNS", "`created_at`", "'2026-12-07'", int64(1), int64(10), int64(1)},
			[]driver.Value{"pW20261214", "RANGE COLUMNS", "`created_at`", "'2026-12-14'", int64(2), int64(10), int64(2)},
		)
	case "t20":
		return pcRowsOf(cols,
			[]driver.Value{"p0", "RANGE", "`c1`", "0", int64(1), int64(0), int64(1)},
			[]driver.Value{"p1", "RANGE", "`c1`", "10", int64(2), int64(0), int64(2)},
			[]driver.Value{"p2", "RANGE", "`c1`", "MAXVALUE", int64(3), int64(0), int64(3)},
		)
	default:
		_ = schema
		return pcRowsOf(cols)
	}
}

func columnRowsFor(table string) driver.Rows {
	cols := []string{"column_name", "data_type"}
	if table == "t20" {
		return pcRowsOf(cols, []driver.Value{"c1", "int"})
	}
	return pcRowsOf(cols, []driver.Value{"created_at", "datetime"})
}

func TestListPrecreateSchemas(t *testing.T) {
	metadataQueried := false
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "information_schema.schemata"):
			return pcRowsOf([]string{"schema_name"},
				[]driver.Value{"db1"}, []driver.Value{"db2"}, []driver.Value{"empty"}), nil
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			return pcRowsOf([]string{"table_schema", "table_name"},
				[]driver.Value{"db1", "t1"},
				[]driver.Value{"db1", "t20"},
				[]driver.Value{"db2", "tw"},
			), nil
		case strings.Contains(query, "information_schema.tables"),
			strings.Contains(query, "information_schema.columns"),
			strings.Contains(query, "information_schema.partitions"):
			metadataQueried = true
			return nil, errors.New("metadata must not be loaded on first paint: " + query)
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	got, err := newPCService(t, h).ListPrecreateSchemas(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if metadataQueried {
		t.Fatal("ListPrecreateSchemas loaded table metadata eagerly")
	}
	if len(got) != 3 {
		t.Fatalf("schemas = %+v", got)
	}
	if got[0].Schema != "db1" || got[0].TableCount != 2 || len(got[0].Tables) != 0 {
		t.Fatalf("db1 = %+v", got[0])
	}
	if got[1].Schema != "db2" || got[1].TableCount != 1 || len(got[1].Tables) != 0 {
		t.Fatalf("db2 = %+v", got[1])
	}
	if got[2].Schema != "empty" || got[2].TableCount != 0 || len(got[2].Tables) != 0 {
		t.Fatalf("empty schema = %+v", got[2])
	}
}

func TestListPrecreateSchemasListError(t *testing.T) {
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "information_schema.schemata") {
			return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}), nil
		}
		return nil, errors.New("partitions unavailable")
	}}
	if _, err := newPCService(t, h).ListPrecreateSchemas(context.Background()); err == nil || !strings.Contains(err.Error(), "partitions unavailable") {
		t.Fatalf("error = %v", err)
	}
}

func TestListPrecreateSchemaTables(t *testing.T) {
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "information_schema.schemata"):
			return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}, []driver.Value{"db2"}), nil
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			return pcRowsOf([]string{"table_schema", "table_name"},
				[]driver.Value{"db1", "t1"},
				[]driver.Value{"db1", "t20"},
			), nil
		case strings.Contains(query, "information_schema.columns"):
			return pcRowsOf([]string{"table_name", "column_name", "data_type"},
				[]driver.Value{"t1", "created_at", "datetime"},
				[]driver.Value{"t20", "c1", "int"},
			), nil
		case strings.Contains(query, "information_schema.partitions"):
			cols := []string{"table_name", "partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}
			return pcRowsOf(cols,
				[]driver.Value{"t1", "p20261217", "RANGE COLUMNS", "`created_at`", "'2026-12-17'", int64(1), int64(100), int64(1)},
				[]driver.Value{"t1", "p20261218", "RANGE COLUMNS", "`created_at`", "'2026-12-18'", int64(2), int64(100), int64(2)},
				[]driver.Value{"t20", "p0", "RANGE", "`c1`", "0", int64(1), int64(0), int64(1)},
				[]driver.Value{"t20", "p1", "RANGE", "`c1`", "10", int64(2), int64(0), int64(2)},
				[]driver.Value{"t20", "p2", "RANGE", "`c1`", "MAXVALUE", int64(3), int64(0), int64(3)},
			), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	got, err := newPCService(t, h).ListPrecreateSchemaTables(context.Background(), "db1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("tables = %+v", got)
	}
	t1 := got[0]
	if t1.Table != "t1" || t1.Rule != "日分区" || !t1.IsTime || t1.Interval != "day" || t1.TimeKind != "datetime" || t1.PartitionMethod != "RANGE COLUMNS" || t1.PartitionExpression != "`created_at`" {
		t.Fatalf("t1 info = %+v", t1)
	}
	t20 := got[1]
	if t20.Table != "t20" || t20.Rule != "非时间分区" || t20.IsTime || t20.Interval != "" {
		t.Fatalf("t20 info = %+v", t20)
	}
}

func TestListPrecreateSchemaTablesMetadataError(t *testing.T) {
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "information_schema.schemata"):
			return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}), nil
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			return pcRowsOf([]string{"table_schema", "table_name"}, []driver.Value{"db1", "t1"}), nil
		case strings.Contains(query, "information_schema.columns"):
			return nil, errors.New("columns down")
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	_, err := newPCService(t, h).ListPrecreateSchemaTables(context.Background(), "db1")
	if err == nil || !strings.Contains(err.Error(), "columns down") {
		t.Fatalf("error = %v", err)
	}
}

func TestListPrecreateSchemaTablesInvalidSchema(t *testing.T) {
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "information_schema.schemata") {
			return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	_, err := newPCService(t, h).ListPrecreateSchemaTables(context.Background(), "partition_admin")
	if !errors.Is(err, ErrInvalidPrecreateSchema) {
		t.Fatalf("error = %v", err)
	}
}

func TestBuildPrecreateItemsWithMaxValue(t *testing.T) {
	maxChecked := false
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			return pcRowsOf([]string{"table_schema", "table_name"},
				[]driver.Value{"db1", "t1"}, []driver.Value{"db1", "tm"}), nil
		case strings.Contains(query, "information_schema.tables"):
			return pcRowsOf([]string{"table_name"}, []driver.Value{args[1].Value}), nil
		case strings.Contains(query, "information_schema.columns"):
			return pcRowsOf([]string{"column_name", "data_type"}, []driver.Value{"created_at", "datetime"}), nil
		case strings.Contains(query, "information_schema.partitions"):
			table := args[1].Value.(string)
			cols := []string{"partition_name", "partition_method", "partition_expression", "partition_description", "partition_ordinal_position", "table_rows", "tidb_partition_id"}
			if table == "t1" {
				return pcRowsOf(cols,
					[]driver.Value{"p20261216", "RANGE COLUMNS", "`created_at`", "'2026-12-17'", int64(1), int64(0), int64(1)},
					[]driver.Value{"p20261217", "RANGE COLUMNS", "`created_at`", "'2026-12-18'", int64(2), int64(0), int64(2)},
				), nil
			}
			return pcRowsOf(cols,
				[]driver.Value{"p202611", "RANGE COLUMNS", "`created_at`", "'2026-12-01'", int64(1), int64(0), int64(1)},
				[]driver.Value{"p202612", "RANGE COLUMNS", "`created_at`", "'2027-01-01'", int64(2), int64(0), int64(2)},
				[]driver.Value{"pmax", "RANGE COLUMNS", "`created_at`", "MAXVALUE", int64(3), int64(0), int64(3)},
			), nil
		case strings.Contains(query, "SELECT VERSION()"):
			return pcRowsOf([]string{"version"}, []driver.Value{"8.0.11-TiDB-v7.1.9-0.3"}), nil
		case strings.Contains(query, "SELECT 1 FROM"):
			maxChecked = true
			return pcRowsOf([]string{"1"}), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	l := shanghai(t)
	svc := newPCService(t, h)
	targetDate := time.Date(2027, 2, 15, 0, 0, 0, 0, l)
	items, err := svc.buildPrecreateItems(context.Background(), []string{"db1"}, targetDate)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].TableName != "t1" || items[0].Status != "pending" || items[0].PartitionInterval != "day" {
		t.Fatalf("t1 item = %+v", items[0])
	}
	if items[1].TableName != "tm" || items[1].Status != "pending" || items[1].PartitionInterval != "month" {
		t.Fatalf("tm item = %+v", items[1])
	}
	if !maxChecked {
		t.Fatal("CheckMaxValue did not run")
	}
	if !strings.Contains(items[1].SQLText, "REORGANIZE PARTITION `pmax`") {
		t.Fatalf("tm sql = %s", items[1].SQLText)
	}
}

func TestBuildPrecreateItemsMetaLoadError(t *testing.T) {
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "GROUP BY table_schema, table_name"):
			return pcRowsOf([]string{"table_schema", "table_name"}, []driver.Value{"db1", "terr"}), nil
		case strings.Contains(query, "information_schema.tables"):
			return pcRowsOf([]string{"table_name"}, []driver.Value{"terr"}), nil
		case strings.Contains(query, "information_schema.columns"):
			return nil, errors.New("columns down")
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	items, err := newPCService(t, h).buildPrecreateItems(context.Background(), []string{"db1"}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != "skipped" || !strings.Contains(items[0].Note, "读取元数据失败: columns down") {
		t.Fatalf("items = %+v", items)
	}
	if items[0].Partitions == nil || len(items[0].Partitions) != 0 {
		t.Fatalf("partitions must be non-nil empty: %+v", items[0].Partitions)
	}
}

func TestPreviewPrecreateValidationErrors(t *testing.T) {
	ctx := context.Background()
	h := &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "information_schema.schemata") {
			return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}}
	svc := newPCService(t, h)
	if _, err := svc.PreviewPrecreate(ctx, "alice", nil, "2027-06-01"); err == nil || !strings.Contains(err.Error(), "请至少选择一个数据库 schema") {
		t.Fatalf("empty schemas = %v", err)
	}
	if _, err := svc.PreviewPrecreate(ctx, "alice", []string{"db1"}, "2027/06/01"); err == nil || !strings.Contains(err.Error(), "目标日期格式应为 YYYY-MM-DD") {
		t.Fatalf("bad date = %v", err)
	}
	today := time.Now().In(svc.Loc).Format("2006-01-02")
	if _, err := svc.PreviewPrecreate(ctx, "alice", []string{"db1"}, today); err == nil || !strings.Contains(err.Error(), "目标日期必须晚于今天") {
		t.Fatalf("today = %v", err)
	}
	if _, err := svc.PreviewPrecreate(ctx, "alice", []string{"bad"}, "2027-06-01"); err == nil || !strings.Contains(err.Error(), "无效或不允许预创建的 schema") {
		t.Fatalf("bad schema = %v", err)
	}
}

func TestPreviewPrecreateSuccessPersistsPlan(t *testing.T) {
	l := shanghai(t)
	now := time.Now()
	var planNo, snapshot string
	var planArgs []string
	h := &pcFakeHandler{
		query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "information_schema.schemata"):
				return pcRowsOf([]string{"schema_name"}, []driver.Value{"db1"}), nil
			case strings.Contains(query, "GROUP BY table_schema, table_name"):
				return pcRowsOf([]string{"table_schema", "table_name"}, []driver.Value{"db1", "t1"}), nil
			case strings.Contains(query, "information_schema.tables"):
				return pcRowsOf([]string{"table_name"}, []driver.Value{"t1"}), nil
			case strings.Contains(query, "information_schema.columns"):
				return columnRowsFor("t1"), nil
			case strings.Contains(query, "information_schema.partitions"):
				return partitionRowsFor("db1", "t1"), nil
			case strings.Contains(query, "SELECT VERSION()"):
				return pcRowsOf([]string{"version"}, []driver.Value{"8.0.11-TiDB-v7.1.9"}), nil
			case strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id"):
				return pcRowsOf(
					[]string{"id", "plan_no", "trigger_type", "status", "target_date", "selected_schemas_json", "snapshot_hash", "operator", "created_at", "confirmed_by", "confirmed_at", "finished_at", "error"},
					[]driver.Value{int64(1), planNo, "manual", "pending_confirm", time.Date(2027, 6, 1, 0, 0, 0, 0, l), `["db1"]`, snapshot, "alice", now, "", nil, nil, ""},
				), nil
			case strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id"):
				return pcRowsOf(
					[]string{"id", "plan_id", "table_schema", "table_name", "partition_method", "time_kind", "partition_interval", "target_date", "base_upper_bound", "partition_count", "partitions_json", "sql_text", "status", "note", "error", "duration_ms"},
					[]driver.Value{int64(11), int64(1), "db1", "t1", "RANGE COLUMNS", "datetime", "day", time.Date(2027, 6, 1, 0, 0, 0, 0, l), "2026-12-18 00:00:00", int64(1), `[{"name":"p20261218","lower_bound":"2026-12-18 00:00:00","upper_bound":"2026-12-19 00:00:00"}]`, "ALTER TABLE `db1`.`t1` ADD PARTITION (...)", "pending", "", "", int64(0)},
				), nil
			}
			return nil, errors.New("unexpected query: " + query)
		},
		exec: func(query string, args []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(query, "INSERT INTO partition_admin.partition_precreate_plan"):
				planArgs = argStrings(args)
				planNo = planArgs[0]
				snapshot = planArgs[5]
				return pcResult{lastID: 1}, nil
			case strings.Contains(query, "INSERT INTO partition_admin.partition_precreate_item"):
				return pcResult{lastID: 11}, nil
			case strings.Contains(query, "INSERT INTO partition_admin.audit_log"):
				return pcResult{affected: 1}, nil
			}
			return nil, errors.New("unexpected exec: " + query)
		},
	}
	svc := newPCService(t, h)
	plan, err := svc.PreviewPrecreate(context.Background(), "alice", []string{" db1 "}, "2027-06-01")
	if err != nil {
		t.Fatal(err)
	}
	if plan.ID != 1 || plan.Status != "pending_confirm" || plan.TargetDate != "2027-06-01" || plan.Operator != "alice" {
		t.Fatalf("plan = %+v", plan)
	}
	if len(plan.SelectedSchemas) != 1 || plan.SelectedSchemas[0] != "db1" {
		t.Fatalf("selected schemas = %v", plan.SelectedSchemas)
	}
	if len(plan.Items) != 1 || plan.Items[0].Status != "pending" || plan.Items[0].TableName != "t1" {
		t.Fatalf("items = %+v", plan.Items)
	}
	if len(planArgs) < 8 || planArgs[1] != "manual" || planArgs[2] != "pending_confirm" || planArgs[3] != "2027-06-01" || planArgs[4] != `["db1"]` || planArgs[6] != "alice" {
		t.Fatalf("plan insert args = %v", planArgs)
	}
	if snapshot == "" || !strings.HasPrefix(planNo, "PCP") {
		t.Fatalf("plan_no=%q snapshot=%q", planNo, snapshot)
	}
}

func precreatePlanRow(status, operator string, l *time.Location) driver.Rows {
	return pcRowsOf(
		[]string{"id", "plan_no", "trigger_type", "status", "target_date", "selected_schemas_json", "snapshot_hash", "operator", "created_at", "confirmed_by", "confirmed_at", "finished_at", "error"},
		[]driver.Value{int64(7), "PCP20261218200000-abcd", "manual", status, time.Date(2027, 6, 1, 0, 0, 0, 0, l), `["db1"]`, "hash", operator, time.Now(), "", nil, nil, ""},
	)
}

func emptyPrecreateItemsRows() driver.Rows {
	return pcRowsOf([]string{"id", "plan_id", "table_schema", "table_name", "partition_method", "time_kind", "partition_interval", "target_date", "base_upper_bound", "partition_count", "partitions_json", "sql_text", "status", "note", "error", "duration_ms"})
}

func TestCancelPrecreate(t *testing.T) {
	ctx := context.Background()
	l := shanghai(t)
	canceled := false
	h := &pcFakeHandler{
		query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id"):
				if canceled {
					return precreatePlanRow("canceled", "alice", l), nil
				}
				return precreatePlanRow("pending_confirm", "alice", l), nil
			case strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id"):
				return emptyPrecreateItemsRows(), nil
			}
			return nil, errors.New("unexpected query: " + query)
		},
		exec: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "SET status = 'canceled'") {
				canceled = true
				return pcResult{affected: 1}, nil
			}
			return pcResult{}, nil
		},
	}
	plan, err := newPCService(t, h).CancelPrecreate(ctx, 7, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "canceled" {
		t.Fatalf("status = %s", plan.Status)
	}
}

func TestCancelPrecreateRejectsNonPendingAndMissing(t *testing.T) {
	ctx := context.Background()
	l := shanghai(t)
	svc := newPCService(t, &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id") {
			return precreatePlanRow("success", "alice", l), nil
		}
		if strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id") {
			return emptyPrecreateItemsRows(), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}})
	if _, err := svc.CancelPrecreate(ctx, 7, "bob"); err == nil || !strings.Contains(err.Error(), "只有待确认的预创建计划可以取消") {
		t.Fatalf("non-pending error = %v", err)
	}

	missing := newPCService(t, &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		return pcRowsOf([]string{"id", "plan_no", "trigger_type", "status", "target_date", "selected_schemas_json", "snapshot_hash", "operator", "created_at", "confirmed_by", "confirmed_at", "finished_at", "error"}), nil
	}})
	if _, err := missing.CancelPrecreate(ctx, 7, "bob"); err == nil || !strings.Contains(err.Error(), "预创建计划不存在") {
		t.Fatalf("missing error = %v", err)
	}
}

func TestConfirmPrecreateInitialChecks(t *testing.T) {
	ctx := context.Background()
	l := shanghai(t)

	missing := newPCService(t, &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		return pcRowsOf([]string{"id", "plan_no", "trigger_type", "status", "target_date", "selected_schemas_json", "snapshot_hash", "operator", "created_at", "confirmed_by", "confirmed_at", "finished_at", "error"}), nil
	}})
	if _, err := missing.ConfirmPrecreate(ctx, 7, "bob"); err == nil || !strings.Contains(err.Error(), "预创建计划不存在") {
		t.Fatalf("missing error = %v", err)
	}

	done := newPCService(t, &pcFakeHandler{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id") {
			return precreatePlanRow("success", "alice", l), nil
		}
		if strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id") {
			return emptyPrecreateItemsRows(), nil
		}
		return nil, errors.New("unexpected query: " + query)
	}})
	if _, err := done.ConfirmPrecreate(ctx, 7, "bob"); err == nil || !strings.Contains(err.Error(), "只有待确认的预创建计划可以执行") {
		t.Fatalf("non-pending error = %v", err)
	}

	t.Setenv("PRECREATE_REQUIRE_SECOND_REVIEW", "true")
	h := &pcFakeHandler{
		query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id") {
				return precreatePlanRow("pending_confirm", "alice", l), nil
			}
			if strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id") {
				return emptyPrecreateItemsRows(), nil
			}
			return nil, errors.New("unexpected query: " + query)
		},
		exec: func(string, []driver.NamedValue) (driver.Result, error) { return pcResult{affected: 1}, nil },
	}
	svc := newPCService(t, h)
	if _, err := svc.ConfirmPrecreate(ctx, 7, "alice"); err == nil || !strings.Contains(err.Error(), "确认人不能与计划生成人相同") {
		t.Fatalf("second review error = %v", err)
	}
	if h.begin != 0 {
		t.Fatalf("lock transaction must not start when second review rejects, begin=%d", h.begin)
	}
}

type pcConfirmEnv struct {
	items       []model.PrecreateItem
	snapshot    string
	planStatus  string
	planErr     string
	itemStatus  string
	itemErr     string
	ddlCalls    int
	failDDL     bool
	logPlanType string
	logStatus   string
	expired     bool
}

func newConfirmEnv(t *testing.T, env *pcConfirmEnv) (*Service, *pcFakeHandler, *time.Location) {
	t.Helper()
	l := shanghai(t)
	env.planStatus = "pending_confirm"
	env.itemStatus = "pending"
	h := &pcFakeHandler{
		query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "GROUP BY table_schema, table_name"):
				return pcRowsOf([]string{"table_schema", "table_name"}, []driver.Value{"db1", "t1"}), nil
			case strings.Contains(query, "information_schema.tables"):
				return pcRowsOf([]string{"table_name"}, []driver.Value{"t1"}), nil
			case strings.Contains(query, "information_schema.columns"):
				return columnRowsFor("t1"), nil
			case strings.Contains(query, "information_schema.partitions"):
				return partitionRowsFor("db1", "t1"), nil
			case strings.Contains(query, "SELECT VERSION()"):
				return pcRowsOf([]string{"version"}, []driver.Value{"8.0.11-TiDB-v7.1.9"}), nil
			case strings.Contains(query, "SELECT owner, expires_at FROM partition_admin.cluster_lock"):
				return pcRowsOf([]string{"owner", "expires_at"}, []driver.Value{"", nil}), nil
			case strings.Contains(query, "FROM partition_admin.partition_precreate_plan WHERE id"):
				return pcRowsOf(
					[]string{"id", "plan_no", "trigger_type", "status", "target_date", "selected_schemas_json", "snapshot_hash", "operator", "created_at", "confirmed_by", "confirmed_at", "finished_at", "error"},
					[]driver.Value{int64(1), "PCP20261218200000-abcd", "manual", env.planStatus, time.Date(2026, 12, 20, 0, 0, 0, 0, l), `["db1"]`, env.snapshot, "alice", time.Now(), "", nil, nil, env.planErr},
				), nil
			case strings.Contains(query, "FROM partition_admin.partition_precreate_item WHERE plan_id"):
				if len(env.items) == 0 {
					return emptyPrecreateItemsRows(), nil
				}
				it := env.items[0]
				pj, _ := json.Marshal(it.Partitions)
				return pcRowsOf(
					[]string{"id", "plan_id", "table_schema", "table_name", "partition_method", "time_kind", "partition_interval", "target_date", "base_upper_bound", "partition_count", "partitions_json", "sql_text", "status", "note", "error", "duration_ms"},
					[]driver.Value{int64(11), int64(1), it.TableSchema, it.TableName, it.PartitionMethod, it.TimeKind, it.PartitionInterval, time.Date(2026, 12, 20, 0, 0, 0, 0, l), it.BaseUpperBound, int64(it.PartitionCount), string(pj), it.SQLText, env.itemStatus, it.Note, env.itemErr, int64(0)},
				), nil
			}
			return nil, errors.New("unexpected query: " + query)
		},
		exec: func(query string, args []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(query, "ALTER TABLE"):
				env.ddlCalls++
				if env.failDDL {
					return nil, errors.New("ddl failed")
				}
				return pcResult{affected: 0}, nil
			case strings.Contains(query, "SET status = ?, finished_at = ?"):
				env.planStatus, _ = args[0].Value.(string)
				if len(args) > 2 {
					env.planErr, _ = args[2].Value.(string)
				}
				return pcResult{affected: 1}, nil
			case strings.Contains(query, "UPDATE partition_admin.partition_precreate_item SET status = ?"):
				env.itemStatus, _ = args[0].Value.(string)
				env.itemErr, _ = args[1].Value.(string)
				return pcResult{affected: 1}, nil
			case strings.Contains(query, "SET status = ?, error = ?"):
				env.planStatus, _ = args[0].Value.(string)
				env.planErr, _ = args[1].Value.(string)
				if env.planStatus == "expired" {
					env.expired = true
				}
				return pcResult{affected: 1}, nil
			case strings.Contains(query, "SET status = 'executing'"):
				env.planStatus = "executing"
				return pcResult{affected: 1}, nil
			case strings.Contains(query, "INSERT INTO partition_admin.execution_log"):
				if len(args) >= 8 {
					env.logPlanType, _ = args[2].Value.(string)
					env.logStatus, _ = args[7].Value.(string)
				}
				return pcResult{lastID: 1}, nil
			}
			return pcResult{affected: 1}, nil
		},
	}
	return newPCService(t, h), h, l
}

func TestConfirmPrecreateExecutesDDLAndWritesLogs(t *testing.T) {
	t.Setenv("PRECREATE_REQUIRE_SECOND_REVIEW", "false")
	ctx := context.Background()
	env := &pcConfirmEnv{}
	svc, _, l := newConfirmEnv(t, env)
	items, err := svc.buildPrecreateItems(ctx, []string{"db1"}, time.Date(2026, 12, 20, 0, 0, 0, 0, l))
	if err != nil || len(items) != 1 {
		t.Fatalf("build items = %+v, %v", items, err)
	}
	env.items = items
	env.snapshot = planner.PrecreateSnapshotHash(items)

	plan, err := svc.ConfirmPrecreate(ctx, 1, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "success" || env.planStatus != "success" {
		t.Fatalf("plan status = %s (env %s)", plan.Status, env.planStatus)
	}
	if env.ddlCalls != 1 || env.itemStatus != "success" {
		t.Fatalf("ddlCalls=%d itemStatus=%s", env.ddlCalls, env.itemStatus)
	}
	if env.logPlanType != "precreate" || env.logStatus != "success" {
		t.Fatalf("execution log type=%q status=%q", env.logPlanType, env.logStatus)
	}
	if !strings.Contains(items[0].SQLText, "ADD PARTITION") {
		t.Fatalf("unexpected SQL: %s", items[0].SQLText)
	}
}

func TestConfirmPrecreateSnapshotMismatchExpires(t *testing.T) {
	t.Setenv("PRECREATE_REQUIRE_SECOND_REVIEW", "false")
	ctx := context.Background()
	env := &pcConfirmEnv{snapshot: "stale-snapshot"}
	svc, _, l := newConfirmEnv(t, env)
	items, err := svc.buildPrecreateItems(ctx, []string{"db1"}, time.Date(2026, 12, 20, 0, 0, 0, 0, l))
	if err != nil || len(items) != 1 {
		t.Fatalf("build items = %+v, %v", items, err)
	}
	env.items = items

	if _, err := svc.ConfirmPrecreate(ctx, 1, "bob"); err == nil || !strings.Contains(err.Error(), "分区元数据已变化，请重新生成预创建计划") {
		t.Fatalf("mismatch error = %v", err)
	}
	if !env.expired || env.planStatus != "expired" {
		t.Fatalf("plan must be expired: env=%+v", env)
	}
	if env.ddlCalls != 0 || env.itemStatus != "pending" {
		t.Fatalf("must not execute on mismatch: ddl=%d itemStatus=%s", env.ddlCalls, env.itemStatus)
	}
}

func TestConfirmPrecreateDDLFailureMarksPlanFailed(t *testing.T) {
	t.Setenv("PRECREATE_REQUIRE_SECOND_REVIEW", "false")
	ctx := context.Background()
	env := &pcConfirmEnv{failDDL: true}
	svc, _, l := newConfirmEnv(t, env)
	items, err := svc.buildPrecreateItems(ctx, []string{"db1"}, time.Date(2026, 12, 20, 0, 0, 0, 0, l))
	if err != nil || len(items) != 1 {
		t.Fatalf("build items = %+v, %v", items, err)
	}
	env.items = items
	env.snapshot = planner.PrecreateSnapshotHash(items)

	plan, err := svc.ConfirmPrecreate(ctx, 1, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != "failed" || !strings.Contains(env.planErr, "ddl failed") {
		t.Fatalf("plan = %+v envErr=%q", plan, env.planErr)
	}
	if env.ddlCalls != 1 || env.itemStatus != "failed" || !strings.Contains(env.itemErr, "ddl failed") {
		t.Fatalf("ddlCalls=%d itemStatus=%s itemErr=%q", env.ddlCalls, env.itemStatus, env.itemErr)
	}
	if env.logPlanType != "precreate" || env.logStatus != "failed" {
		t.Fatalf("execution log type=%q status=%q", env.logPlanType, env.logStatus)
	}
}
