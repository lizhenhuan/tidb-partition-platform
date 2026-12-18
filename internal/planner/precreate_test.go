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

func TestPrecreateDailyAddPartition(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261215", "'2026-12-16'"),
		pm("p20261216", "'2026-12-17'"),
		pm("p20261217", "'2026-12-18'"),
	)
	cfg := model.Config{TableSchema: "db1", TableName: "t1", RetentionDays: 180, TimeKind: "auto", PrecreateInterval: "auto", PrecreateAhead: 3}
	it := PlanItem(ActionAdd, cfg, meta, now, l)
	if it.Status != "pending" || it.Action != ActionAdd {
		t.Fatalf("expected pending add, got %s (%s)", it.Status, it.Note)
	}
	// horizon = 2026-12-20 10:00 -> need uppers 12-19, 12-20, 12-21
	want := "ALTER TABLE `db1`.`t1` ADD PARTITION (PARTITION `p20261218` VALUES LESS THAN ('2026-12-19'), " +
		"PARTITION `p20261219` VALUES LESS THAN ('2026-12-20'), PARTITION `p20261220` VALUES LESS THAN ('2026-12-21'));"
	if it.SQLText != want {
		t.Fatalf("sql mismatch:\n got %s\nwant %s", it.SQLText, want)
	}
	if it.PartitionCount != 3 || it.Partitions[0].Lower != "2026-12-18 00:00:00" {
		t.Fatalf("unexpected partitions %+v", it.Partitions)
	}
}

func TestPrecreateNoopWhenCovered(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p202612", "'2027-01-01 00:00:00'"),
		pm("p202701", "'2027-02-01 00:00:00'"),
		pm("p202702", "'2027-03-01 00:00:00'"),
	)
	cfg := model.Config{TableSchema: "db3", TableName: "t3", RetentionDays: 180, PrecreateInterval: "month", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "noop" {
		t.Fatalf("expected noop, got %s (%s) %s", it.Status, it.Note, it.SQLText)
	}
}

func TestPrecreateMonthlyReorganizeEmptyMaxvalue(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p202611", "'2026-12-01 00:00:00'"),
		pm("p202612", "'2027-01-01 00:00:00'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	cfg := model.Config{TableSchema: "db3", TableName: "t3", RetentionDays: 180, PrecreateInterval: "auto", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "pending" {
		t.Fatalf("expected pending, got %s (%s)", it.Status, it.Note)
	}
	// horizon = 2027-02-17 -> uppers 2027-02-01, 2027-03-01
	want := "ALTER TABLE `db3`.`t3` REORGANIZE PARTITION `pmax` INTO (" +
		"PARTITION `p202701` VALUES LESS THAN ('2027-02-01 00:00:00'), " +
		"PARTITION `p202702` VALUES LESS THAN ('2027-03-01 00:00:00'), " +
		"PARTITION `pmax` VALUES LESS THAN (MAXVALUE));"
	if it.SQLText != want {
		t.Fatalf("sql mismatch:\n got %s\nwant %s", it.SQLText, want)
	}
}

func TestPrecreateSkipsNonEmptyMaxvalue(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261216", "'2026-12-17'"),
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked, meta.MaxValueHasRows = true, true
	cfg := model.Config{TableSchema: "db1", TableName: "t1", RetentionDays: 7, PrecreateInterval: "day", PrecreateAhead: 3}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "已有数据") || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected skipped for non-empty MAXVALUE, got %s (%s) parts=%d count=%d", it.Status, it.Note, len(it.Partitions), it.PartitionCount)
	}
	meta.MaxValueChecked = false
	if it := PlanPrecreate(cfg, meta, now, l); it.Status != "skipped" {
		t.Fatalf("unchecked MAXVALUE must be skipped, got %s", it.Status)
	}
}

func TestPrecreateEpochSecondsRange(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, l).Unix()
	d2 := time.Date(2027, 1, 1, 0, 0, 0, 0, l).Unix()
	meta := colMeta("RANGE", "`ts`", "ts", "bigint",
		pm("p202611", itoa(d1)),
		pm("p202612", itoa(d2)),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	cfg := model.Config{TableSchema: "db4", TableName: "t4", RetentionDays: 180, PrecreateInterval: "month", PrecreateAhead: 1}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "pending" {
		t.Fatalf("expected pending, got %s (%s)", it.Status, it.Note)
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
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	day := func(y int, m time.Month, d int) int { return toDays(time.Date(y, m, d, 0, 0, 0, 0, l)) }
	meta := colMeta("RANGE", "to_days(`d`)", "d", "date",
		pm("w20261130", itoa(int64(day(2026, 12, 7)))),
		pm("w20261207", itoa(int64(day(2026, 12, 14)))),
		pm("w20261214", itoa(int64(day(2026, 12, 21)))),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "auto", PrecreateAhead: 1}
	it := PlanPrecreate(cfg, meta, now, l)
	// horizon = 12-24 -> need upper 12-28
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `w20261221` VALUES LESS THAN (" + itoa(int64(day(2026, 12, 28))) + "));"
	if it.Status != "pending" || it.SQLText != want {
		t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
	}
	if day(2007, 10, 7) != 733321 {
		t.Fatalf("toDays mismatch: %d", day(2007, 10, 7))
	}
}

