package tidbmeta

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"
)

type ColumnMeta struct {
	Name     string
	DataType string
}

type PartitionMeta struct {
	Name        string
	Method      string
	Expression  string
	Description string
	Ordinal     int
	Rows        int64
	PartitionID int64
}

type TableMeta struct {
	Schema      string
	Table       string
	Exists      bool
	Partitioned bool
	Method      string
	Expression  string
	Columns     map[string]ColumnMeta
	Partitions  []PartitionMeta
	// MaxValueChecked/MaxValueHasRows 由 CheckMaxValue 填充，用于判断能否安全拆分 MAXVALUE 分区
	MaxValueChecked bool
	MaxValueHasRows bool
	// MaxValueErr 记录探测失败原因；探测失败只影响预建项，不影响清理项
	MaxValueErr string
	// ReorganizeUnsupported 为 true 表示当前 TiDB 版本（< v7.0）不支持 REORGANIZE PARTITION
	ReorganizeUnsupported bool
	// ReorganizeErr 记录版本探测失败原因；探测失败时保守跳过 REORGANIZE
	ReorganizeErr string
	ServerVersion string
}

var tidbVerRe = regexp.MustCompile(`TiDB-v(\d+)\.`)

// ReorganizeSupported reports whether the connected TiDB supports ALTER TABLE ... REORGANIZE PARTITION
// (introduced in v7.0). Unknown version strings are treated as supported.
func ReorganizeSupported(ctx context.Context, db *sql.DB) (bool, string, error) {
	var v string
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&v); err != nil {
		return true, "", err
	}
	m := tidbVerRe.FindStringSubmatch(v)
	if m == nil {
		return true, v, nil
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return true, v, nil
	}
	return major >= 7, v, nil
}

func quoteIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

// CheckMaxValue probes whether the trailing MAXVALUE partition (if any) holds rows.
func CheckMaxValue(ctx context.Context, db *sql.DB, m *TableMeta) error {
	if m == nil || len(m.Partitions) == 0 {
		return nil
	}
	last := m.Partitions[0]
	for _, p := range m.Partitions {
		if p.Ordinal > last.Ordinal {
			last = p
		}
	}
	if !strings.EqualFold(strings.TrimSpace(last.Description), "MAXVALUE") {
		return nil
	}
	var one int
	err := db.QueryRowContext(ctx, "SELECT 1 FROM "+quoteIdent(m.Schema)+"."+quoteIdent(m.Table)+
		" PARTITION ("+quoteIdent(last.Name)+") LIMIT 1").Scan(&one)
	switch {
	case err == sql.ErrNoRows:
		m.MaxValueHasRows = false
	case err != nil:
		return err
	default:
		m.MaxValueHasRows = true
	}
	m.MaxValueChecked = true
	return nil
}

