package planner

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/tidbmeta"
)

const (
	ActionDrop = "drop"
	ActionAdd  = "add"

	// MaxPrecreatePerRun caps how many partitions a single plan item may create,
	// protecting against huge DDLs when a table's last boundary is far in the past.
	MaxPrecreatePerRun = 400
)

var validIntervals = map[string]bool{"auto": true, "day": true, "week": true, "month": true}

// ValidInterval reports whether v is an accepted precreate_interval value ("" means disabled).
func ValidInterval(v string) bool { return v == "" || validIntervals[v] }

// PrecreateEnabled reports whether the config asks for future partitions to be pre-created.
func PrecreateEnabled(cfg model.Config) bool {
	return cfg.PrecreateInterval != "" && cfg.PrecreateAhead > 0
}

// PlanItem dispatches to the drop or add planner according to action.
func PlanItem(action string, cfg model.Config, meta *tidbmeta.TableMeta, now time.Time, loc *time.Location) model.Item {
	if action == ActionAdd {
		return PlanPrecreate(cfg, meta, now, loc)
	}
	it := PlanTable(cfg, meta, now, loc)
	it.Action = ActionDrop
	return it
}

type rangeBound struct {
	part  tidbmeta.PartitionMeta
	raw   string // boundary literal without quotes
	upper time.Time
	isMax bool
}

// PlanPrecreate makes sure the table has partitions covering at least
// now + PrecreateAhead intervals. New boundaries continue from the last
// non-MAXVALUE boundary with the configured (or inferred) interval.
//   - no MAXVALUE partition: ALTER TABLE ... ADD PARTITION (...)
//   - empty MAXVALUE partition: ALTER TABLE ... REORGANIZE PARTITION pmax INTO (..., pmax)
//   - MAXVALUE partition holding rows: skipped, must be handled manually (would rewrite data)
func PlanPrecreate(cfg model.Config, meta *tidbmeta.TableMeta, now time.Time, loc *time.Location) model.Item {
	return PlanPrecreateUntil(cfg, meta, now, loc)
}

