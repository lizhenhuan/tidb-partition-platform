package planner

import (
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/tidbmeta"
)

func TestPlanTableRejectsInvalidMetadata(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, l)
	cfg := model.Config{TableSchema: "d", TableName: "t", RetentionDays: 30, TimeKind: "auto", MaxDropPerRun: 100}

	cases := []struct {
		name string
		meta *tidbmeta.TableMeta
		cfg  model.Config
		want string
	}{
		{name: "table missing", meta: &tidbmeta.TableMeta{}, cfg: cfg, want: "表不存在"},
		{name: "not partitioned", meta: &tidbmeta.TableMeta{Exists: true}, cfg: cfg, want: "表未分区"},
		{name: "unsupported method", meta: &tidbmeta.TableMeta{Exists: true, Partitioned: true, Method: "HASH",
			Partitions: []tidbmeta.PartitionMeta{{Name: "p1", Method: "HASH", Description: "1", Ordinal: 1}}}, cfg: cfg, want: "不支持的分区类型"},
		{
			name: "mixed method",
			meta: &tidbmeta.TableMeta{Exists: true, Partitioned: true, Method: "RANGE COLUMNS", Expression: "`c`", Columns: map[string]tidbmeta.ColumnMeta{"c": {Name: "c", DataType: "datetime"}},
				Partitions: []tidbmeta.PartitionMeta{{Name: "p1", Method: "RANGE COLUMNS", Expression: "`c`", Description: "'2026-01-01'", Ordinal: 1}, {Name: "p2", Method: "RANGE", Expression: "`c`", Description: "'2026-01-02'", Ordinal: 2}}},
			cfg:  cfg,
			want: "多种分区类型",
		},
		{
			name: "invalid time kind",
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-01-01'")),
			cfg:  model.Config{TableSchema: "d", TableName: "t", RetentionDays: 30, TimeKind: "iso"},
			want: "无效的 time_kind",
		},
		{
			name: "unknown expression",
			meta: colMeta("RANGE", "year(`c`)", "c", "datetime", pm("p1", "2025")),
			cfg:  cfg,
			want: "无法自动识别",
		},
		{
			name: "unknown column",
			meta: colMeta("RANGE", "`missing`", "c", "datetime", pm("p1", "'2026-01-01'")),
			cfg:  cfg,
			want: "无法识别分区列",
		},
		{
			name: "non temporal column",
			meta: colMeta("RANGE", "`c`", "c", "varchar", pm("p1", "'2026-01-01'")),
			cfg:  cfg,
			want: "不是时间类型",
		},
		{
			name: "ambiguous integer boundary",
			meta: colMeta("RANGE", "`c`", "c", "int", pm("p1", "12345")),
			cfg:  cfg,
			want: "无法自动识别整型分区边界",
		},
		{
			name: "integer without boundaries",
			meta: colMeta("RANGE", "`c`", "c", "int", pm("pmax", "MAXVALUE")),
			cfg:  cfg,
			want: "无有效边界",
		},
		{
			name: "invalid datetime boundary",
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'not-a-date'")),
			cfg:  model.Config{TableSchema: "d", TableName: "t", RetentionDays: 30, TimeKind: "datetime"},
			want: "解析分区",
		},
		{
			name: "non monotonic boundaries",
			meta: colMeta("RANGE COLUMNS", "`c`", "c", "datetime", pm("p1", "'2026-12-10'"), pm("p2", "'2026-12-01'")),
			cfg:  model.Config{TableSchema: "d", TableName: "t", RetentionDays: 30, TimeKind: "datetime"},
			want: "边界非单调",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := PlanTable(tc.cfg, tc.meta, now, l)
			if it.Status != "skipped" {
				t.Fatalf("expected skipped, got %s (%s)", it.Status, it.Note)
			}
			if !strings.Contains(it.Note, tc.want) {
				t.Fatalf("note %q does not contain %q", it.Note, tc.want)
			}
			if it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
				t.Fatalf("skipped item must not contain SQL or partitions: %+v", it)
			}
		})
	}
}