func Load(ctx context.Context, db *sql.DB, schema, table string) (*TableMeta, error) {
	m := &TableMeta{Schema: schema, Table: table, Columns: map[string]ColumnMeta{}}

	var name string
	err := db.QueryRowContext(ctx,
		`SELECT table_name FROM information_schema.tables WHERE table_schema = ? AND table_name = ? AND table_type = 'BASE TABLE'`,
		schema, table).Scan(&name)
	if err == sql.ErrNoRows {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	m.Exists = true

	colRows, err := db.QueryContext(ctx,
		`SELECT column_name, data_type FROM information_schema.columns WHERE table_schema = ? AND table_name = ? ORDER BY ordinal_position`,
		schema, table)
	if err != nil {
		return nil, err
	}
	defer colRows.Close()
	for colRows.Next() {
		var c ColumnMeta
		if err := colRows.Scan(&c.Name, &c.DataType); err != nil {
			return nil, err
		}
		m.Columns[strings.ToLower(c.Name)] = ColumnMeta{Name: c.Name, DataType: strings.ToLower(c.DataType)}
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	rows, err := db.QueryContext(ctx,
		`SELECT partition_name, COALESCE(partition_method,''), COALESCE(partition_expression,''), COALESCE(partition_description,''),
		        partition_ordinal_position, COALESCE(table_rows,0), COALESCE(tidb_partition_id,0)
		 FROM information_schema.partitions
		 WHERE table_schema = ? AND table_name = ? AND partition_name IS NOT NULL
		 ORDER BY partition_ordinal_position`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p PartitionMeta
		if err := rows.Scan(&p.Name, &p.Method, &p.Expression, &p.Description, &p.Ordinal, &p.Rows, &p.PartitionID); err != nil {
			return nil, err
		}
		m.Partitions = append(m.Partitions, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(m.Partitions) > 0 {
		m.Partitioned = true
		m.Method = m.Partitions[0].Method
		m.Expression = m.Partitions[0].Expression
	}
	return m, nil
}

// systemSchemas are excluded from precreate schema selection.
var systemSchemas = []string{
	"information_schema", "mysql", "performance_schema", "metrics_schema", "inspection_schema", "partition_admin",
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ListUserSchemas returns selectable business schemas, excluding TiDB system schemas
// and the platform control schema partition_admin.
func ListUserSchemas(ctx context.Context, db *sql.DB) ([]string, error) {
	args := make([]any, len(systemSchemas))
	for i, s := range systemSchemas {
		args[i] = s
	}
	rows, err := db.QueryContext(ctx,
		`SELECT schema_name FROM information_schema.schemata
		 WHERE LOWER(schema_name) NOT IN (`+placeholders(len(systemSchemas))+`)
		 ORDER BY schema_name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

type RangePartitionTable struct {
	Schema string
	Table  string
}

// ListRangePartitionedTables lists tables whose partitions are all RANGE / RANGE COLUMNS.
// HASH / LIST partitioned tables and non-partitioned tables are ignored.
func ListRangePartitionedTables(ctx context.Context, db *sql.DB, schemas []string) ([]RangePartitionTable, error) {
	if len(schemas) == 0 {
		return nil, nil
	}
	args := make([]any, len(schemas))
	for i, s := range schemas {
		args[i] = s
	}
	rows, err := db.QueryContext(ctx,
		`SELECT table_schema, table_name
		 FROM information_schema.partitions
		 WHERE table_schema IN (`+placeholders(len(schemas))+`) AND partition_name IS NOT NULL
		 GROUP BY table_schema, table_name
		 HAVING SUM(CASE WHEN UPPER(TRIM(partition_method)) IN ('RANGE', 'RANGE COLUMNS') THEN 0 ELSE 1 END) = 0
		 ORDER BY table_schema, table_name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RangePartitionTable
	for rows.Next() {
		var t RangePartitionTable
		if err := rows.Scan(&t.Schema, &t.Table); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// LoadRangeTables loads metadata for every RANGE / RANGE COLUMNS partitioned table in
// one schema using a fixed number of bulk queries (instead of three queries per table).
// Results are returned in table-name order; tables with no partitions are omitted from
// Partitioned/Method/Expression in the same way as Load.
func LoadRangeTables(ctx context.Context, db *sql.DB, schema string) ([]*TableMeta, error) {
	tables, err := ListRangePartitionedTables(ctx, db, []string{schema})
	if err != nil {
		return nil, err
	}
	if len(tables) == 0 {
		return nil, nil
	}
	byName := make(map[string]*TableMeta, len(tables))
	order := make([]string, 0, len(tables))
	nameArgs := make([]any, 0, len(tables))
	for _, t := range tables {
		m := &TableMeta{Schema: schema, Table: t.Table, Exists: true, Columns: map[string]ColumnMeta{}}
		byName[t.Table] = m
		order = append(order, t.Table)
		nameArgs = append(nameArgs, t.Table)
	}
	in := placeholders(len(nameArgs))

	colArgs := append([]any{schema}, nameArgs...)
	colRows, err := db.QueryContext(ctx,
		`SELECT table_name, column_name, data_type FROM information_schema.columns
		 WHERE table_schema = ? AND table_name IN (`+in+`)
		 ORDER BY table_name, ordinal_position`, colArgs...)
	if err != nil {
		return nil, err
	}
	for colRows.Next() {
		var table, col, dt string
		if err := colRows.Scan(&table, &col, &dt); err != nil {
			colRows.Close()
			return nil, err
		}
		if m := byName[table]; m != nil {
			m.Columns[strings.ToLower(col)] = ColumnMeta{Name: col, DataType: strings.ToLower(dt)}
		}
	}
	if err := colRows.Err(); err != nil {
		colRows.Close()
		return nil, err
	}
	colRows.Close()

	partArgs := append([]any{schema}, nameArgs...)
	partRows, err := db.QueryContext(ctx,
		`SELECT table_name, partition_name, COALESCE(partition_method,''), COALESCE(partition_expression,''),
		        COALESCE(partition_description,''), partition_ordinal_position, COALESCE(table_rows,0), COALESCE(tidb_partition_id,0)
		 FROM information_schema.partitions
		 WHERE table_schema = ? AND table_name IN (`+in+`) AND partition_name IS NOT NULL
		 ORDER BY table_name, partition_ordinal_position`, partArgs...)
	if err != nil {
		return nil, err
	}
	for partRows.Next() {
		var table string
		var p PartitionMeta
		if err := partRows.Scan(&table, &p.Name, &p.Method, &p.Expression, &p.Description, &p.Ordinal, &p.Rows, &p.PartitionID); err != nil {
			partRows.Close()
			return nil, err
		}
		if m := byName[table]; m != nil {
			m.Partitions = append(m.Partitions, p)
		}
	}
	if err := partRows.Err(); err != nil {
		partRows.Close()
		return nil, err
	}
	partRows.Close()

	out := make([]*TableMeta, 0, len(order))
	for _, name := range order {
		m := byName[name]
		if len(m.Partitions) > 0 {
			m.Partitioned = true
			m.Method = m.Partitions[0].Method
			m.Expression = m.Partitions[0].Expression
		}
		out = append(out, m)
	}
	return out, nil
}
