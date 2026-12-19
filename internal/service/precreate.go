package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/planner"
	"partition-platform/internal/tidbmeta"
)

type PrecreateTableInfo struct {
	Table               string `json:"table"`
	PartitionMethod     string `json:"partition_method"`
	PartitionExpression string `json:"partition_expression"`
	TimeKind            string `json:"time_kind"`
	Interval            string `json:"interval"`
	IsTime              bool   `json:"is_time"`
	Rule                string `json:"rule"`
}

var ErrInvalidPrecreateSchema = errors.New("无效或不允许预创建的 schema")

type PrecreateSchema struct {
	Schema     string               `json:"schema"`
	TableCount int                  `json:"table_count"`
	Tables     []PrecreateTableInfo `json:"tables,omitempty"`
}

// ListPrecreateSchemas returns selectable schemas with only their RANGE partitioned
// table counts, avoiding per-table metadata loading during first paint.
func (s *Service) ListPrecreateSchemas(ctx context.Context) ([]PrecreateSchema, error) {
	schemas, err := tidbmeta.ListUserSchemas(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	tables, err := tidbmeta.ListRangePartitionedTables(ctx, s.DB, schemas)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(schemas))
	for _, t := range tables {
		counts[t.Schema]++
	}
	out := make([]PrecreateSchema, 0, len(schemas))
	for _, sc := range schemas {
		out = append(out, PrecreateSchema{Schema: sc, TableCount: counts[sc]})
	}
	return out, nil
}

// ListPrecreateSchemaTables lazily loads table-level partition classification for a
// single schema, used when the user expands that schema.
func (s *Service) ListPrecreateSchemaTables(ctx context.Context, schema string) ([]PrecreateTableInfo, error) {
	schema = strings.TrimSpace(schema)
	allowed, err := tidbmeta.ListUserSchemas(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	ok := false
	for _, sc := range allowed {
		if sc == schema {
			ok = true
			break
		}
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrInvalidPrecreateSchema, schema)
	}
	metas, err := tidbmeta.LoadRangeTables(ctx, s.DB, schema)
	if err != nil {
		return nil, err
	}
	out := make([]PrecreateTableInfo, 0, len(metas))
	for _, meta := range metas {
		info := PrecreateTableInfo{Table: meta.Table}
		info.PartitionMethod = strings.ToUpper(strings.TrimSpace(meta.Method))
		info.PartitionExpression = strings.TrimSpace(meta.Expression)
		rule := planner.ClassifyPrecreateTable(meta, s.Loc)
		info.TimeKind = rule.TimeKind
		info.Interval = rule.Interval
		info.IsTime = rule.IsTime
		info.Rule = rule.Label
		out = append(out, info)
	}
	return out, nil
}

