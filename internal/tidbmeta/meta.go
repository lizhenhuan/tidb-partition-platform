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
