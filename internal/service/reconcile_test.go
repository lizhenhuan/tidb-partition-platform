package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
)

func TestReplanForConfirmLegacyDropItem(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored := model.Item{ID: 9, PlanID: 3, Action: "", TableSchema: "db", TableName: "t", RetentionDays: 7}
	got := replanForConfirm(stored, testCfg, meta, nil, now, l)
	want := planner.PlanTable(testCfg, meta, now, l)
	if got.Action != planner.ActionDrop || got.Status != want.Status || got.SQLText != want.SQLText || got.PartitionCount != want.PartitionCount {
		t.Fatalf("legacy drop replan mismatch:\n got %+v\nwant %+v", got, want)
	}
	if got.ID != 9 || got.PlanID != 3 {
		t.Fatalf("identity not preserved: %+v", got)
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
		if got.Action != planner.ActionDrop || got.ID != 5 || got.PlanID != 2 {
			t.Fatalf("action %q: identity or action lost: %+v", action, got)
		}
		if got.SQLText != "" || len(got.Partitions) != 0 || got.PartitionCount != 0 {
			t.Fatalf("action %q: degraded item must be clean: %+v", action, got)
		}
	}
}

func TestReplanForConfirmAddDegradesToDrop(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored := model.Item{ID: 4, PlanID: 8, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", RetentionDays: 7}
	got := replanForConfirm(stored, testCfg, meta, nil, now, l)
	if got.Action != planner.ActionDrop {
		t.Fatalf("replanned item must be drop, got %q", got.Action)
	}
	if got.ID != 4 || got.PlanID != 8 {
		t.Fatalf("identity not preserved: %+v", got)
	}
}

func TestReconcileLegacyAddSnapshotExpires(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(false)
	drop := planner.PlanTable(testCfg, meta, now, l)
	drop.Action = planner.ActionDrop
	drop.ID = 1
	stored := []model.Item{
		drop,
		{ID: 2, PlanID: 10, Action: planner.ActionAdd, TableSchema: "db", TableName: "t", Status: "pending",
			Partitions: []model.PartitionBound{{Name: "p9"}}, PartitionCount: 1,
			SQLText: "ALTER TABLE `db`.`t` ADD PARTITION (PARTITION `p9` VALUES LESS THAN ('2026-12-19'));"},
	}
	snap := planner.SnapshotHash(stored)
	fresh := make([]model.Item, len(stored))
	for i := range stored {
		fresh[i] = replanForConfirm(stored[i], testCfg, meta, nil, now, l)
	}
	if _, expired := reconcile(stored, fresh, snap); !expired {
		t.Fatal("legacy add item must not survive confirm; snapshot must expire")
	}
}
