package planner

import (
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/tidbmeta"
)

func colMeta(method, expr, col, typ string, parts ...tidbmeta.PartitionMeta) *tidbmeta.TableMeta {
	for i := range parts {
		parts[i].Method = method
		parts[i].Expression = expr
		parts[i].Ordinal = i + 1
	}
	return &tidbmeta.TableMeta{
		Exists: true, Partitioned: true, Method: method, Expression: expr,
		Columns:    map[string]tidbmeta.ColumnMeta{col: {Name: col, DataType: typ}},
		Partitions: parts,
	}
}

func pm(name, desc string) tidbmeta.PartitionMeta {
	return tidbmeta.PartitionMeta{Name: name, Description: desc}
}

func target(l *time.Location, y int, m time.Month, d int) time.Time {
	return time.Date(y, m, d, 0, 0, 0, 0, l)
}

func TestPrecreateDailyAddPartitionByTargetDate(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261215", "'2026-12-16'"),
		pm("p20261216", "'2026-12-17'"),
		pm("p20261217", "'2026-12-18'"),
	)
	req := PrecreateRequest{TableSchema: "db1", TableName: "t1", TargetDate: target(l, 2026, 12, 20)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.PartitionInterval != "day" || it.TimeKind != "datetime" {
		t.Fatalf("expected pending day/datetime, got %s/%s/%s (%s)", it.Status, it.PartitionInterval, it.TimeKind, it.Note)
	}
	// target 12-20: coverage must include 12-20 whole day -> uppers 12-19, 12-20, 12-21
	want := "ALTER TABLE `db1`.`t1` ADD PARTITION (PARTITION `p20261218` VALUES LESS THAN ('2026-12-19'), " +
		"PARTITION `p20261219` VALUES LESS THAN ('2026-12-20'), PARTITION `p20261220` VALUES LESS THAN ('2026-12-21'));"
	if it.SQLText != want {
		t.Fatalf("sql mismatch:\n got %s\nwant %s", it.SQLText, want)
	}
	if it.PartitionCount != 3 || it.Partitions[0].Lower != "2026-12-18 00:00:00" || it.BaseUpperBound != "2026-12-18 00:00:00" {
		t.Fatalf("unexpected partitions %+v base=%s", it.Partitions, it.BaseUpperBound)
	}
}

func TestPrecreateNoopWhenCovered(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p202612", "'2027-01-01 00:00:00'"),
		pm("p202701", "'2027-02-01 00:00:00'"),
		pm("p202702", "'2027-03-01 00:00:00'"),
	)
	req := PrecreateRequest{TableSchema: "db3", TableName: "t3", TargetDate: target(l, 2027, 2, 15)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "noop" || it.PartitionInterval != "month" {
		t.Fatalf("expected noop month, got %s (%s) %s", it.Status, it.Note, it.SQLText)
	}
}

func TestPrecreateMonthlyReorganizeEmptyMaxvalue(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p202611", "'2026-12-01 00:00:00'"),
		pm("p202612", "'2027-01-01 00:00:00'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	req := PrecreateRequest{TableSchema: "db3", TableName: "t3", TargetDate: target(l, 2027, 2, 15)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.PartitionInterval != "month" {
		t.Fatalf("expected pending, got %s (%s)", it.Status, it.Note)
	}
	// target 2027-02-15: uppers 2027-02-01, 2027-03-01
	want := "ALTER TABLE `db3`.`t3` REORGANIZE PARTITION `pmax` INTO (" +
		"PARTITION `p202701` VALUES LESS THAN ('2027-02-01 00:00:00'), " +
		"PARTITION `p202702` VALUES LESS THAN ('2027-03-01 00:00:00'), " +
		"PARTITION `pmax` VALUES LESS THAN (MAXVALUE));"
	if it.SQLText != want {
		t.Fatalf("sql mismatch:\n got %s\nwant %s", it.SQLText, want)
	}
}