func TestPrecreateNamingByUpperAndYYYYMMDD(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE", "`dt`", "dt", "int",
		pm("p20261217", "20261217"),
		pm("p20261218", "20261218"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	want := "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p20261219` VALUES LESS THAN (20261219), PARTITION `p20261220` VALUES LESS THAN (20261220));"
	if it.Status != "pending" || it.SQLText != want {
		t.Fatalf("got %s %s (%s)", it.Status, it.SQLText, it.Note)
	}
}

func TestPrecreateCapAndDisabled(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20200101", "'2020-01-02'"),
		pm("p20200102", "'2020-01-03'"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 7}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "pending" || it.PartitionCount != MaxPrecreatePerRun || !strings.Contains(it.Note, "上限") {
		t.Fatalf("expected capped plan, got %s count=%d (%s)", it.Status, it.PartitionCount, it.Note)
	}
	cfg.PrecreateAhead = 0
	if it := PlanPrecreate(cfg, meta, now, l); it.Status != "skipped" {
		t.Fatalf("disabled precreate must be skipped, got %s", it.Status)
	}
}

func TestSnapshotHashIncludesAddItems(t *testing.T) {
	drop := model.Item{Action: ActionDrop, TableSchema: "db", TableName: "t", Status: "pending", Partitions: []model.PartitionBound{{Name: "p1"}}}
	add := model.Item{Action: ActionAdd, TableSchema: "db", TableName: "t", Status: "pending", Partitions: []model.PartitionBound{{Name: "p9"}}, SQLText: "a"}
	h1 := SnapshotHash([]model.Item{drop})
	h2 := SnapshotHash([]model.Item{drop, add})
	add.SQLText = "b"
	h3 := SnapshotHash([]model.Item{drop, add})
	legacy := drop
	legacy.Action = ""
	if h1 == h2 || h2 == h3 || SnapshotHash([]model.Item{legacy}) != h1 {
		t.Fatalf("snapshot hash should cover add items and stay compatible for drop items")
	}
}

func TestPrecreateBaseTimeIsStable(t *testing.T) {
	l := loc(t)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261216", "'2026-12-17'"),
		pm("p20261217", "'2026-12-18'"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 2}
	preview := time.Date(2026, 12, 17, 23, 59, 30, 0, l)
	a := PlanPrecreate(cfg, meta, preview, l)
	// 预览 23:59 → 确认 00:01：沿用预览时持久化的基准时间，SQL 不变
	base, err := time.ParseInLocation(DisplayLayout, a.CutoffTime, l)
	if err != nil {
		t.Fatal(err)
	}
	b := PlanPrecreateUntil(cfg, meta, base, l)
	if a.Status != "pending" || a.SQLText != b.SQLText || a.CutoffTime != "2026-12-17 23:59:30" {
		t.Fatalf("plan changed with same base: %q vs %q (%s)", a.SQLText, b.SQLText, a.CutoffTime)
	}
	// 若按确认时刻重新计算则会多一个分区（说明基准时间确实起作用）
	c := PlanPrecreate(cfg, meta, preview.Add(2*time.Minute), l)
	if c.SQLText == a.SQLText {
		t.Fatalf("expected different plan when base moves across midnight")
	}
}

func TestPrecreateMaxValueProbeErrorNote(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueErr = "SELECT command denied"
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "SELECT command denied") || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected skipped with probe error, got %s (%s) parts=%d", it.Status, it.Note, len(it.Partitions))
	}
	// 同一份元数据下清理项不受影响
	cfg.RetentionDays = 1
	meta.Partitions = append([]tidbmeta.PartitionMeta{{Name: "p20261201", Method: "RANGE COLUMNS", Expression: "`created_at`", Description: "'2026-12-02'"}}, meta.Partitions...)
	for i := range meta.Partitions {
		meta.Partitions[i].Ordinal = i + 1
	}
	if d := PlanItem(ActionDrop, cfg, meta, now, l); d.Status != "pending" || d.PartitionCount != 1 {
		t.Fatalf("drop item should still be planned, got %s (%s)", d.Status, d.Note)
	}
}

func TestPrecreateReorganizeUnsupportedOnOldTiDB(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	meta.ReorganizeUnsupported, meta.ServerVersion = true, "5.7.25-TiDB-v6.5.12"
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "v7.0") || it.SQLText != "" {
		t.Fatalf("expected skipped on TiDB < v7, got %s (%s)", it.Status, it.Note)
	}
	// 无 MAXVALUE 时旧版本仍可 ADD PARTITION
	meta2 := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime", pm("p20261217", "'2026-12-18'"))
	meta2.ReorganizeUnsupported = true
	if it := PlanPrecreate(cfg, meta2, now, l); it.Status != "pending" || !strings.Contains(it.SQLText, "ADD PARTITION") {
		t.Fatalf("ADD PARTITION should still work on old TiDB, got %s", it.Status)
	}
}

func TestPrecreateReorganizeVersionCheckErrorFailsClosed(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p20261217", "'2026-12-18'"),
		pm("pmax", "MAXVALUE"),
	)
	meta.MaxValueChecked = true
	meta.ReorganizeErr = "SELECT VERSION failed"
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, PrecreateInterval: "day", PrecreateAhead: 2}
	it := PlanPrecreate(cfg, meta, now, l)
	if it.Status != "skipped" || !strings.Contains(it.Note, "SELECT VERSION failed") ||
		it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("expected conservative skip on version probe error, got %s (%s) sql=%q parts=%d", it.Status, it.Note, it.SQLText, len(it.Partitions))
	}
	// 无 MAXVALUE 时不受版本探测失败影响
	meta2 := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime", pm("p20261217", "'2026-12-18'"))
	meta2.ReorganizeErr = "SELECT VERSION failed"
	if it := PlanPrecreate(cfg, meta2, now, l); it.Status != "pending" || !strings.Contains(it.SQLText, "ADD PARTITION") {
		t.Fatalf("ADD PARTITION should not depend on version probe, got %s (%s)", it.Status, it.Note)
	}
}