func TestPlanTableAutoInfersTimeKinds(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, l)
	expiredUpper := time.Date(2026, 11, 1, 0, 0, 0, 0, l)
	keptUpper := time.Date(2026, 12, 1, 0, 0, 0, 0, l)
	toDaysValue := func(tm time.Time) string {
		return itoa(int64(toDays(tm)))
	}

	cases := []struct {
		name string
		meta *tidbmeta.TableMeta
	}{
		{
			name: "epoch_seconds",
			meta: colMeta("RANGE", "`ts`", "ts", "bigint",
				pm("p1", itoa(expiredUpper.Unix())), pm("p2", itoa(keptUpper.Unix()))),
		},
		{
			name: "epoch_millis",
			meta: colMeta("RANGE", "`ts`", "ts", "bigint",
				pm("p1", itoa(expiredUpper.UnixMilli())), pm("p2", itoa(keptUpper.UnixMilli()))),
		},
		{
			name: "unix_timestamp expression",
			meta: colMeta("RANGE", "unix_timestamp(`ts`)", "ts", "datetime",
				pm("p1", itoa(expiredUpper.Unix())), pm("p2", itoa(keptUpper.Unix()))),
		},
		{
			name: "yyyymmdd",
			meta: colMeta("RANGE", "`dt`", "dt", "int",
				pm("p1", expiredUpper.Format("20060102")), pm("p2", keptUpper.Format("20060102"))),
		},
		{
			name: "to_days",
			meta: colMeta("RANGE", "to_days(`d`)", "d", "date",
				pm("p1", toDaysValue(expiredUpper)), pm("p2", toDaysValue(keptUpper))),
		},
		{
			name: "date column",
			meta: colMeta("RANGE COLUMNS", "`d`", "d", "date",
				pm("p1", "'2026-11-01'"), pm("p2", "'2026-12-01'")),
		},
	}
	cfg := model.Config{TableSchema: "d", TableName: "t", RetentionDays: 30, TimeKind: "auto", MaxDropPerRun: 100}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			it := PlanTable(cfg, tc.meta, now, l)
			if it.Status != "pending" || it.PartitionCount != 1 || len(it.Partitions) != 1 {
				t.Fatalf("expected single pending partition, got %s count=%d (%s)", it.Status, it.PartitionCount, it.Note)
			}
			if it.Partitions[0].Name != "p1" || it.Partitions[0].Upper != "2026-11-01 00:00:00" {
				t.Fatalf("unexpected boundary: %+v", it.Partitions[0])
			}
		})
	}
}

func TestPlanTableBoundaryEqualToCutoffIsExpired(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p1", "'2026-11-17 00:00:00'"),
		pm("p2", "'2026-11-17 00:00:01'"),
		pm("pmax", "MAXVALUE"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, TimeKind: "datetime", MaxDropPerRun: 100}
	it := PlanTable(cfg, meta, now, l)
	if it.Status != "pending" || it.PartitionCount != 1 || it.Partitions[0].Name != "p1" {
		t.Fatalf("upper bound equal to cutoff must be dropped, got %+v", it)
	}
	if it.CutoffTime != "2026-11-17 00:00:00" {
		t.Fatalf("unexpected cutoff: %s", it.CutoffTime)
	}
}

func TestPlanTableAlwaysKeepsAtLeastOnePartition(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, l)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 1, TimeKind: "datetime", MaxDropPerRun: 100}

	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p1", "'2026-01-02'"), pm("p2", "'2026-01-03'"))
	it := PlanTable(cfg, meta, now, l)
	if it.Status != "pending" || it.PartitionCount != 1 || it.Partitions[0].Name != "p1" {
		t.Fatalf("expected only earliest partition dropped, got %+v", it)
	}
	if !strings.Contains(it.Note, "至少保留 1 个分区") {
		t.Fatalf("missing keep-one note: %q", it.Note)
	}

	single := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime", pm("p1", "'2026-01-02'"))
	it = PlanTable(cfg, single, now, l)
	if it.Status != "noop" || it.PartitionCount != 0 || !strings.Contains(it.Note, "至少保留 1 个分区") {
		t.Fatalf("single expired partition must be kept, got %+v", it)
	}
}