func (s *Service) validatePrecreateSchemas(ctx context.Context, schemas []string) ([]string, error) {
	if len(schemas) == 0 {
		return nil, errors.New("请至少选择一个数据库 schema")
	}
	allowed, err := tidbmeta.ListUserSchemas(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	allowedSet := map[string]bool{}
	for _, sc := range allowed {
		allowedSet[sc] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(schemas))
	for _, raw := range schemas {
		sc := strings.TrimSpace(raw)
		if sc == "" {
			continue
		}
		if !allowedSet[sc] {
			return nil, fmt.Errorf("%w: %s", ErrInvalidPrecreateSchema, sc)
		}
		if seen[sc] {
			continue
		}
		seen[sc] = true
		out = append(out, sc)
	}
	if len(out) == 0 {
		return nil, errors.New("请至少选择一个数据库 schema")
	}
	sort.Strings(out)
	return out, nil
}

func (s *Service) loadPrecreateMeta(ctx context.Context, schema, table string) (*tidbmeta.TableMeta, error) {
	meta, err := tidbmeta.Load(ctx, s.DB, schema, table)
	if err != nil || !meta.Exists {
		return meta, err
	}
	if err := tidbmeta.CheckMaxValue(ctx, s.DB, meta); err != nil {
		meta.MaxValueChecked = false
		meta.MaxValueErr = err.Error()
		s.Log.Warn("check maxvalue partition failed", "schema", schema, "table", table, "error", err)
	}
	if ok, ver, err := s.reorganizeSupport(ctx); err != nil {
		meta.ReorganizeErr = err.Error()
		s.Log.Warn("check tidb version failed", "error", err)
	} else if !ok {
		meta.ReorganizeUnsupported = true
		meta.ServerVersion = ver
	}
	return meta, nil
}

func (s *Service) buildPrecreateItems(ctx context.Context, schemas []string, targetDate time.Time) ([]model.PrecreateItem, error) {
	tables, err := tidbmeta.ListRangePartitionedTables(ctx, s.DB, schemas)
	if err != nil {
		return nil, err
	}
	items := make([]model.PrecreateItem, 0, len(tables))
	for _, t := range tables {
		meta, err := s.loadPrecreateMeta(ctx, t.Schema, t.Table)
		var it model.PrecreateItem
		if err != nil {
			it = model.PrecreateItem{
				TableSchema: t.Schema, TableName: t.Table, TargetDate: targetDate.Format(planner.TargetDateLayout),
				Partitions: []model.PrecreatePartitionBound{}, Status: "skipped",
				Note: "预创建分区：读取元数据失败: " + err.Error(),
			}
		} else {
			req := planner.PrecreateRequest{TableSchema: t.Schema, TableName: t.Table, TargetDate: targetDate}
			it = planner.PlanPrecreateTable(meta, req, s.Loc)
		}
		if it.Partitions == nil {
			it.Partitions = []model.PrecreatePartitionBound{}
		}
		items = append(items, it)
	}
	return items, nil
}

// PreviewPrecreate discovers all RANGE/RANGE COLUMNS time-partitioned tables under
// the selected schemas, plans missing partitions up to targetDate, and stores a
// pending_confirm plan for manual review.
func (s *Service) PreviewPrecreate(ctx context.Context, operator string, schemas []string, targetDateStr string) (*model.PrecreatePlan, error) {
	selected, err := s.validatePrecreateSchemas(ctx, schemas)
	if err != nil {
		return nil, err
	}
	targetDateStr = strings.TrimSpace(targetDateStr)
	targetDate, err := time.ParseInLocation(planner.TargetDateLayout, targetDateStr, s.Loc)
	if err != nil {
		return nil, errors.New("目标日期格式应为 YYYY-MM-DD")
	}
	now := time.Now().In(s.Loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.Loc)
	if !targetDate.After(today) {
		return nil, errors.New("目标日期必须晚于今天")
	}

	items, err := s.buildPrecreateItems(ctx, selected, targetDate)
	if err != nil {
		return nil, err
	}
	status := "noop"
	pending, noop, skipped := 0, 0, 0
	for _, it := range items {
		switch it.Status {
		case "pending":
			pending++
		case "noop":
			noop++
		default:
			skipped++
		}
	}
	if pending > 0 {
		status = "pending_confirm"
	}
	plan := &model.PrecreatePlan{
		PlanNo:          "PCP" + now.Format("20060102150405") + "-" + randomSuffix(2),
		TriggerType:     "manual",
		Status:          status,
		TargetDate:      targetDate.Format(planner.TargetDateLayout),
		SelectedSchemas: selected,
		SnapshotHash:    planner.PrecreateSnapshotHash(items),
		Operator:        operator,
		Items:           items,
	}
	if err := s.Store.CreatePrecreatePlan(ctx, plan); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "precreate_create_plan", plan.PlanNo,
		fmt.Sprintf("schemas=%s target_date=%s tables=%d pending=%d noop=%d skipped=%d",
			strings.Join(selected, ","), plan.TargetDate, len(items), pending, noop, skipped))
	s.Log.Info("precreate plan created", "plan_no", plan.PlanNo, "schemas", selected, "target_date", plan.TargetDate,
		"tables", len(items), "pending", pending, "noop", noop, "skipped", skipped, "operator", operator)
	return s.Store.GetPrecreatePlan(ctx, plan.ID)
}

func requireSecondReview() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("PRECREATE_REQUIRE_SECOND_REVIEW")))
	return v == "1" || v == "true" || v == "yes"
}

