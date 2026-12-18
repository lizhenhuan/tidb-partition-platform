package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
)

func TestReconcileAddChangedSkipsAddAndKeepsDrop(t *testing.T) {
	stored := []model.Item{
		{ID: 1, PlanID: 10, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop sql"},
		{ID: 2, PlanID: 10, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p9"}}, PartitionCount: 1, SQLText: "add old"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := []model.Item{
		{ID: 1, PlanID: 10, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop sql"},
		{ID: 2, PlanID: 10, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p10"}}, PartitionCount: 1, SQLText: "add new",
			Note: "预建分区：新增 1 个，覆盖至 2026-12-20 00:00:00"},
	}
	items, expired := reconcile(stored, fresh, snap)
	if expired {
		t.Fatal("add-only change must not expire the plan")
	}
	if items[0].Status != "pending" || items[0].SQLText != "drop sql" {
		t.Fatalf("drop item must stay executable: %+v", items[0])
	}
	it := items[1]
	if it.Status != "skipped" || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("changed add item must be cleared and skipped: %+v", it)
	}
	if it.ID != 2 || it.PlanID != 10 {
		t.Fatalf("identity not preserved: %+v", it)
	}
	if !strings.Contains(it.Note, "预建条件在预览后发生变化") || !strings.Contains(it.Note, "预建分区：新增 1 个") {
		t.Fatalf("unexpected note: %q", it.Note)
	}
}

func TestReconcileAddBecomesSkippedAtConfirm(t *testing.T) {
	stored := []model.Item{
		{ID: 3, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p9"}}, PartitionCount: 1, SQLText: "add sql"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := []model.Item{
		{ID: 3, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "skipped",
			Note: "预建分区：MAXVALUE 分区 pmax 中已有数据，拆分会重写数据"},
	}
	items, expired := reconcile(stored, fresh, snap)
	if expired {
		t.Fatal("add item becoming skipped must not expire the plan")
	}
	it := items[0]
	if it.Status != "skipped" || it.SQLText != "" || len(it.Partitions) != 0 || it.PartitionCount != 0 {
		t.Fatalf("skipped add item must be cleared: %+v", it)
	}
	if !strings.Contains(it.Note, "预建条件在预览后发生变化") || !strings.Contains(it.Note, "已有数据") {
		t.Fatalf("unexpected note: %q", it.Note)
	}
}

func TestReconcileDropChangeExpiresPlan(t *testing.T) {
	stored := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}, {Name: "p2"}}, PartitionCount: 2, SQLText: "drop p1,p2"},
	}
	snap := planner.SnapshotHash(stored)

	same := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}, {Name: "p2"}}, PartitionCount: 2, SQLText: "drop p1,p2"},
	}
	if _, expired := reconcile(stored, same, snap); expired {
		t.Fatal("identical drop item must not expire")
	}

	changed := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop p1"},
	}
	if _, expired := reconcile(stored, changed, snap); !expired {
		t.Fatal("changed drop partition list must expire the plan")
	}

	skipped := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "skipped", Note: "读取元数据失败"},
	}
	if _, expired := reconcile(stored, skipped, snap); !expired {
		t.Fatal("drop item becoming skipped must expire the plan")
	}
}

func TestReconcileLegacyEmptyActionIsDrop(t *testing.T) {
	stored := []model.Item{
		{ID: 1, Action: "", TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop p1"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop p1"},
	}
	items, expired := reconcile(stored, fresh, snap)
	if expired || items[0].Status != "pending" || items[0].Action != planner.ActionDrop {
		t.Fatalf("legacy drop item should reconcile unchanged: expired=%v item=%+v", expired, items[0])
	}
}