func TestPrecreateYearlyGranularity(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p2024", "'2025-01-01 00:00:00'"),
		pm("p2025", "'2026-01-01 00:00:00'"),
		pm("p2026", "'2027-01-01 00:00:00'"),
	)
	req := PrecreateRequest{TableSchema: "db", TableName: "ty", TargetDate: target(l, 2028, 6, 1)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.PartitionInterval != "year" {
		t.Fatalf("expected pending year, got %s/%s (%s)", it.Status, it.PartitionInterval, it.Note)
	}
	// target 2028-06-01: need upper 2028-01-01 and 2029-01-01 (covers 2028)
	want := "ALTER TABLE `db`.`ty` ADD PARTITION (PARTITION `p2027` VALUES LESS THAN ('2028-01-01 00:00:00'), " +
		"PARTITION `p2028` VALUES LESS THAN ('2029-01-01 00:00:00'));"
	if it.SQLText != want || it.PartitionCount != 2 {
		t.Fatalf("got %s count=%d (%s)", it.SQLText, it.PartitionCount, it.Note)
	}
}

func TestPrecreateSkipsNonEmptyMaxvalue(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261216", "'2026-12-17'"),
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked, meta.MaxValueHasRows = true, true
	req := PrecreateRequest{TableSchema: "db1", TableName: "t1", TargetDate: target(l, 2026, 12, 21)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "已有数据") || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected skipped for non-empty MAXVALUE, got %s (%s) parts=%d count=%d", it.Status, it.Note, len(it.Partitions), it.PartitionCount)
	}
	meta.MaxValueChecked = false
	if it := PlanPrecreateTable(meta, req, l); it.Status != "skipped" {
		t.Fatalf("unchecked MAXVALUE must be skipped, got %s", it.Status)
	}
}

func TestPrecreateEpochSecondsRange(t *testing.T) {
	l := loc(t)
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, l).Unix()
	d2 := time.Date(2027, 1, 1, 0, 0, 0, 0, l).Unix()
	meta := colMeta("RANGE", "`ts`", "ts", "bigint",
		pm("p202611", itoa(d1)),
		pm("p202612", itoa(d2)),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	req := PrecreateRequest{TableSchema: "db4", TableName: "t4", TargetDate: target(l, 2027, 1, 15)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.TimeKind != "epoch_seconds" {
		t.Fatalf("expected pending epoch, got %s/%s (%s)", it.Status, it.TimeKind, it.Note)
	}
	d3 := time.Date(2027, 2, 1, 0, 0, 0, 0, l).Unix()
	want := "ALTER TABLE `db4`.`t4` REORGANIZE PARTITION `pmax` INTO (PARTITION `p202701` VALUES LESS THAN (" + itoa(d3) +
		"), PARTITION `pmax` VALUES LESS THAN MAXVALUE);"
	if it.SQLText != want {
		t.Fatalf("sql mismatch:\n got %s\nwant %s", it.SQLText, want)
	}
}

func TestPrecreateToDaysAndWeekly(t *testing.T) {
	l := loc(t)
	day := func(y int, m time.Month, d int) int { return toDays(time.Date(y, m, d, 0, 0, 0, 0, l)) }
	meta := colMeta("RANGE", "to_days(`d`)", "d", "date",
		pm("w20261130", itoa(int64(day(2026, 12, 7)))),
		pm("w20261207", itoa(int64(day(2026, 12, 14)))),
		pm("w20261214", itoa(int64(day(2026, 12, 21)))),
	)
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 24)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.PartitionInterval != "week" || it.TimeKind != "to_days" {
		t.Fatalf("got %s/%s/%s (%s)", it.Status, it.PartitionInterval, it.TimeKind, it.Note)
	}
	// target 12-24: next upper 12-28 covers target
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `w20261221` VALUES LESS THAN (" + itoa(int64(day(2026, 12, 28))) + "));"
	if it.SQLText != want {
		t.Fatalf("got %s want %s", it.SQLText, want)
	}
	if day(2007, 10, 7) != 733321 {
		t.Fatalf("toDays mismatch: %d", day(2007, 10, 7))
	}
}

