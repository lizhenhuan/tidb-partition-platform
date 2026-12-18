package service

import (
	"errors"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
	"partition-platform/internal/tidbmeta"
)

func shanghai(t *testing.T) *time.Location {
	l, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func dailyMeta(withMax bool) *tidbmeta.TableMeta {
	parts := []tidbmeta.PartitionMeta{
		{Name: "p20261201", Description: "'2026-12-02 00:00:00'"},
		{Name: "p20261216", Description: "'2026-12-17 00:00:00'"},
		{Name: "p20261217", Description: "'2026-12-18 00:00:00'"},
	}
	if withMax {
		parts = append(parts, tidbmeta.PartitionMeta{Name: "pmax", Description: "MAXVALUE"})
	}
	for i := range parts {
		parts[i].Method, parts[i].Expression, parts[i].Ordinal = "RANGE COLUMNS", "`created_at`", i+1
	}
	return &tidbmeta.TableMeta{
		Exists: true, Partitioned: true, Method: "RANGE COLUMNS", Expression: "`created_at`",
		Columns:    map[string]tidbmeta.ColumnMeta{"created_at": {Name: "created_at", DataType: "datetime"}},
		Partitions: parts,
	}
}

var testCfg = model.Config{TableSchema: "db", TableName: "t", RetentionDays: 7, TimeKind: "auto", MaxDropPerRun: 100,
	PrecreateInterval: "day", PrecreateAhead: 2}

// preview builds stored items the same way Service.Preview does.
func preview(t *testing.T, meta *tidbmeta.TableMeta, now time.Time) ([]model.Item, string) {
	l := shanghai(t)
	items := []model.Item{
		planner.PlanItem(planner.ActionDrop, testCfg, meta, now, l),
		planner.PlanItem(planner.ActionAdd, testCfg, meta, now, l),
	}
	for i := range items {
		items[i].ID = int64(i + 1)
	}
	return items, planner.SnapshotHash(items)
}

func confirm(t *testing.T, stored []model.Item, snap string, meta *tidbmeta.TableMeta, metaErr error, now time.Time) ([]model.Item, bool) {
	l := shanghai(t)
	fresh := make([]model.Item, len(stored))
	for i, it := range stored {
		fresh[i] = replanForConfirm(it, testCfg, meta, metaErr, now, l)
	}
	return reconcile(stored, fresh, snap)
}

func TestConfirmAcrossMidnightKeepsPlan(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	stored, snap := preview(t, meta, time.Date(2026, 12, 17, 23, 59, 0, 0, l))
	if stored[0].Status != "pending" || stored[1].Status != "pending" {
		t.Fatalf("unexpected preview: %+v", stored)
	}
	items, expired := confirm(t, stored, snap, meta, nil, time.Date(2026, 12, 18, 0, 1, 0, 0, l))
	if expired {
		t.Fatalf("plan must not expire when only the clock crossed midnight")
	}
	if items[1].Status != "pending" || items[1].SQLText != stored[1].SQLText {
		t.Fatalf("add item changed: %s %q", items[1].Status, items[1].SQLText)
	}
}

func TestConfirmProbeFailureOnlySkipsAdd(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(true)
	meta.MaxValueChecked = true
	stored, snap := preview(t, meta, now)
	if stored[1].Status != "pending" {
		t.Fatalf("expected pending add at preview, got %s (%s)", stored[1].Status, stored[1].Note)
	}
	// 确认时 MAXVALUE 探测失败（如权限被收回）
	meta2 := dailyMeta(true)
	meta2.MaxValueErr = "SELECT command denied"
	items, expired := confirm(t, stored, snap, meta2, nil, now.Add(time.Minute))
	if expired {
		t.Fatalf("probe failure must not expire the whole plan")
	}
	if items[0].Status != "pending" || items[0].SQLText != stored[0].SQLText {
		t.Fatalf("drop item must still execute: %s", items[0].Status)
	}
	if items[1].Status != "skipped" || items[1].SQLText != "" {
		t.Fatalf("add item must be skipped: %s %q", items[1].Status, items[1].SQLText)
	}
}

func TestPreviewProbeFailureKeepsDrop(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(true)
	meta.MaxValueErr = "timeout"
	stored, _ := preview(t, meta, time.Date(2026, 12, 17, 10, 0, 0, 0, l))
	if stored[0].Status != "pending" || stored[1].Status != "skipped" {
		t.Fatalf("drop should be pending and add skipped, got %s / %s", stored[0].Status, stored[1].Status)
	}
}

func TestConfirmDropChangeExpires(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored, snap := preview(t, dailyMeta(false), now)
	meta := dailyMeta(false)
	meta.Partitions = meta.Partitions[1:] // 过期分区已被他人删除
	if _, expired := confirm(t, stored, snap, meta, nil, now); !expired {
		t.Fatalf("drop change must expire the plan")
	}
	if _, expired := confirm(t, stored, snap, nil, errors.New("conn refused"), now); !expired {
		t.Fatalf("metadata read failure must expire the plan")
	}
}

func TestConfirmNeverRunsAddThatAppearedLater(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(true) // MAXVALUE 未探测 → 预览时 add skipped
	stored, snap := preview(t, meta, now)
	if stored[1].Status != "skipped" {
		t.Fatalf("expected skipped add at preview, got %s", stored[1].Status)
	}
	meta2 := dailyMeta(true)
	meta2.MaxValueChecked = true
	items, expired := confirm(t, stored, snap, meta2, nil, now)
	if expired || items[1].Status == "pending" {
		t.Fatalf("add DDL not in preview must not run at confirm: expired=%v status=%s", expired, items[1].Status)
	}
}

func TestConfirmAddChangeStillRunsDrop(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored, snap := preview(t, dailyMeta(false), now)
	if stored[0].Status != "pending" || stored[1].Status != "pending" {
		t.Fatalf("expected drop+add pending at preview, got %s/%s", stored[0].Status, stored[1].Status)
	}
	// 确认前最后一个分区已推进：add 项需跳过，但 drop 项应照常执行
	meta := dailyMeta(false)
	meta.Partitions = append(meta.Partitions, tidbmeta.PartitionMeta{
		Name: "p20261218", Description: "'2026-12-19 00:00:00'",
		Method: "RANGE COLUMNS", Expression: "`created_at`", Ordinal: 4,
	})
	items, expired := confirm(t, stored, snap, meta, nil, now)
	if expired {
		t.Fatalf("add-only change must not expire the plan")
	}
	if items[0].Status != "pending" || items[0].SQLText != stored[0].SQLText {
		t.Fatalf("drop item must still execute: %s", items[0].Status)
	}
	if items[1].Status != "skipped" || items[1].SQLText != "" || len(items[1].Partitions) != 0 || items[1].PartitionCount != 0 {
		t.Fatalf("add item must be skipped cleanly: status=%s sql=%q parts=%d count=%d",
			items[1].Status, items[1].SQLText, len(items[1].Partitions), items[1].PartitionCount)
	}
}