func TestReconcileAddSkippedAtPreviewNeverBecomesPending(t *testing.T) {
	stored := []model.Item{
		{ID: 4, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "skipped",
			Partitions: []model.PartitionBound{}, Note: "预建分区：未能确认 MAXVALUE 分区 pmax 是否为空"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := []model.Item{
		{ID: 4, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p9"}}, PartitionCount: 1, SQLText: "ADD PARTITION"},
	}
	items, expired := reconcile(stored, fresh, snap)
	if expired {
		t.Fatal("add appearing after preview must not expire the plan")
	}
	if items[0].Status != "skipped" || items[0].SQLText != "" || len(items[0].Partitions) != 0 || items[0].PartitionCount != 0 {
		t.Fatalf("stored skipped add must be kept as skipped: %+v", items[0])
	}
}

func TestReconcileNoChangeKeepsEverythingPending(t *testing.T) {
	stored := []model.Item{
		{ID: 1, Action: planner.ActionDrop, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p1"}}, PartitionCount: 1, SQLText: "drop p1"},
		{ID: 2, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p9"}}, PartitionCount: 1, SQLText: "add p9"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := append([]model.Item(nil), stored...)
	items, expired := reconcile(stored, fresh, snap)
	if expired {
		t.Fatal("unchanged plan must not expire")
	}
	if len(items) != 2 || items[0].Status != "pending" || items[1].Status != "pending" || items[1].SQLText != "add p9" {
		t.Fatalf("unexpected items: %+v", items)
	}
}

func TestReplanForConfirmAddReusesPersistedBaseTime(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	stored := model.Item{
		ID: 42, PlanID: 7, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", RetentionDays: 7,
		CutoffTime: "2026-12-17 23:59:30", Status: "pending",
	}
	now := time.Date(2026, 12, 18, 0, 1, 0, 0, l)
	got := replanForConfirm(stored, testCfg, meta, nil, now, l)
	base, err := time.ParseInLocation(planner.DisplayLayout, stored.CutoffTime, l)
	if err != nil {
		t.Fatal(err)
	}
	want := planner.PlanPrecreateUntil(testCfg, meta, base, l)
	if got.Status != "pending" || got.SQLText != want.SQLText || got.CutoffTime != stored.CutoffTime {
		t.Fatalf("confirm plan should reuse preview base time:\n got %s %q (%s)\nwant %s %q", got.Status, got.SQLText, got.CutoffTime, want.Status, want.SQLText)
	}
	if got.ID != 42 || got.PlanID != 7 || got.Action != planner.ActionAdd {
		t.Fatalf("identity not preserved: %+v", got)
	}
	nowBased := planner.PlanPrecreateUntil(testCfg, meta, now, l)
	if nowBased.SQLText == got.SQLText {
		t.Fatal("test setup should produce a different plan when base time moves past midnight")
	}
}

func TestReplanForConfirmAddFallsBackToNowWhenCutoffInvalid(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	want := planner.PlanPrecreateUntil(testCfg, meta, now, l)
	for _, cutoff := range []string{"", "not-a-time"} {
		stored := model.Item{ID: 8, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", CutoffTime: cutoff}
		got := replanForConfirm(stored, testCfg, meta, nil, now, l)
		if got.SQLText != want.SQLText || got.CutoffTime != "2026-12-17 10:00:00" {
			t.Fatalf("cutoff %q should fall back to now: %+v", cutoff, got)
		}
		if got.ID != 8 {
			t.Fatalf("item identity lost: %+v", got)
		}
	}
}

func TestReplanForConfirmMetaErrorDegradesItem(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	for _, action := range []string{"", planner.ActionDrop, planner.ActionAdd} {
		stored := model.Item{ID: 5, PlanID: 2, Action: action, TableSchema: "db", TableName: "t", RetentionDays: 7}
		got := replanForConfirm(stored, testCfg, nil, errors.New("conn refused"), now, l)
		if got.Status != "skipped" || !strings.Contains(got.Note, "读取元数据失败: conn refused") {
			t.Fatalf("action %q: unexpected degraded item %+v", action, got)
		}
		if got.Action != stored.ActionOrDefault() || got.ID != 5 || got.PlanID != 2 {
			t.Fatalf("action %q: identity or action lost: %+v", action, got)
		}
		if got.SQLText != "" || len(got.Partitions) != 0 || got.PartitionCount != 0 {
			t.Fatalf("action %q: degraded item must be clean: %+v", action, got)
		}
	}
}

func TestReplanForConfirmLegacyDropItem(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored := model.Item{ID: 9, PlanID: 3, Action: "", TableSchema: "db", TableName: "t", RetentionDays: 7}
	got := replanForConfirm(stored, testCfg, meta, nil, now, l)
	want := planner.PlanItem(planner.ActionDrop, testCfg, meta, now, l)
	if got.Action != planner.ActionDrop || got.Status != want.Status || got.SQLText != want.SQLText || got.PartitionCount != want.PartitionCount {
		t.Fatalf("legacy drop replan mismatch:\n got %+v\nwant %+v", got, want)
	}
	if got.ID != 9 || got.PlanID != 3 {
		t.Fatalf("identity not preserved: %+v", got)
	}
}
