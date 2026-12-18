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

var testCfg = model.Config{TableSchema: "db", TableName: "t", RetentionDays: 7, TimeKind: "auto", MaxDropPerRun: 100}

func previewDrop(t *testing.T, meta *tidbmeta.TableMeta, now time.Time) ([]model.Item, string) {
	l := shanghai(t)
	items := []model.Item{planner.PlanTable(testCfg, meta, now, l)}
	items[0].Action = planner.ActionDrop
	items[0].ID = 1
	return items, planner.SnapshotHash(items)
}

func confirmDrop(t *testing.T, stored []model.Item, snap string, meta *tidbmeta.TableMeta, metaErr error, now time.Time) ([]model.Item, bool) {
	l := shanghai(t)
	fresh := make([]model.Item, len(stored))
	for i, it := range stored {
		fresh[i] = replanForConfirm(it, testCfg, meta, metaErr, now, l)
	}
	return reconcile(stored, fresh, snap)
}

func TestConfirmDropChangeExpires(t *testing.T) {
	l := shanghai(t)
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, l)
	stored, snap := previewDrop(t, dailyMeta(false), now)
	if stored[0].Status != "pending" {
		t.Fatalf("expected pending drop, got %s (%s)", stored[0].Status, stored[0].Note)
	}
	items, expired := confirmDrop(t, stored, snap, dailyMeta(false), nil, now)
	if expired {
		t.Fatal("unchanged metadata must not expire the plan")
	}
	if items[0].Status != "pending" || items[0].SQLText != stored[0].SQLText {
		t.Fatalf("replan changed: %+v", items[0])
	}
	meta := dailyMeta(false)
	meta.Partitions = meta.Partitions[1:]
	if _, expired := confirmDrop(t, stored, snap, meta, nil, now); !expired {
		t.Fatalf("drop change must expire the plan")
	}
	if _, expired := confirmDrop(t, stored, snap, nil, errors.New("conn refused"), now); !expired {
		t.Fatalf("metadata read failure must expire the plan")
	}
}

func TestPreviewDropOnlyNoAddItems(t *testing.T) {
	l := shanghai(t)
	meta := dailyMeta(false)
	it := planner.PlanTable(testCfg, meta, time.Date(2026, 12, 17, 10, 0, 0, 0, l), l)
	if it.Status != "pending" || it.PartitionCount != 1 || it.SQLText == "" {
		t.Fatalf("expected pending drop item, got %+v", it)
	}
}