// ConfirmPrecreate re-reads metadata with the plan's frozen target date, verifies the
// snapshot is unchanged, then executes pending ADD/REORGANIZE DDL one table at a time.
func (s *Service) ConfirmPrecreate(ctx context.Context, planID int64, operator string) (*model.PrecreatePlan, error) {
	plan, err := s.Store.GetPrecreatePlan(ctx, planID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("预创建计划不存在")
		}
		return nil, err
	}
	if plan.Status != "pending_confirm" {
		return nil, fmt.Errorf("计划当前状态为 %s，只有待确认的预创建计划可以执行", plan.Status)
	}
	if requireSecondReview() && operator == plan.Operator {
		msg := "已开启预创建双人复核，确认人不能与计划生成人相同"
		s.Store.AddAudit(ctx, operator, "precreate_execute_rejected", plan.PlanNo, "second review required")
		return nil, errors.New(msg)
	}

	lockName := "cluster_ddl"
	owner := fmt.Sprintf("%s@%s:%d", operator, plan.PlanNo, time.Now().UnixNano())
	ok, err := s.Store.AcquireLock(ctx, lockName, owner, 120*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("已有清理或预创建任务正在执行，请稍后再试")
	}
	defer s.Store.ReleaseLock(context.Background(), lockName, owner)

	targetDate, err := time.ParseInLocation(planner.TargetDateLayout, plan.TargetDate, s.Loc)
	if err != nil {
		return nil, errors.New("计划中的目标日期格式异常")
	}
	freshItems, err := s.buildPrecreateItems(ctx, plan.SelectedSchemas, targetDate)
	if err != nil {
		return nil, err
	}
	freshHash := planner.PrecreateSnapshotHash(freshItems)
	if freshHash != plan.SnapshotHash || len(freshItems) != len(plan.Items) {
		msg := "分区元数据已变化，请重新生成预创建计划"
		_ = s.Store.SetPrecreatePlanStatus(ctx, plan.ID, "expired", msg)
		s.Store.AddAudit(ctx, operator, "precreate_execute_rejected", plan.PlanNo, "metadata changed since preview")
		return nil, errors.New(msg)
	}

	if err := s.Store.SetPrecreatePlanExecuting(ctx, plan.ID, operator); err != nil {
		return nil, err
	}
	if requireSecondReview() {
		s.Store.AddAudit(ctx, operator, "precreate_confirm_approved", plan.PlanNo, "confirmed_by="+operator)
	}

	successCount, failCount, execCount := 0, 0, 0
	var errMsgs []string
	for i := range plan.Items {
		it := &plan.Items[i]
		if it.Status != "pending" {
			continue
		}
		execCount++
		start := time.Now()
		execCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, execErr := s.DB.ExecContext(execCtx, it.SQLText)
		cancel()
		dur := time.Since(start).Milliseconds()
		status, errMsg := "success", ""
		if execErr != nil {
			status = "failed"
			errMsg = execErr.Error()
			failCount++
			errMsgs = append(errMsgs, fmt.Sprintf("%s.%s: %s", it.TableSchema, it.TableName, errMsg))
		} else {
			successCount++
		}
		s.Log.Info("precreate partition ddl",
			"plan_no", plan.PlanNo, "action", "precreate", "schema", it.TableSchema, "table", it.TableName,
			"sql", it.SQLText, "status", status, "duration_ms", dur, "error", errMsg)
		if err := s.Store.UpdatePrecreateItemResult(ctx, it.ID, status, errMsg, dur); err != nil {
			s.Log.Error("update precreate item result failed", "item_id", it.ID, "error", err)
		}
		if err := s.Store.AddExecutionLog(ctx, &model.ExecutionLog{
			PlanType: "precreate", PlanID: plan.ID, ItemID: it.ID, TriggerType: plan.TriggerType,
			TableSchema: it.TableSchema, TableName: it.TableName, SQLText: it.SQLText,
			Status: status, AffectedPartitions: it.PartitionCount, Error: errMsg, DurationMs: dur,
		}); err != nil {
			s.Log.Error("write precreate execution log failed", "plan_id", plan.ID, "error", err)
		}
	}
	if execCount == 0 {
		msg := "计划中没有可执行的预创建项，请重新生成计划"
		_ = s.Store.SetPrecreatePlanStatus(ctx, plan.ID, "expired", msg)
		return nil, errors.New(msg)
	}
	finalStatus := "success"
	if failCount > 0 {
		if successCount > 0 {
			finalStatus = "partial"
		} else {
			finalStatus = "failed"
		}
	}
	if err := s.Store.SetPrecreatePlanFinished(ctx, plan.ID, finalStatus, strings.Join(errMsgs, "; ")); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "precreate_execute_plan", plan.PlanNo,
		fmt.Sprintf("tables=%d success=%d failed=%d status=%s", execCount, successCount, failCount, finalStatus))
	return s.Store.GetPrecreatePlan(ctx, plan.ID)
}

func (s *Service) CancelPrecreate(ctx context.Context, planID int64, operator string) (*model.PrecreatePlan, error) {
	plan, err := s.Store.GetPrecreatePlan(ctx, planID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("预创建计划不存在")
		}
		return nil, err
	}
	if plan.Status != "pending_confirm" {
		return nil, fmt.Errorf("计划当前状态为 %s，只有待确认的预创建计划可以取消", plan.Status)
	}
	if err := s.Store.CancelPrecreatePlan(ctx, planID); err != nil {
		return nil, err
	}
	s.Store.AddAudit(ctx, operator, "precreate_cancel_plan", plan.PlanNo, "")
	return s.Store.GetPrecreatePlan(ctx, planID)
}