// PlanPrecreateUntil plans partitions so that they cover base + PrecreateAhead intervals.
// The base time is persisted in item.CutoffTime at preview (truncated to seconds so it
// round-trips through the DATETIME column); Confirm reuses it, so crossing midnight or a
// month boundary between preview and confirm does not change the plan.
func PlanPrecreateUntil(cfg model.Config, meta *tidbmeta.TableMeta, base time.Time, loc *time.Location) model.Item {
	item := model.Item{
		Action:        ActionAdd,
		TableSchema:   cfg.TableSchema,
		TableName:     cfg.TableName,
		RetentionDays: cfg.RetentionDays,
		Partitions:    []model.PartitionBound{},
		Status:        "skipped",
	}
	base = base.In(loc).Truncate(time.Second)
	item.CutoffTime = base.Format(DisplayLayout)
	skip := func(format string, a ...any) model.Item {
		item.Note = "预建分区：" + fmt.Sprintf(format, a...)
		item.Partitions = []model.PartitionBound{}
		item.PartitionCount = 0
		item.SQLText = ""
		return item
	}
	if !PrecreateEnabled(cfg) {
		return skip("未开启")
	}
	if !meta.Exists {
		return skip("表不存在")
	}
	if !meta.Partitioned || len(meta.Partitions) == 0 {
		return skip("表未分区")
	}
	method := strings.ToUpper(strings.TrimSpace(meta.Method))
	if method != "RANGE" && method != "RANGE COLUMNS" {
		return skip("不支持的分区类型 %s（仅支持 RANGE / RANGE COLUMNS）", meta.Method)
	}
	parts := make([]tidbmeta.PartitionMeta, len(meta.Partitions))
	copy(parts, meta.Partitions)
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Ordinal < parts[j].Ordinal })

	kind := strings.ToLower(strings.TrimSpace(cfg.TimeKind))
	if kind == "" {
		kind = "auto"
	}
	if !validKinds[kind] {
		return skip("无效的 time_kind: %s", cfg.TimeKind)
	}
	if kind == "auto" {
		k, err := inferKind(normalizeExpr(meta.Expression), meta)
		if err != nil {
			return skip("%v", err)
		}
		kind = k
	}

	var bounds []rangeBound
	var maxPart *tidbmeta.PartitionMeta
	quoted := false
	for i, p := range parts {
		if strings.ToUpper(strings.TrimSpace(p.Method)) != method {
			return skip("同一张表存在多种分区类型")
		}
		t, isMax, _, err := parseBound(p.Description, kind, loc)
		if err != nil {
			return skip("解析分区 %s 边界失败: %v", p.Name, err)
		}
		if isMax {
			if i != len(parts)-1 {
				return skip("MAXVALUE 分区 %s 不是最后一个分区", p.Name)
			}
			mp := p
			maxPart = &mp
			continue
		}
		if n := len(bounds); n > 0 && !t.After(bounds[n-1].upper) {
			return skip("分区 %s 边界非单调", p.Name)
		}
		d := strings.TrimSpace(p.Description)
		quoted = strings.HasPrefix(d, "'") || strings.HasPrefix(d, "\"")
		bounds = append(bounds, rangeBound{part: p, raw: strings.Trim(d, "'\""), upper: t})
	}
	if len(bounds) == 0 {
		return skip("没有可参照的分区边界")
	}

	interval := strings.ToLower(strings.TrimSpace(cfg.PrecreateInterval))
	if interval == "auto" {
		iv, err := inferInterval(bounds)
		if err != nil {
			return skip("%v", err)
		}
		interval = iv
	}
	if interval != "day" && interval != "week" && interval != "month" {
		return skip("无效的预建粒度 %s", cfg.PrecreateInterval)
	}

	last := bounds[len(bounds)-1]
	horizon := stepN(base, interval, cfg.PrecreateAhead)
	if last.upper.After(horizon) {
		item.Status = "noop"
		item.Note = fmt.Sprintf("预建分区：已覆盖至 %s，无需新增", last.upper.Format(DisplayLayout))
		return item
	}

	namer := newPartitionNamer(bounds, interval)
	existing := map[string]bool{}
	for _, p := range parts {
		existing[strings.ToLower(p.Name)] = true
	}

	notes := []string{}
	var defs []string
	lower := last.upper
	lowerLabel := last.upper.Format(DisplayLayout)
	for k := 1; ; k++ {
		upper := stepN(last.upper, interval, k)
		lit, err := formatBound(upper, kind, last.raw, quoted)
		if err != nil {
			return skip("%v", err)
		}
		name := namer.name(lower, upper)
		if existing[strings.ToLower(name)] {
			return skip("生成的分区名 %s 与已有分区重名，请人工处理", name)
		}
		existing[strings.ToLower(name)] = true
		defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN (%s)", QuoteIdent(name), lit))
		upperLabel := upper.Format(DisplayLayout)
		item.Partitions = append(item.Partitions, model.PartitionBound{Name: name, Lower: lowerLabel, Upper: upperLabel})
		lower, lowerLabel = upper, upperLabel
		if upper.After(horizon) {
			break
		}
		if len(defs) >= MaxPrecreatePerRun {
			notes = append(notes, fmt.Sprintf("待预建分区数超过单次上限 %d，本次仅创建前 %d 个，剩余分区将在后续计划中继续补齐（可多次生成计划或等待定时任务）", MaxPrecreatePerRun, MaxPrecreatePerRun))
			break
		}
	}

	table := QuoteIdent(cfg.TableSchema) + "." + QuoteIdent(cfg.TableName)
	if maxPart != nil {
		if !meta.MaxValueChecked {
			if meta.MaxValueErr != "" {
				return skip("检查 MAXVALUE 分区 %s 是否为空失败（%s），本次不预建；请确认平台账号对该表有 SELECT 权限", maxPart.Name, meta.MaxValueErr)
			}
			return skip("未能确认 MAXVALUE 分区 %s 是否为空", maxPart.Name)
		}
		if meta.MaxValueHasRows {
			return skip("MAXVALUE 分区 %s 中已有数据，拆分会重写数据，请评估后人工处理", maxPart.Name)
		}
		if meta.ReorganizeErr != "" {
			return skip("检查 TiDB 版本失败（%s），无法确认是否支持 REORGANIZE PARTITION 拆分 MAXVALUE 分区 %s，本次保守跳过", meta.ReorganizeErr, maxPart.Name)
		}
		if meta.ReorganizeUnsupported {
			return skip("当前 TiDB 版本（%s）低于 v7.0，不支持 REORGANIZE PARTITION 拆分 MAXVALUE 分区 %s，请人工处理或升级 TiDB", meta.ServerVersion, maxPart.Name)
		}
		maxLit := "MAXVALUE"
		if method == "RANGE COLUMNS" {
			maxLit = "(MAXVALUE)"
		}
		defs = append(defs, fmt.Sprintf("PARTITION %s VALUES LESS THAN %s", QuoteIdent(maxPart.Name), maxLit))
		item.SQLText = fmt.Sprintf("ALTER TABLE %s REORGANIZE PARTITION %s INTO (%s);", table, QuoteIdent(maxPart.Name), strings.Join(defs, ", "))
		notes = append(notes, fmt.Sprintf("通过 REORGANIZE 拆分空的 MAXVALUE 分区 %s（需 TiDB v7.0+）", maxPart.Name))
	} else {
		item.SQLText = fmt.Sprintf("ALTER TABLE %s ADD PARTITION (%s);", table, strings.Join(defs, ", "))
	}
	item.PartitionCount = len(item.Partitions)
	item.Status = "pending"
	notes = append([]string{fmt.Sprintf("预建分区：新增 %d 个，覆盖至 %s", item.PartitionCount, lowerLabel)}, notes...)
	item.Note = strings.Join(notes, "；")
	return item
}

