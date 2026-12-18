package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
	"partition-platform/internal/store"
	"partition-platform/internal/tidbmeta"
)

type Service struct {
	DB    *sql.DB
	Store *store.Store
	Loc   *time.Location
	Log   *slog.Logger

	versionMu           sync.Mutex
	versionLoaded       bool
	reorganizeSupported bool
	serverVersion       string
}

func New(db *sql.DB, st *store.Store, loc *time.Location, log *slog.Logger) *Service {
	return &Service{DB: db, Store: st, Loc: loc, Log: log}
}

func randomSuffix(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n*2]
}

func (s *Service) Preview(ctx context.Context, operator, triggerType, mode string, configIDs []int64) (*model.Plan, error) {
	var configs []model.Config
	var err error
	if len(configIDs) > 0 {
		configs, err = s.Store.ListConfigsByIDs(ctx, configIDs)
	} else {
		configs, err = s.Store.ListConfigs(ctx, true)
	}
	if err != nil {
		return nil, err
	}
	if len(configs) == 0 {
		return nil, errors.New("没有启用的保留策略配置")
	}
	if mode == "" {
		mode = "approve"
	}
	now := time.Now().In(s.Loc)
	items := make([]model.Item, 0, len(configs))
	for _, cfg := range configs {
		var it model.Item
		meta, err := tidbmeta.Load(ctx, s.DB, cfg.TableSchema, cfg.TableName)
		if err != nil {
			it = model.Item{
				Action:        planner.ActionDrop,
				TableSchema:   cfg.TableSchema,
				TableName:     cfg.TableName,
				RetentionDays: cfg.RetentionDays,
				Partitions:    []model.PartitionBound{},
				Status:        "skipped",
				Note:          "读取元数据失败: " + err.Error(),
				CutoffTime:    now.AddDate(0, 0, -cfg.RetentionDays).Format(planner.DisplayLayout),
			}
		} else {
			it = planner.PlanTable(cfg, meta, now, s.Loc)
			it.Action = planner.ActionDrop
		}
		items = append(items, it)
	}
	status := "pending_confirm"
	if mode == "dry_run" {
		status = "dry_run"
	}
	if status == "pending_confirm" {
		executable := 0
		for _, it := range items {
			if it.Status == "pending" {
				executable++
			}
		}
		if executable == 0 {
			status = "noop"
		}
	}
	plan := &model.Plan{
		PlanNo:       "PP" + now.Format("20060102150405") + "-" + randomSuffix(2),
		TriggerType:  triggerType,
		Mode:         mode,
		Status:       status,
		SnapshotHash: planner.SnapshotHash(items),
		Operator:     operator,
		Items:        items,
	}
	if err := s.Store.CreatePlan(ctx, plan); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "create_plan", plan.PlanNo, fmt.Sprintf("trigger=%s mode=%s tables=%d", triggerType, mode, len(items)))
	if mode == "dry_run" {
		for i := range plan.Items {
			it := &plan.Items[i]
			if it.Status != "pending" {
				continue
			}
			s.Log.Info("dry_run partition ddl", "plan_no", plan.PlanNo, "action", it.ActionOrDefault(), "schema", it.TableSchema, "table", it.TableName, "sql", it.SQLText)
			_ = s.Store.AddExecutionLog(ctx, &model.ExecutionLog{
				PlanID: plan.ID, ItemID: it.ID, TriggerType: triggerType,
				TableSchema: it.TableSchema, TableName: it.TableName, SQLText: it.SQLText,
				Status: "dry_run", AffectedPartitions: 0, DurationMs: 0,
			})
		}
	}
	return s.Store.GetPlan(ctx, plan.ID)
}

