package planner

import (
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/tidbmeta"
)

func TestPlanPrecreateValidationErrors(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	baseCfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 2}

	cases := []struct {
		name string
		cfg  model.Config
		meta *tidbmeta.TableMeta
		want string
	}{
		{
			name: "disabled by empty interval",
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateAhead: 2},
			meta: &tidbmeta.TableMeta{Exists: true},
			want: "未开启",
		},
		{
			name: "disabled by zero ahead",
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "day"},
			meta: &tidbmeta.TableMeta{Exists: true},
			want: "未开启",
		},
		{
			name: "table missing",
			cfg:  baseCfg,
			meta: &tidbmeta.TableMeta{},
			want: "表不存在",
		},
		{
			name: "not partitioned",
			cfg:  baseCfg,
			meta: &tidbmeta.TableMeta{Exists: true},
			want: "表未分区",
		},
		{
			name: "unsupported method",
			cfg:  baseCfg,
			meta: colMeta("LIST", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")),
			want: "不支持的分区类型",
		},
		{
			name: "mixed method",
			cfg:  baseCfg,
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
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "iso", PrecreateInterval: "day", PrecreateAhead: 2},
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")),
			want: "无效的 time_kind",
		},
		{
			name: "invalid boundary",
			cfg:  baseCfg,
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'bad'")),
			want: "解析分区",
		},
		{
			name: "maxvalue not last",
			cfg:  baseCfg,
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("pmax", "MAXVALUE"), pm("p1", "'2026-12-18'")),
			want: "不是最后一个分区",
		},
		{
			name: "duplicate boundaries",
			cfg:  baseCfg,
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-18'"), pm("p2", "'2026-12-18'")),
			want: "边界非单调",
		},
		{
			name: "only maxvalue",
			cfg:  baseCfg,
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("pmax", "MAXVALUE")),
			want: "没有可参照的分区边界",
		},
		{
			name: "invalid interval",
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "hour", PrecreateAhead: 2},
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")),
			want: "无效的预建粒度",
		},
		{
			name: "auto interval needs two bounds",
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "auto", PrecreateAhead: 2},
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")),
			want: "分区数不足 2 个",
		},
		{
			name: "auto interval unrecognized gap",
			cfg:  model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "auto", PrecreateAhead: 2},
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-17'"), pm("p2", "'2026-12-20'")),
			want: "无法从最后两个分区边界",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := PlanPrecreate(tc.cfg, tc.meta, now, l)
			if it.Status != "skipped" {
				t.Fatalf("expected skipped, got %s", it.Status)
			}
			if !strings.HasPrefix(it.Note, "预建分区：") || !strings.Contains(it.Note, tc.want) {
				t.Fatalf("note %q does not match %q", it.Note, tc.want)
			}
			if it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
				t.Fatalf("skipped add item must be clean: %+v", it)
			}
			if it.Action != ActionAdd {
				t.Fatalf("expected add action, got %q", it.Action)
			}
		})
	}
}

