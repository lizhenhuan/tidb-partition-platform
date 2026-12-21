package service

import (
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
)

func TestItemExecutableMatchesFreshDropItem(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(false)
	stored := planner.PlanTable(testCfg, meta, now, l)
	stored.Action = planner.ActionDrop
	stored.ID = 1
	fresh := replanForConfirm(stored, testCfg, meta, nil, now, l)
	if !itemExecutable(stored, fresh) {
		t.Fatalf("unchanged metadata must be executable: %+v", fresh)
	}
}

func TestItemExecutableRejectsChangedOrNonPending(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(false)
	stored := planner.PlanTable(testCfg, meta, now, l)
	stored.Action = planner.ActionDrop
	stored.ID = 1

	// metadata changed for this table -> fresh SQL differs
	changedMeta := dailyMeta(false)
	changedMeta.Partitions = changedMeta.Partitions[1:]
	fresh := replanForConfirm(stored, testCfg, changedMeta, nil, now, l)
	if itemExecutable(stored, fresh) {
		t.Fatal("changed metadata must not be executable")
	}

	// table fully dropped already -> fresh noop
	emptyMeta := dailyMeta(false)
	emptyMeta.Partitions = nil
	fresh = replanForConfirm(stored, testCfg, emptyMeta, nil, now, l)
	if itemExecutable(stored, fresh) {
		t.Fatal("noop replan must not be executable")
	}

	// retention config changed -> fresh SQL differs
	cfg2 := testCfg
	cfg2.RetentionDays = 30
	fresh = replanForConfirm(stored, cfg2, meta, nil, now, l)
	if itemExecutable(stored, fresh) {
		t.Fatal("changed retention must not be executable")
	}

	// add action is never executable via per-table drop
	addStored := stored
	addStored.Action = planner.ActionAdd
	if itemExecutable(addStored, stored) {
		t.Fatal("add item must not be executable")
	}
}

func TestSnapshotHashOfPendingItemsAfterPartialExecution(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	meta := dailyMeta(false)
	a := planner.PlanTable(testCfg, meta, now, l)
	a.Action = planner.ActionDrop
	a.ID = 1
	b := planner.PlanTable(testCfg, meta, now, l)
	b.Action = planner.ActionDrop
	b.ID = 2
	b.TableName = "t2"
	items := []model.Item{a, b}
	full := planner.SnapshotHash(items)

	// after executing item a, only item b remains pending; planning remaining items must match
	items[0].Status = "success"
	remaining := planner.SnapshotHash(items)
	if remaining == full {
		t.Fatal("pending snapshot must change after one item completes")
	}
	cfg2 := testCfg
	cfg2.TableName = "t2"
	fresh := make([]model.Item, len(items))
	fresh[0] = items[0]
	fresh[1] = replanForConfirm(items[1], cfg2, meta, nil, now, l)
	if planner.SnapshotHash(fresh) != remaining {
		t.Fatal("shared pending snapshot must match remaining replanned items")
	}
}
