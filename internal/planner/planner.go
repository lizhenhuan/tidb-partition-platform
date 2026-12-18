package planner

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/tidbmeta"
)

const DisplayLayout = "2006-01-02 15:04:05"

var validKinds = map[string]bool{
	"auto":          true,
	"datetime":      true,
	"epoch_seconds": true,
	"epoch_millis":  true,
	"yyyymmdd":      true,
	"to_days":       true,
}

// PlanTable evaluates one configured table and produces a plan item.
// Item.Status is one of: pending (executable), noop (nothing expired), skipped (invalid/unsupported).
func PlanTable(cfg model.Config, meta *tidbmeta.TableMeta, now time.Time, loc *time.Location) model.Item {
	item := model.Item{
		TableSchema:   cfg.TableSchema,
		TableName:     cfg.TableName,
		RetentionDays: cfg.RetentionDays,
		Partitions:    []model.PartitionBound{},
		Status:        "skipped",
	}
	skip := func(reason string) model.Item {
		item.Note = reason
		return item
	}

	if !meta.Exists {
		return skip("表不存在")
	}
	if !meta.Partitioned || len(meta.Partitions) == 0 {
		return skip("表未分区")
	}
	method := strings.ToUpper(strings.TrimSpace(meta.Method))
	if method != "RANGE" && method != "RANGE COLUMNS" {
		return skip(fmt.Sprintf("不支持的分区类型 %s（仅支持 RANGE / RANGE COLUMNS）", meta.Method))
	}
	parts := make([]tidbmeta.PartitionMeta, len(meta.Partitions))
	copy(parts, meta.Partitions)
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Ordinal < parts[j].Ordinal })
	for _, p := range parts {
		if strings.ToUpper(strings.TrimSpace(p.Method)) != method {
			return skip("同一张表存在多种分区类型，跳过")
		}
	}

	expr := normalizeExpr(meta.Expression)
	kind := strings.ToLower(strings.TrimSpace(cfg.TimeKind))
	if kind == "" {
		kind = "auto"
	}
	if !validKinds[kind] {
		return skip(fmt.Sprintf("无效的 time_kind: %s", cfg.TimeKind))
	}
	if kind == "auto" {
		inferred, err := inferKind(expr, meta)
		if err != nil {
			return skip(err.Error())
		}
		kind = inferred
	}
	item.Note = ""

	cutoff := now.In(loc).AddDate(0, 0, -cfg.RetentionDays)
	item.CutoffTime = cutoff.Format(DisplayLayout)

	type bound struct {
		part       tidbmeta.PartitionMeta
		lowerLabel string
		upperLabel string
		upper      time.Time
		hasUpper   bool
		isMax      bool
	}
	bounds := make([]bound, 0, len(parts))
	var prevUpper *time.Time
	prevLabel := "MINVALUE"
	for _, p := range parts {
		t, isMax, label, err := parseBound(p.Description, kind, loc)
		if err != nil {
			return skip(fmt.Sprintf("解析分区 %s 边界失败: %v", p.Name, err))
		}
		if !isMax && prevUpper != nil && t.Before(*prevUpper) {
			return skip(fmt.Sprintf("分区 %s 边界非单调，存在异常，跳过执行", p.Name))
		}
		b := bound{part: p, lowerLabel: prevLabel, upperLabel: label, upper: t, hasUpper: !isMax, isMax: isMax}
		if !isMax {
			tt := t
			prevUpper = &tt
			prevLabel = label
		}
		bounds = append(bounds, b)
	}

	expiredCount := 0
	for expiredCount < len(bounds) {
		b := bounds[expiredCount]
		if b.isMax || !b.hasUpper {
			break
		}
		if !b.upper.After(cutoff) {
			expiredCount++
		} else {
			break
		}
	}
	if expiredCount == 0 {
		item.Status = "noop"
		item.Note = "无过期分区"
		return item
	}

	notes := []string{}
	if expiredCount == len(bounds) {
		expiredCount--
		notes = append(notes, "全部分区均已过期，按至少保留 1 个分区的规则保留最新分区")
		if expiredCount == 0 {
			item.Status = "noop"
			item.Note = strings.Join(notes, "；")
			return item
		}
	}
	maxDrop := cfg.MaxDropPerRun
	if maxDrop <= 0 {
		maxDrop = 100
	}
	if expiredCount > maxDrop {
		expiredCount = maxDrop
		notes = append(notes, fmt.Sprintf("过期分区数超过单次上限 %d，本次仅处理最早的 %d 个分区", maxDrop, maxDrop))
	}

	names := make([]string, 0, expiredCount)
	for _, b := range bounds[:expiredCount] {
		item.Partitions = append(item.Partitions, model.PartitionBound{
			Name:    b.part.Name,
			Lower:   b.lowerLabel,
			Upper:   b.upperLabel,
			EstRows: b.part.Rows,
		})
		names = append(names, b.part.Name)
	}
	item.PartitionCount = len(names)
	item.SQLText = BuildDropSQL(cfg.TableSchema, cfg.TableName, names)
	item.Status = "pending"
	item.Note = strings.Join(notes, "；")
	return item
}