func TestPlanTableSortsByOrdinalAndAppliesMaxDrop(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, l)
	meta := &tidbmeta.TableMeta{
		Exists: true, Partitioned: true, Method: "RANGE COLUMNS", Expression: "`created_at`",
		Columns: map[string]tidbmeta.ColumnMeta{"created_at": {Name: "created_at", DataType: "datetime"}},
		Partitions: []tidbmeta.PartitionMeta{
			{Name: "p3", Method: "RANGE COLUMNS", Expression: "`created_at`", Description: "'2026-11-03 00:00:00'", Ordinal: 3},
			{Name: "p1", Method: "RANGE COLUMNS", Expression: "`created_at`", Description: "'2026-11-01 00:00:00'", Ordinal: 1},
			{Name: "p2", Method: "RANGE COLUMNS", Expression: "`created_at`", Description: "'2026-11-02 00:00:00'", Ordinal: 2},
			{Name: "p4", Method: "RANGE COLUMNS", Expression: "`created_at`", Description: "'2026-12-20 00:00:00'", Ordinal: 4},
		},
	}
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, TimeKind: "datetime", MaxDropPerRun: 0}
	it := PlanTable(cfg, meta, now, l)
	if it.Status != "pending" || it.PartitionCount != 3 {
		t.Fatalf("expected default limit to drop 3 partitions, got %+v", it)
	}
	if it.Partitions[0].Name != "p1" || it.Partitions[1].Name != "p2" || it.Partitions[2].Name != "p3" {
		t.Fatalf("partitions not ordered by ordinal: %+v", it.Partitions)
	}
	if it.Partitions[0].Lower != "MINVALUE" || it.Partitions[0].Upper != "2026-11-01 00:00:00" ||
		it.Partitions[1].Lower != "2026-11-01 00:00:00" || it.Partitions[2].Lower != "2026-11-02 00:00:00" {
		t.Fatalf("unexpected bound labels: %+v", it.Partitions)
	}

	cfg.MaxDropPerRun = 2
	it = PlanTable(cfg, meta, now, l)
	if it.PartitionCount != 2 || it.Partitions[1].Name != "p2" {
		t.Fatalf("max_drop_per_run not applied: %+v", it)
	}
	if !strings.Contains(it.Note, "单次上限 2") {
		t.Fatalf("missing cap note: %q", it.Note)
	}
}

func TestPlanTableStopsAtMaxValuePerPosition(t *testing.T) {
	l := loc(t)
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, l)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, TimeKind: "datetime", MaxDropPerRun: 100}

	first := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("pmax", "MAXVALUE"),
		pm("p1", "'2026-01-01 00:00:00'"),
	)
	if it := PlanTable(cfg, first, now, l); it.Status != "noop" || it.PartitionCount != 0 {
		t.Fatalf("MAXVALUE first must prevent any drop, got %+v", it)
	}

	middle := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p1", "'2026-01-01 00:00:00'"),
		pm("pmax", "MAXVALUE"),
		pm("p3", "'2026-01-02 00:00:00'"),
	)
	it := PlanTable(cfg, middle, now, l)
	if it.Status != "pending" || it.PartitionCount != 1 || it.Partitions[0].Name != "p1" {
		t.Fatalf("only prefix before MAXVALUE may be dropped, got %+v", it)
	}
}

func TestPlanTableUsesConfiguredTimezone(t *testing.T) {
	utc, err := time.LoadLocation("UTC")
	if err != nil {
		t.Fatal(err)
	}
	l := loc(t)
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, l)
	meta := colMeta("RANGE COLUMNS", "`created_at`", "created_at", "datetime",
		pm("p1", "'2026-11-17 00:00:00'"),
		pm("p2", "'2026-12-01 00:00:00'"),
		pm("pmax", "MAXVALUE"),
	)
	cfg := model.Config{TableSchema: "db", TableName: "t", RetentionDays: 30, TimeKind: "datetime", MaxDropPerRun: 100}
	itUTC := PlanTable(cfg, meta, now, utc)
	itLocal := PlanTable(cfg, meta, now, l)
	if itUTC.CutoffTime != "2026-11-16 16:00:00" {
		t.Fatalf("unexpected UTC cutoff: %s", itUTC.CutoffTime)
	}
	if itUTC.Status != "noop" || itUTC.PartitionCount != 0 {
		t.Fatalf("UTC cutoff should keep 2026-11-17 boundary, got %+v", itUTC)
	}
	if itLocal.CutoffTime != "2026-11-17 00:00:00" {
		t.Fatalf("unexpected local cutoff: %s", itLocal.CutoffTime)
	}
	if itLocal.Status != "pending" || itLocal.PartitionCount != 1 || itLocal.Partitions[0].Name != "p1" {
		t.Fatalf("local cutoff should expire 2026-11-17 boundary, got %+v", itLocal)
	}
}