func TestPlanPrecreateRejectsNameCollisionCaseInsensitive(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	cfg := model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 2}
	for _, existingName := range []string{"p20261218", "P20261218"} {
		t.Run(existingName, func(t *testing.T) {
			meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
				pm(existingName, "'2026-12-17 00:00:00'"),
				pm("weird", "'2026-12-18 00:00:00'"),
			)
			it := PlanPrecreate(cfg, meta, now, l)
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
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, l).UnixMilli()
	d2 := time.Date(2027, 1, 1, 0, 0, 0, 0, l).UnixMilli()
	d3 := time.Date(2027, 2, 1, 0, 0, 0, 0, l).UnixMilli()
	meta := colMeta("RANGE", "`ts`", "ts", "bigint",
		pm("p202611", itoa(d1)),
		pm("p202612", itoa(d2)),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", TimeKind: "auto", PrecreateInterval: "month", PrecreateAhead: 1}
	it := PlanPrecreate(cfg, meta, now, l)
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p202701` VALUES LESS THAN (" + itoa(d3) + "));"
	if it.Status != "pending" || it.SQLText != want || it.PartitionCount != 1 {
		t.Fatalf("unexpected plan: %s %s (%s)", it.Status, it.SQLText, it.Note)
	}
}

func TestPlanPrecreateNamingStrategies(t *testing.T) {
	l := loc(t)
	cfg := model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 1}

	t.Run("single boundary names by lower", func(t *testing.T) {
		meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p20261217", "'2026-12-18'"))
		it := PlanPrecreate(cfg, meta, time.Date(2026, 12, 17, 10, 0, 0, 0, l), l)
		want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p20261218` VALUES LESS THAN ('2026-12-19'));"
		if it.Status != "pending" || it.SQLText != want {
			t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
		}
	})

	t.Run("existing names by upper", func(t *testing.T) {
		meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
			pm("p20261218", "'2026-12-19'"),
			pm("p20261226", "'2026-12-26'"),
		)
		it := PlanPrecreate(cfg, meta, time.Date(2026, 12, 26, 10, 0, 0, 0, l), l)
		want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p20261227` VALUES LESS THAN ('2026-12-27'), PARTITION `p20261228` VALUES LESS THAN ('2026-12-28'));"
		if it.Status != "pending" || it.SQLText != want || it.PartitionCount != 2 {
			t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
		}
	})

	t.Run("unrecognized names fall back to default", func(t *testing.T) {
		meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
			pm("foo", "'2026-12-01 00:00:00'"),
			pm("bar", "'2027-01-01 00:00:00'"),
		)
		monthCfg := cfg
		monthCfg.PrecreateInterval = "month"
		it := PlanPrecreate(monthCfg, meta, time.Date(2026, 12, 17, 10, 0, 0, 0, l), l)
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

func TestPlanPrecreateTruncatesBaseToSeconds(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime",
		pm("p20261217", "'2026-12-18'"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 2}
	base := time.Date(2026, 12, 17, 10, 0, 0, 999999999, l)
	a := PlanPrecreate(cfg, meta, base, l)
	b := PlanPrecreateUntil(cfg, meta, base.Truncate(time.Second), l)
	if a.CutoffTime != "2026-12-17 10:00:00" {
		t.Fatalf("base not truncated: %s", a.CutoffTime)
	}
	if a.SQLText != b.SQLText || a.Status != b.Status {
		t.Fatalf("nanoseconds must not change the plan: %q vs %q", a.SQLText, b.SQLText)
	}
}

func TestPlanPrecreateCapsAtMaxPerRun(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p20261217", "'2026-12-18'"))
	cfg := model.Config{TableSchema: "db", TableName: "t", TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 1000}
	it := PlanPrecreate(cfg, meta, time.Date(2026, 12, 17, 10, 0, 0, 0, l), l)
	if it.Status != "pending" || it.PartitionCount != MaxPrecreatePerRun || len(it.Partitions) != MaxPrecreatePerRun {
		t.Fatalf("expected cap %d, got status=%s count=%d parts=%d", MaxPrecreatePerRun, it.Status, it.PartitionCount, len(it.Partitions))
	}
	if !strings.Contains(it.Note, "上限 400") || !strings.Contains(it.Note, "剩余分区") {
		t.Fatalf("missing cap note: %q", it.Note)
	}
	if it.Partitions[0].Name != "p20261218" {
		t.Fatalf("unexpected first partition: %+v", it.Partitions[0])
	}
}

func TestPrecreateEnabledAndIntervalValidation(t *testing.T) {
	cases := []struct {
		interval string
		ahead    int
		want     bool
	}{
		{"", 0, false},
		{"", 5, false},
		{"day", 0, false},
		{"day", -1, false},
		{"day", 1, true},
		{"auto", 2, true},
		{"month", 3, true},
	}
	for _, tc := range cases {
		cfg := model.Config{PrecreateInterval: tc.interval, PrecreateAhead: tc.ahead}
		if got := PrecreateEnabled(cfg); got != tc.want {
			t.Fatalf("PrecreateEnabled(%q, %d) = %v, want %v", tc.interval, tc.ahead, got, tc.want)
		}
	}
	valid := map[string]bool{"": true, "auto": true, "day": true, "week": true, "month": true, "year": false, "hour": false, "DAY": false}
	for v, want := range valid {
		if got := ValidInterval(v); got != want {
			t.Fatalf("ValidInterval(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestPlanItemDispatch(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p20261217", "'2026-12-18'"))
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 1, TimeKind: "datetime", PrecreateInterval: "day", PrecreateAhead: 1}
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)

	add := PlanItem(ActionAdd, cfg, meta, now, l)
	if add.Action != ActionAdd || add.Status != "pending" {
		t.Fatalf("expected add action, got %+v", add)
	}
	drop := PlanItem(ActionDrop, cfg, meta, now, l)
	if drop.Action != ActionDrop {
		t.Fatalf("expected drop action, got %+v", drop)
	}
	legacy := PlanItem("", cfg, meta, now, l)
	if legacy.Action != ActionDrop {
		t.Fatalf("legacy empty action must default to drop, got %q", legacy.Action)
	}
}