func normalizeExpr(expr string) string {
	s := strings.TrimSpace(expr)
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, " ", "")
	return strings.ToLower(s)
}

func inferKind(expr string, meta *tidbmeta.TableMeta) (string, error) {
	if strings.Contains(expr, "to_days(") {
		return "to_days", nil
	}
	if strings.Contains(expr, "unix_timestamp(") {
		return "epoch_seconds", nil
	}
	if strings.ContainsAny(expr, "()") {
		return "", fmt.Errorf("无法自动识别分区表达式 %s 的时间语义，请在配置中指定 time_kind", meta.Expression)
	}
	col, ok := meta.Columns[expr]
	if !ok {
		return "", fmt.Errorf("无法识别分区列 %s", meta.Expression)
	}
	switch col.DataType {
	case "date", "datetime", "timestamp":
		return "datetime", nil
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
		for _, p := range meta.Partitions {
			raw := strings.Trim(strings.TrimSpace(p.Description), "'\"")
			if strings.EqualFold(raw, "MAXVALUE") {
				continue
			}
			if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
				return "", fmt.Errorf("无法自动识别整型分区边界 %s，请指定 time_kind", p.Description)
			}
			switch {
			case len(raw) == 13:
				return "epoch_millis", nil
			case len(raw) == 10:
				return "epoch_seconds", nil
			case len(raw) == 8:
				return "yyyymmdd", nil
			default:
				return "", fmt.Errorf("无法自动识别整型分区边界 %s 的时间语义，请在配置中指定 time_kind", raw)
			}
		}
		return "", fmt.Errorf("分区列 %s 为整型但无有效边界，无法识别时间语义", col.Name)
	default:
		return "", fmt.Errorf("分区列 %s 类型 %s 不是时间类型", col.Name, col.DataType)
	}
}

func parseBound(desc, kind string, loc *time.Location) (time.Time, bool, string, error) {
	raw := strings.TrimSpace(desc)
	if strings.EqualFold(raw, "MAXVALUE") {
		return time.Time{}, true, "MAXVALUE", nil
	}
	v := strings.Trim(strings.TrimSpace(raw), "'\"")
	switch kind {
	case "datetime":
		for _, layout := range []string{DisplayLayout, "2006-01-02", "2006-01-02T15:04:05", time.RFC3339} {
			if t, err := time.ParseInLocation(layout, v, loc); err == nil {
				return t.In(loc), false, t.In(loc).Format(DisplayLayout), nil
			}
		}
		return time.Time{}, false, "", fmt.Errorf("无法解析时间边界 %q", raw)
	case "yyyymmdd":
		if t, err := time.ParseInLocation("20060102", v, loc); err == nil {
			return t, false, t.Format(DisplayLayout), nil
		}
		return time.Time{}, false, "", fmt.Errorf("无法解析 YYYYMMDD 边界 %q", raw)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, false, "", fmt.Errorf("无法解析整数边界 %q", raw)
	}
	var t time.Time
	switch kind {
	case "epoch_seconds":
		t = time.Unix(n, 0).In(loc)
	case "epoch_millis":
		t = time.UnixMilli(n).In(loc)
	case "to_days":
		base := time.Date(1, 1, 1, 0, 0, 0, 0, loc)
		t = base.AddDate(0, 0, int(n)-366)
	default:
		return time.Time{}, false, "", fmt.Errorf("不支持的 time_kind %q", kind)
	}
	return t, false, t.Format(DisplayLayout), nil
}

func QuoteIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

func BuildDropSQL(schema, table string, partitions []string) string {
	quoted := make([]string, len(partitions))
	for i, p := range partitions {
		quoted[i] = QuoteIdent(p)
	}
	return fmt.Sprintf("ALTER TABLE %s.%s DROP PARTITION %s;", QuoteIdent(schema), QuoteIdent(table), strings.Join(quoted, ", "))
}

// SnapshotHash hashes the executable plan content to detect metadata changes between preview and confirm.
func SnapshotHash(items []model.Item) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		if it.Status != "pending" || len(it.Partitions) == 0 {
			continue
		}
		names := make([]string, 0, len(it.Partitions))
		for _, p := range it.Partitions {
			names = append(names, p.Name)
		}
		key := it.TableSchema + "." + it.TableName + ":" + strings.Join(names, ",")
		if it.Action == ActionAdd {
			// 预建项额外纳入 SQL（含边界值），保证确认时边界未变化；drop 项保持原格式以兼容已有计划
			key = "add:" + key + ":" + it.SQLText
		}
		parts = append(parts, key)
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}