func TestQuoteIdentAndBuildDropSQLEscapeBackticks(t *testing.T) {
	if got := QuoteIdent("a`b"); got != "`a``b`" {
		t.Fatalf("unexpected QuoteIdent: %s", got)
	}
	got := BuildDropSQL("d`b", "t`1", []string{"p`1", "p2"})
	want := "ALTER TABLE `d``b`.`t``1` DROP PARTITION `p``1`, `p2`;"
	if got != want {
		t.Fatalf("unexpected SQL:\n got %s\nwant %s", got, want)
	}
}

func TestSnapshotHashSkipsNonExecutableItems(t *testing.T) {
	pending := model.Item{Action: ActionDrop, TableSchema: "db", TableName: "t", Status: "pending", Partitions: []model.PartitionBound{{Name: "p1"}}}
	skipped := model.Item{Action: ActionDrop, TableSchema: "db", TableName: "t", Status: "skipped", Partitions: []model.PartitionBound{{Name: "p1"}}}
	noop := model.Item{Action: ActionDrop, TableSchema: "db", TableName: "t", Status: "noop", Partitions: []model.PartitionBound{{Name: "p2"}}}
	if SnapshotHash([]model.Item{skipped, noop}) == SnapshotHash([]model.Item{pending}) {
		t.Fatal("non-pending items must not affect the snapshot hash")
	}
	if SnapshotHash([]model.Item{skipped, noop}) != SnapshotHash(nil) {
		t.Fatal("plan with no executable items must hash the same as an empty plan")
	}
	if SnapshotHash([]model.Item{pending}) == SnapshotHash([]model.Item{skipped}) {
		t.Fatal("status change must change hash when pending items exist")
	}
}

func TestParseBoundFormatsAndErrors(t *testing.T) {
	l := loc(t)
	tm, isMax, label, err := parseBound("'2026-11-17 00:00:00'", "datetime", l)
	if err != nil || isMax || !tm.Equal(time.Date(2026, 11, 17, 0, 0, 0, 0, l)) || label != "2026-11-17 00:00:00" {
		t.Fatalf("unexpected datetime parse: %v %v %q %v", tm, isMax, label, err)
	}
	tm, _, _, err = parseBound("'2026-11-17'", "datetime", l)
	if err != nil || tm.Format("2006-01-02") != "2026-11-17" {
		t.Fatalf("date parse failed: %v %v", tm, err)
	}
	tm, _, _, err = parseBound("'2026-11-17T00:00:00+08:00'", "datetime", l)
	if err != nil || !tm.Equal(time.Date(2026, 11, 17, 0, 0, 0, 0, l)) {
		t.Fatalf("rfc3339 parse failed: %v %v", tm, err)
	}
	_, isMax, label, err = parseBound(" maxvalue ", "datetime", l)
	if err != nil || !isMax || label != "MAXVALUE" {
		t.Fatalf("maxvalue parse failed: %v %v %q", isMax, label, err)
	}
	if _, _, _, err := parseBound("'bad'", "datetime", l); err == nil {
		t.Fatal("expected datetime parse error")
	}
	if _, _, _, err := parseBound("'bad'", "yyyymmdd", l); err == nil {
		t.Fatal("expected yyyymmdd parse error")
	}
	if _, _, _, err := parseBound("abc", "epoch_seconds", l); err == nil {
		t.Fatal("expected integer parse error")
	}
	if _, _, _, err := parseBound("1", "unknown_kind", l); err == nil || !strings.Contains(err.Error(), "不支持的 time_kind") {
		t.Fatalf("expected unsupported kind error, got %v", err)
	}
	if got, _, _, err := parseBound("733321", "to_days", l); err != nil || got.Format("2006-01-02") != "2007-10-07" {
		t.Fatalf("to_days parse failed: %v %v", got, err)
	}
}

func TestNormalizeExpr(t *testing.T) {
	if got := normalizeExpr(" `Created_At` "); got != "created_at" {
		t.Fatalf("unexpected normalized expr: %q", got)
	}
	if got := normalizeExpr(" TO_DAYS( `d` ) "); got != "to_days(d)" {
		t.Fatalf("unexpected normalized expr: %q", got)
	}
}