func TestPrecreateNamingByUpperAndYYYYMMDD(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE", "`dt`", "dt", "int",
		pm("p20261217", "20261217"),
		pm("p20261218", "20261218"),
	)
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 20)}
	it := PlanPrecreateTable(meta, req, l)
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p20261219` VALUES LESS THAN (20261219), PARTITION `p20261220` VALUES LESS THAN (20261220), PARTITION `p20261221` VALUES LESS THAN (20261221));"
	if it.Status != "pending" || it.SQLText != want || it.TimeKind != "yyyymmdd" {
		t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
	}
}

func TestPrecreateNoPartitionCountLimit(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20200101", "'2020-01-02'"),
		pm("p20200102", "'2020-01-03'"),
	)
	// 2020-01-03 .. 2027-06-01 is ~2690 days; must not be capped at 400
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2027, 6, 1)}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "pending" || it.PartitionCount <= 400 {
		t.Fatalf("expected uncapped partition plan, got %s count=%d (%s)", it.Status, it.PartitionCount, it.Note)
	}
	if it.Partitions[len(it.Partitions)-1].Upper != "2027-06-02 00:00:00" {
		t.Fatalf("last upper should cover 2027-06-01, got %s", it.Partitions[len(it.Partitions)-1].Upper)
	}
}

func TestPrecreateSkipsUnsupportedAndInvalid(t *testing.T) {
	l := loc(t)
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2027, 1, 1)}
	if it := PlanPrecreateTable(&tidbmeta.TableMeta{Exists: true, Partitioned: true, Method: "HASH"}, req, l); it.Status != "skipped" {
		t.Fatalf("HASH must be skipped, got %s", it.Status)
	}
	one := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime", pm("p1", "'2026-12-18'"))
	if it := PlanPrecreateTable(one, req, l); it.Status != "skipped" || !strings.Contains(it.Note, "不足 2 个") {
		t.Fatalf("single partition must be skipped with reason, got %s (%s)", it.Status, it.Note)
	}
}

func TestPrecreateMaxValueProbeErrorNote(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueErr = "SELECT command denied"
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 21), Interval: "day"}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "SELECT command denied") || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected skipped with probe error, got %s (%s) parts=%d", it.Status, it.Note, len(it.Partitions))
	}
}

func TestPrecreateReorganizeUnsupportedOnOldTiDB(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	meta.ReorganizeUnsupported, meta.ServerVersion = true, "5.7.25-TiDB-v6.5.12"
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 21), Interval: "day"}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "v7.0") || it.SQLText != "" {
		t.Fatalf("expected skipped on TiDB < v7, got %s (%s)", it.Status, it.Note)
	}
	meta2 := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime", pm("p20261217", "'2026-12-18'"))
	meta2.ReorganizeUnsupported = true
	if it := PlanPrecreateTable(meta2, req, l); it.Status != "pending" || !strings.Contains(it.SQLText, "ADD PARTITION") {
		t.Fatalf("ADD PARTITION should still work on old TiDB, got %s (%s)", it.Status, it.Note)
	}
}

func TestPrecreateReorganizeVersionCheckErrorFailsClosed(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	meta.ReorganizeErr = "SELECT VERSION failed"
	req := PrecreateRequest{TableSchema: "db", TableName: "t", TargetDate: target(l, 2026, 12, 21), Interval: "day"}
	it := PlanPrecreateTable(meta, req, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "SELECT VERSION failed") ||
		it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected conservative skip on version probe error, got %s (%s) sql=%q parts=%d", it.Status, it.Note, it.SQLText, len(it.Partitions))
	}
}

func TestPrecreateSnapshotHashCoversContent(t *testing.T) {
	items := []model.PrecreateItem{
		{TableSchema: "db", TableName: "t1", Status: "pending", PartitionInterval: "day", TargetDate: "2027-06-01",
			Partitions: []model.PrecreatePartitionBound{{Name: "p1", Lower: "a", Upper: "b"}}, SQLText: "sql1"},
		{TableSchema: "db", TableName: "t2", Status: "skipped", Note: "x"},
	}
	h1 := PrecreateSnapshotHash(items)
	h2 := PrecreateSnapshotHash([]model.PrecreateItem{items[1], items[0]})
	if h1 != h2 {
		t.Fatal("hash should be order independent")
	}
	changed := append([]model.PrecreateItem(nil), items...)
	changed[0].SQLText = "sql2"
	if PrecreateSnapshotHash(changed) == h1 {
		t.Fatal("hash should change when SQL changes")
	}
	added := append(append([]model.PrecreateItem(nil), items...), model.PrecreateItem{TableSchema: "db", TableName: "t3", Status: "noop"})
	if PrecreateSnapshotHash(added) == h1 {
		t.Fatal("hash should change when table set changes")
	}
}

func TestClassifyPrecreateTableRules(t *testing.T) {
	l := loc(t)
	cases := []struct {
		name     string
		meta     *tidbmeta.TableMeta
		wantTime bool
		wantIv   string
		wantLbl  string
	}{
		{
			name: "day",
			meta: colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
				pm("p20261216", "'2026-12-17 00:00:00'"), pm("p20261217", "'2026-12-18 00:00:00'")),
			wantTime: true, wantIv: "day", wantLbl: "日分区",
		},
		{
			name: "week",
			meta: colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
				pm("pW20260907", "'2026-09-14 00:00:00'"), pm("pW20260914", "'2026-09-21 00:00:00'")),
			wantTime: true, wantIv: "week", wantLbl: "周分区",
		},
		{
			name: "month",
			meta: colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
				pm("p202611", "'2026-12-01 00:00:00'"), pm("p202612", "'2027-01-01 00:00:00'")),
			wantTime: true, wantIv: "month", wantLbl: "月分区",
		},
		{
			name: "year",
			meta: colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
				pm("p2025", "'2026-01-01 00:00:00'"), pm("p2026", "'2027-01-01 00:00:00'")),
			wantTime: true, wantIv: "year", wantLbl: "年分区",
		},
		{
			name: "non-time range on int column",
			meta: colMeta("RANGE", "`c1`", "c1", "int",
				pm("p0", "0"), pm("p1", "10"), pm("p2", "MAXVALUE")),
			wantTime: false, wantLbl: "非时间分区",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPrecreateTable(tc.meta, l)
			if got.IsTime != tc.wantTime || got.Interval != tc.wantIv || got.Label != tc.wantLbl {
				t.Fatalf("got %+v, want time=%v iv=%s label=%s", got, tc.wantTime, tc.wantIv, tc.wantLbl)
			}
		})
	}
}

func TestClassifyPrecreateTableEdgeCases(t *testing.T) {
	l := loc(t)
	cases := []struct {
		name     string
		meta     *tidbmeta.TableMeta
		wantTime bool
		wantKind string
		wantIv   string
		wantLbl  string
	}{
		{name: "nil meta", meta: nil, wantLbl: "非时间分区"},
		{name: "unpartitioned", meta: &tidbmeta.TableMeta{Exists: true}, wantLbl: "非时间分区"},
		{name: "list method", meta: colMeta("LIST", "`c`", "c", "datetime", pm("p1", "'2026-12-18'")), wantLbl: "非时间分区"},
		{
			name:     "bad time boundary",
			meta:     colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'bad'")),
			wantTime: true, wantKind: "datetime", wantLbl: "时间分区（无法识别粒度）",
		},
		{
			name:     "unrecognized granularity gap",
			meta:     colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-17'"), pm("p2", "'2026-12-20'")),
			wantTime: true, wantKind: "datetime", wantLbl: "时间分区（无法识别粒度）",
		},
		{
			name:     "only maxvalue",
			meta:     colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("pmax", "MAXVALUE")),
			wantTime: true, wantKind: "datetime", wantLbl: "时间分区（无法识别粒度）",
		},
		{
			name: "yyyymmdd integer day",
			meta: colMeta("RANGE", "`d`", "d", "int",
				pm("p20261217", "20261217"), pm("p20261218", "20261218")),
			wantTime: true, wantKind: "yyyymmdd", wantIv: "day", wantLbl: "日分区",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyPrecreateTable(tc.meta, l)
			if got.IsTime != tc.wantTime || got.TimeKind != tc.wantKind || got.Interval != tc.wantIv || got.Label != tc.wantLbl {
				t.Fatalf("got %+v, want time=%v kind=%s iv=%s label=%s", got, tc.wantTime, tc.wantKind, tc.wantIv, tc.wantLbl)
			}
		})
	}
}