func (s *Service) Confirm(ctx context.Context, planID int64, operator string) (*model.Plan, error) {
	plan, err := s.Store.GetPlan(ctx, planID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, errors.New("计划不存在")
		}
		return nil, err
	}
	if plan.Status != "pending_confirm" {
		return nil, fmt.Errorf("计划当前状态为 %s，只有待确认的计划可以执行", plan.Status)
	}
	for _, it := range plan.Items {
		if it.ActionOrDefault() == planner.ActionAdd {
			msg := "该计划包含旧版预创建项，预创建已拆分至独立页面，请重新生成清理计划"
			_ = s.Store.SetPlanStatus(ctx, plan.ID, "expired", msg)
			s.Store.AddAudit(ctx, operator, "execute_plan_rejected", plan.PlanNo, "legacy add item present")
			return nil, errors.New(msg)
		}
	}

	lockName := "cluster_ddl"
	owner := fmt.Sprintf("%s@%s:%d", operator, plan.PlanNo, time.Now().UnixNano())
	ok, err := s.Store.AcquireLock(ctx, lockName, owner, 120*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("已有清理任务正在执行，请稍后再试")
	}
	defer s.Store.ReleaseLock(context.Background(), lockName, owner)

	now := time.Now().In(s.Loc)
	fresh := make([]model.Item, len(plan.Items))
	for i, it := range plan.Items {
		cfg, err := s.Store.GetConfigByTable(ctx, it.TableSchema, it.TableName)
		if err != nil {
			msg := fmt.Sprintf("配置已删除或不存在: %s.%s", it.TableSchema, it.TableName)
			_ = s.Store.SetPlanStatus(ctx, plan.ID, "failed", msg)
			return nil, errors.New(msg)
		}
		meta, err := tidbmeta.Load(ctx, s.DB, it.TableSchema, it.TableName)
		fresh[i] = replanForConfirm(it, *cfg, meta, err, now, s.Loc)
	}

	items, expired := reconcile(plan.Items, fresh, plan.SnapshotHash)
	if expired {
		_ = s.Store.SetPlanStatus(ctx, plan.ID, "expired", "分区元数据已变化（可能被其他操作修改），请重新生成清理计划")
		s.Store.AddAudit(ctx, operator, "execute_plan_rejected", plan.PlanNo, "partition metadata changed since preview")
		return nil, errors.New("分区元数据已变化，请重新生成清理计划")
	}

	if err := s.Store.SetPlanExecuting(ctx, plan.ID, operator); err != nil {
		return nil, err
	}
	skippedAtConfirm := 0
	for i := range items {
		if items[i].Status == "skipped" && plan.Items[i].Status == "pending" {
			skippedAtConfirm++
			s.Log.Warn("plan item skipped at confirm", "plan_no", plan.PlanNo, "action", items[i].Action,
				"schema", items[i].TableSchema, "table", items[i].TableName, "reason", items[i].Note)
			_ = s.Store.UpdateItemSkipped(ctx, items[i].ID, items[i].Note)
		}
	}

	successCount, failCount, execCount := 0, 0, 0
	var errMsgs []string
	for i := range items {
		it := &items[i]
		if it.Status != "pending" {
			continue
		}
		execCount++
		start := time.Now()
		execCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, execErr := s.DB.ExecContext(execCtx, it.SQLText)
		cancel()
		dur := time.Since(start).Milliseconds()
		status := "success"
		errMsg := ""
		if execErr != nil {
			status = "failed"
			errMsg = execErr.Error()
			failCount++
			errMsgs = append(errMsgs, fmt.Sprintf("%s.%s: %s", it.TableSchema, it.TableName, errMsg))
		} else {
			successCount++
		}
		s.Log.Info("partition ddl",
			"plan_no", plan.PlanNo, "action", it.ActionOrDefault(), "trigger", plan.TriggerType, "schema", it.TableSchema, "table", it.TableName,
			"sql", it.SQLText, "status", status, "duration_ms", dur, "error", errMsg)
		if err := s.Store.UpdateItemResult(ctx, it.ID, status, errMsg, dur); err != nil {
			s.Log.Error("update item result failed", "item_id", it.ID, "error", err)
		}
		if err := s.Store.AddExecutionLog(ctx, &model.ExecutionLog{
			PlanID: plan.ID, ItemID: it.ID, TriggerType: plan.TriggerType,
			TableSchema: it.TableSchema, TableName: it.TableName, SQLText: it.SQLText,
			Status: status, AffectedPartitions: it.PartitionCount, Error: errMsg, DurationMs: dur,
		}); err != nil {
			s.Log.Error("write execution log failed", "plan_id", plan.ID, "error", err)
		}
	}
	if execCount == 0 {
		if skippedAtConfirm > 0 {
			msg := "预建条件在预览后发生变化，计划中已无可执行的 SQL，请重新生成计划"
			_ = s.Store.SetPlanStatus(ctx, plan.ID, "expired", msg)
			return nil, errors.New(msg)
		}
		_ = s.Store.SetPlanStatus(ctx, plan.ID, "pending_confirm", "")
		return nil, errors.New("计划中没有可执行的 SQL")
	}
	finalStatus := "success"
	if failCount > 0 {
		if successCount > 0 {
			finalStatus = "partial"
		} else {
			finalStatus = "failed"
		}
	}
	if err := s.Store.SetPlanFinished(ctx, plan.ID, finalStatus, strings.Join(errMsgs, "; ")); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "execute_plan", plan.PlanNo,
		fmt.Sprintf("tables=%d success=%d failed=%d status=%s", execCount, successCount, failCount, finalStatus))
	return s.Store.GetPlan(ctx, plan.ID)
}