func stepN(t time.Time, interval string, n int) time.Time {
	switch interval {
	case "day":
		return t.AddDate(0, 0, n)
	case "week":
		return t.AddDate(0, 0, 7*n)
	default:
		return t.AddDate(0, n, 0)
	}
}

func inferInterval(bounds []rangeBound) (string, error) {
	if len(bounds) < 2 {
		return "", fmt.Errorf("分区数不足 2 个，无法自动识别分区粒度，请指定预建粒度")
	}
	a, b := bounds[len(bounds)-2].upper, bounds[len(bounds)-1].upper
	switch {
	case a.AddDate(0, 0, 1).Equal(b):
		return "day", nil
	case a.AddDate(0, 0, 7).Equal(b):
		return "week", nil
	case a.AddDate(0, 1, 0).Equal(b):
		return "month", nil
	}
	return "", fmt.Errorf("无法从最后两个分区边界（%s、%s）识别分区粒度，请指定预建粒度", a.Format(DisplayLayout), b.Format(DisplayLayout))
}

// formatBound renders a boundary literal in the same style as the existing ones.
func formatBound(t time.Time, kind, sample string, quoted bool) (string, error) {
	var v string
	switch kind {
	case "datetime":
		if len(sample) == len("2006-01-02") {
			v = t.Format("2006-01-02")
		} else {
			v = t.Format(DisplayLayout)
		}
		return "'" + v + "'", nil
	case "epoch_seconds":
		v = strconv.FormatInt(t.Unix(), 10)
	case "epoch_millis":
		v = strconv.FormatInt(t.UnixMilli(), 10)
	case "yyyymmdd":
		v = t.Format("20060102")
	case "to_days":
		v = strconv.Itoa(toDays(t))
	default:
		return "", fmt.Errorf("不支持的 time_kind %q", kind)
	}
	if quoted {
		return "'" + v + "'", nil
	}
	return v, nil
}

// toDays mirrors MySQL/TiDB TO_DAYS(): TO_DAYS('0001-01-01') = 366.
func toDays(t time.Time) int {
	// 不能用 time.Duration 相减（约 292 年即溢出），按 Unix 天数换算：TO_DAYS('1970-01-01') = 719528。
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	return int(d.Unix()/86400) + 719528
}

var nameRe = regexp.MustCompile(`^(.*?)(\d{6}|\d{8})$`)

// partitionNamer reproduces the naming convention of the last existing partition,
// e.g. p20260501 for the range [2026-05-01, 2026-05-02) or p202605 for a month.
type partitionNamer struct {
	prefix  string
	layout  string
	byUpper bool
}

func newPartitionNamer(bounds []rangeBound, interval string) partitionNamer {
	def := partitionNamer{prefix: "p", layout: "20060102"}
	if interval == "month" {
		def.layout = "200601"
	}
	last := bounds[len(bounds)-1]
	m := nameRe.FindStringSubmatch(last.part.Name)
	if m == nil {
		return def
	}
	layout := "20060102"
	if len(m[2]) == 6 {
		layout = "200601"
	}
	if len(bounds) >= 2 && bounds[len(bounds)-2].upper.Format(layout) == m[2] {
		return partitionNamer{prefix: m[1], layout: layout}
	}
	if last.upper.Format(layout) == m[2] {
		return partitionNamer{prefix: m[1], layout: layout, byUpper: true}
	}
	if len(bounds) == 1 {
		// Only one bounded partition: lower bound is unknown, assume name by lower bound.
		return partitionNamer{prefix: m[1], layout: layout}
	}
	return def
}

func (n partitionNamer) name(lower, upper time.Time) string {
	if n.byUpper {
		return n.prefix + upper.Format(n.layout)
	}
	return n.prefix + lower.Format(n.layout)
}
