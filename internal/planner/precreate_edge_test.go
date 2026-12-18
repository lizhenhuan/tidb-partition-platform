package planner

import (
	"strings"
	"testing"
	"time"

	"partition-platform/internal/tidbmeta"
)

func TestPlanPrecreateValidationErrors(t *testing.T) {
	l := loc(t)
	meta2 := func(parts ...tidbmeta.PartitionMeta) *tidbmeta.TableMeta {
		return colMeta("RANGE COLUMNS", "`c`", "c", "datetime", parts...)
	}
	baseReq := func() PrecreateRequest {
		return PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 18)}
	}

	cases := []struct {
		name string
		req  PrecreateRequest
		meta *tidbmeta.TableMeta
		want string
	}{
		{
			name: "table missing",
			req:  baseReq(),
			meta: &tidbmeta.TableMeta{},
			want: "表不存在",
		},
		{
			name: "not partitioned",
			req:  baseReq(),
			meta: &tidbmeta.TableMeta{Exists: true},
			want: "表未分区",
		},
		{
			name: "unsupported method",
			req:  baseReq(),
			meta: colMeta("LIST", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")),
			want: "不支持的分区类型",
		},
		{
			name: "mixed method",
			req:  baseReq(),
			meta: &tidbmeta.TableMeta{Exists: true, Partitioned: true, Method: "RANGE COLUMNS", Expression: "`c`",
				Columns: map[string]tidbmeta.ColumnMeta{"c": {Name: "c", DataType: "datetime"}},
				Partitions: []tidbmeta.PartitionMeta{
					{Name: "p1", Method: "RANGE COLUMNS", Expression: "`c`", Description: "'2026-12-18'", Ordinal: 1},
					{Name: "p2", Method: "RANGE", Expression: "`c`", Description: "'2026-12-19'", Ordinal: 2},
				}},
			want: "多种分区类型",
		},
		{
			name: "invalid time kind",
			req:  func() PrecreateRequest { r := baseReq(); r.TimeKind = "iso"; return r }(),
			meta: meta2(pm("p1", "'2026-12-18'")),
			want: "无效的 time_kind",
		},
		{
			name: "invalid boundary",
			req:  baseReq(),
			meta: meta2(pm("p1", "'bad'")),
			want: "解析分区",
		},
		{
			name: "maxvalue not last",
			req:  baseReq(),
			meta: meta2(pm("pmax", "MAXVALUE"), pm("p1", "'2026-12-18'")),
			want: "不是最后一个分区",
		},
		{
			name: "duplicate boundaries",
			req:  baseReq(),
			meta: meta2(pm("p1", "'2026-12-18'"), pm("p2", "'2026-12-18'")),
			want: "边界非单调",
		},
		{
			name: "only maxvalue",
			req:  baseReq(),
			meta: meta2(pm("pmax", "MAXVALUE")),
			want: "没有可参照的分区边界",
		},
		{
			name: "invalid interval",
			req:  func() PrecreateRequest { r := baseReq(); r.Interval = "hour"; return r }(),
			meta: meta2(pm("p1", "'2026-12-17'"), pm("p2", "'2026-12-18'")),
			want: "无效的分区粒度",
		},
		{
			name: "auto interval needs two bounds",
			req:  baseReq(),
			meta: meta2(pm("p1", "'2026-12-18'")),
			want: "分区数不足 2 个",
		},
		{
			name: "auto interval unrecognized gap",
			req:  baseReq(),
			meta: meta2(pm("p1", "'2026-12-17'"), pm("p2", "'2026-12-20'")),
			want: "无法从最后两个分区边界",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := PlanPrecreateTable(tc.meta, tc.req, l)
			if it.Status != "skipped" {
				t.Fatalf("expected skipped, got %s", it.Status)
			}
			if !strings.HasPrefix(it.Note, "预创建分区：") || !strings.Contains(it.Note, tc.want) {
				t.Fatalf("note %q does not match %q", it.Note, tc.want)
			}
			if it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
				t.Fatalf("skipped add item must be clean: %+v", it)
			}
		})
	}
}