// reorganizeSupport caches SELECT VERSION() once so previews/confirms do not query it per table.
// Errors are not cached, and callers must fail closed (skip REORGANIZE) when the version is unknown.
func (s *Service) reorganizeSupport(ctx context.Context) (bool, string, error) {
	s.versionMu.Lock()
	defer s.versionMu.Unlock()
	if s.versionLoaded {
		return s.reorganizeSupported, s.serverVersion, nil
	}
	ok, ver, err := tidbmeta.ReorganizeSupported(ctx, s.DB)
	if err != nil {
		return false, "", err
	}
	s.versionLoaded = true
	s.reorganizeSupported = ok
	s.serverVersion = ver
	return ok, ver, nil
}

// replanForConfirm re-evaluates one stored drop item against current metadata.
func replanForConfirm(stored model.Item, cfg model.Config, meta *tidbmeta.TableMeta, metaErr error, now time.Time, loc *time.Location) model.Item {
	var it model.Item
	if metaErr != nil {
		it = model.Item{
			Action: planner.ActionDrop, TableSchema: stored.TableSchema, TableName: stored.TableName, RetentionDays: stored.RetentionDays,
			Partitions: []model.PartitionBound{}, Status: "skipped",
			Note: "读取元数据失败: " + metaErr.Error(),
		}
	} else {
		it = planner.PlanTable(cfg, meta, now, loc)
		it.Action = planner.ActionDrop
	}
	it.ID = stored.ID
	it.PlanID = stored.PlanID
	return it
}

// reconcile compares re-planned drop items with the stored plan snapshot.
// Any metadata change expires the whole plan.
func reconcile(stored, fresh []model.Item, snapshot string) (items []model.Item, expired bool) {
	items = make([]model.Item, len(fresh))
	copy(items, fresh)
	return items, planner.SnapshotHash(fresh) != snapshot
}

func (s *Service) Cancel(ctx context.Context, planID int64, operator string) (*model.Plan, error) {
	plan, err := s.Store.GetPlan(ctx, planID)
	if err != nil {
		return nil, err
	}
	if plan.Status != "pending_confirm" {
		return nil, fmt.Errorf("计划当前状态为 %s，只有待确认的计划可以取消", plan.Status)
	}
	if err := s.Store.CancelPlan(ctx, planID, operator); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "cancel_plan", plan.PlanNo, "")
	return s.Store.GetPlan(ctx, planID)
}

func (s *Service) RunScheduled(ctx context.Context, mode string) (*model.Plan, error) {
	plan, err := s.Preview(ctx, "system", "schedule", mode, nil)
	if err != nil {
		s.Log.Error("scheduled preview failed", "mode", mode, "error", err)
		return nil, err
	}
	if mode == "auto" {
		return s.Confirm(ctx, plan.ID, "system")
	}
	s.Log.Info("scheduled plan generated", "plan_no", plan.PlanNo, "mode", mode)
	return plan, nil
}

func (s *Service) ValidateTable(ctx context.Context, schema, table string) (*tidbmeta.TableMeta, error) {
	meta, err := tidbmeta.Load(ctx, s.DB, schema, table)
	if err != nil {
		return nil, err
	}
	if !meta.Exists {
		return nil, fmt.Errorf("表 %s.%s 不存在", schema, table)
	}
	if !meta.Partitioned {
		return nil, fmt.Errorf("表 %s.%s 不是分区表", schema, table)
	}
	method := strings.ToUpper(meta.Method)
	if method != "RANGE" && method != "RANGE COLUMNS" {
		return nil, fmt.Errorf("表 %s.%s 分区类型为 %s，当前仅支持 RANGE / RANGE COLUMNS", schema, table, meta.Method)
	}
	return meta, nil
}