func TestPlanPrecreateRejectsNameCollisionCaseInsensitive(t *testing.T) {
	l := loc(t)
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 18)}
	for _, existingName := range []string{"p20261218", "P20261218"} {
		t.Run(existingName, func(t *testing.T) {
			meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
				pm(existingName, "'2026-12-17 00:00:00'"),
				pm("weird", "'2026-12-18 00:00:00'"),
			)
			it := PlanPrecreateTable(meta, req, l)
			if it.Status != "skipped" || !strings.Contains(it.Note, "重名") {
				t.Fatalf("expected name collision skip, got %s (%s)", it.Status, it.Note)
			}
			if it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
				t.Fatalf("collision item must be clean: %+v", it)
			}
		})
	}
}

func TestPlanPrecreateEpochMillis(t *testing.T) {
	l := loc(t)
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, l).UnixMilli()
	d2 := time.Date(2027, 1, 1, 0, 0, 0, 0, l).UnixMilli()
	d3 := time.Date(2027, 2, 1, 0, 0, 0, 0, l).UnixMilli()
	meta := colMeta("RANGE", "`ts`", "ts", "bigint",
		pm("p202611", itoa(d1)),
		pm("p202612", itoa(d2)),
	)
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2027, 1, 15)}
	it := PlanPrecreateTable(meta, req, l)
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p202701` VALUES LESS THAN (" + itoa(d3) + "));"
	if it.Status != "pending" || it.SQLText != want || it.PartitionCount != 1 {
		t.Fatalf("unexpected plan: %s %s (%s)", it.Status, it.SQLText, it.Note)
	}
}

func TestPlanPrecreateNamingStrategies(t *testing.T) {
	l := loc(t)

	t.Run("names by lower", func(t *testing.T) {
		meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
			pm("p20261216", "'2026-12-17'"),
			pm("p20261217", "'2026-12-18'"),
		)
		req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 18)}
		it := PlanPrecreateTable(meta, req, l)
		want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p20261218` VALUES LESS THAN ('2026-12-19'));"
		if it.Status != "pending" || it.SQLText != want {
			t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
		}
	})

	t.Run("unrecognized names fall back to default", func(t *testing.T) {
		meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
			pm("foo", "'2026-12-01 00:00:00'"),
			pm("bar", "'2027-01-01 00:00:00'"),
		)
		req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2027, 1, 15)}
		it := PlanPrecreateTable(meta, req, l)
		want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p202701` VALUES LESS THAN ('2027-02-01 00:00:00'));"
		if it.Status != "pending" || it.SQLText != want {
			t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
		}
	})
}

func TestFormatBoundAllKinds(t *testing.T) {
	l := loc(t)
	tm := time.Date(2026, 12, 17, 1, 2, 3, 0, l)
	cases := []struct {
		kind   string
		sample string
		quoted bool
		want   string
	}{
		{kind: "datetime", sample: "2006-01-02", want: "'2026-12-17'"},
		{kind: "datetime", sample: "2006-01-02 15:04:05", want: "'2026-12-17 01:02:03'"},
		{kind: "epoch_seconds", want: itoa(tm.Unix())},
		{kind: "epoch_seconds", quoted: true, want: "'" + itoa(tm.Unix()) + "'"},
		{kind: "epoch_millis", want: itoa(tm.UnixMilli())},
		{kind: "yyyymmdd", want: "20261217"},
		{kind: "to_days", want: itoa(int64(toDays(tm)))},
	}
	for _, tc := range cases {
		got, err := formatBound(tm, tc.kind, tc.sample, tc.quoted)
		if err != nil || got != tc.want {
			t.Fatalf("formatBound(%s, %q, %v) = %q, %v; want %q", tc.kind, tc.sample, tc.quoted, got, err, tc.want)
		}
	}
	if _, err := formatBound(tm, "bad_kind", "", false); err == nil || !strings.Contains(err.Error(), "不支持的 time_kind") {
		t.Fatalf("expected unsupported kind error, got %v", err)
	}
}
