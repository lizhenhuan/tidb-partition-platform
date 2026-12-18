package planner

import (
	"crypto/sha256"
	"encoding/hex"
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

	TargetDateLayout = "2006-01-02"
)

var validPrecreateIntervals = map[string]bool{"day": true, "week": true, "month": true, "year": true}

type rangeBound struct {
	part  tidbmeta.PartitionMeta
	raw   string // boundary literal without quotes
	upper time.Time
	isMax bool
}

// PrecreateRequest describes one table's precreate planning input.
// TargetDate must be the target day's 00:00:00 in the app timezone.
type PrecreateRequest struct {
	TableSchema string
	TableName   string
	TargetDate  time.Time
	TimeKind    string // empty or auto -> infer from metadata
	Interval    string // empty or auto -> infer from existing boundaries
}

// PlanPrecreateTable plans missing partitions for one time-partitioned table so that
// its coverage includes TargetDate's whole day. Partition count is driven purely by
// the time span from the last bounded partition to the target date (no hard cap).
// Item status is one of: pending, noop, skipped.
func PlanPrecreateTable(meta *tidbmeta.TableMeta, req PrecreateRequest, loc *time.Location) model.PrecreateItem {
	target := req.TargetDate.In(loc)
	target = time.Date(target.Year(), target.Month(), target.Day(), 0, 0, 0, 0, loc)
	item := model.PrecreateItem{
		TableSchema:     req.TableSchema,
		TableName:       req.TableName,
		TargetDate:      target.Format(TargetDateLayout),
		Partitions:      []model.PrecreatePartitionBound{},
		Status:          "skipped",
		PartitionMethod: strings.ToUpper(strings.TrimSpace(meta.Method)),
	}
	skip := func(format string, a ...any) model.PrecreateItem {
		item.Note = "预创建分区：" + fmt.Sprintf(format, a...)
		item.Partitions = []model.PrecreatePartitionBound{}
		item.PartitionCount = 0
		item.SQLText = ""
		return item
	}
	if meta == nil || !meta.Exists {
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

	kind := strings.ToLower(strings.TrimSpace(req.TimeKind))
	if kind == "" || kind == "auto" {
		k, err := inferKind(normalizeExpr(meta.Expression), meta)
		if err != nil {
			return skip("%v", err)
		}
		kind = k
	}
	if !validKinds[kind] {
		return skip("无效的 time_kind: %s", req.TimeKind)
	}
	item.TimeKind = kind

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

	interval := strings.ToLower(strings.TrimSpace(req.Interval))
	if interval == "" || interval == "auto" {
		iv, err := inferInterval(bounds)
		if err != nil {
			return skip("%v", err)
		}
		interval = iv
	}
	if !validPrecreateIntervals[interval] {
		return skip("无效的分区粒度 %s", req.Interval)
	}
	item.PartitionInterval = interval

	last := bounds[len(bounds)-1]
	item.BaseUpperBound = last.upper.Format(DisplayLayout)
	horizon := target
	if last.upper.After(horizon) {
		item.Status = "noop"
		item.Note = fmt.Sprintf("预创建分区：已覆盖至 %s，无需新增", last.upper.Format(DisplayLayout))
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
		item.Partitions = append(item.Partitions, model.PrecreatePartitionBound{Name: name, Lower: lowerLabel, Upper: upperLabel})
		lower, lowerLabel = upper, upperLabel
		if upper.After(horizon) {
			break
		}
	}

	table := QuoteIdent(req.TableSchema) + "." + QuoteIdent(req.TableName)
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
	notes = append([]string{fmt.Sprintf("预创建分区：新增 %d 个，覆盖至 %s（目标日期 %s）", item.PartitionCount, lowerLabel, item.TargetDate)}, notes...)
	item.Note = strings.Join(notes, "；")
	return item
}

// TableRule is a display-oriented classification of one RANGE/RANGE COLUMNS table.
type TableRule struct {
	IsTime   bool
	TimeKind string
	Interval string
	Label    string
}

// ClassifyPrecreateTable reports whether a RANGE/RANGE COLUMNS table is a time
// partition and, when recognizable, its granularity (day/week/month/year).
func ClassifyPrecreateTable(meta *tidbmeta.TableMeta, loc *time.Location) TableRule {
	if meta == nil || !meta.Partitioned || len(meta.Partitions) == 0 {
		return TableRule{Label: "非时间分区"}
	}
	method := strings.ToUpper(strings.TrimSpace(meta.Method))
	if method != "RANGE" && method != "RANGE COLUMNS" {
		return TableRule{Label: "非时间分区"}
	}
	kind, err := inferKind(normalizeExpr(meta.Expression), meta)
	if err != nil {
		return TableRule{Label: "非时间分区"}
	}
	parts := make([]tidbmeta.PartitionMeta, len(meta.Partitions))
	copy(parts, meta.Partitions)
	sort.SliceStable(parts, func(i, j int) bool { return parts[i].Ordinal < parts[j].Ordinal })
	bounds := make([]rangeBound, 0, len(parts))
	for _, p := range parts {
		t, isMax, _, err := parseBound(p.Description, kind, loc)
		if err != nil {
			return TableRule{IsTime: true, TimeKind: kind, Label: "时间分区（无法识别粒度）"}
		}
		if isMax {
			continue
		}
		bounds = append(bounds, rangeBound{part: p, upper: t})
	}
	interval, err := inferInterval(bounds)
	if err != nil {
		return TableRule{IsTime: true, TimeKind: kind, Label: "时间分区（无法识别粒度）"}
	}
	return TableRule{IsTime: true, TimeKind: kind, Interval: interval, Label: intervalLabel(interval)}
}

func intervalLabel(interval string) string {
	switch interval {
	case "day":
		return "日分区"
	case "week":
		return "周分区"
	case "month":
		return "月分区"
	case "year":
		return "年分区"
	default:
		return "时间分区（无法识别粒度）"
	}
}

func stepN(t time.Time, interval string, n int) time.Time {
	switch interval {
	case "day":
		return t.AddDate(0, 0, n)
	case "week":
		return t.AddDate(0, 0, 7*n)
	case "year":
		return t.AddDate(0, 12*n, 0)
	default:
		return t.AddDate(0, n, 0)
	}
}

func inferInterval(bounds []rangeBound) (string, error) {
	if len(bounds) < 2 {
		return "", fmt.Errorf("分区数不足 2 个，无法自动识别分区粒度")
	}
	a, b := bounds[len(bounds)-2].upper, bounds[len(bounds)-1].upper
	switch {
	case a.AddDate(0, 0, 1).Equal(b):
		return "day", nil
	case a.AddDate(0, 0, 7).Equal(b):
		return "week", nil
	case a.AddDate(0, 1, 0).Equal(b):
		return "month", nil
	case a.AddDate(0, 12, 0).Equal(b):
		return "year", nil
	}
	return "", fmt.Errorf("无法从最后两个分区边界（%s、%s）识别分区粒度（支持日/周/月/年）", a.Format(DisplayLayout), b.Format(DisplayLayout))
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

var nameRe = regexp.MustCompile(`^(.*?)(\d{8}|\d{6}|\d{4})$`)

// partitionNamer reproduces the naming convention of the last existing partition,
// e.g. p20260501 for the range [2026-05-01, 2026-05-02), p202605 for a month, p2027 for a year.
type partitionNamer struct {
	prefix  string
	layout  string
	byUpper bool
}

func defaultLayoutForInterval(interval string) string {
	switch interval {
	case "month":
		return "200601"
	case "year":
		return "2006"
	default:
		return "20060102"
	}
}

func newPartitionNamer(bounds []rangeBound, interval string) partitionNamer {
	def := partitionNamer{prefix: "p", layout: defaultLayoutForInterval(interval)}
	last := bounds[len(bounds)-1]
	m := nameRe.FindStringSubmatch(last.part.Name)
	if m == nil {
		return def
	}
	layout := defaultLayoutForInterval(interval)
	switch len(m[2]) {
	case 4:
		layout = "2006"
	case 6:
		layout = "200601"
	case 8:
		layout = "20060102"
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

// PrecreateSnapshotHash hashes the whole precreate plan content to detect metadata or
// table-set changes between preview and confirm.
func PrecreateSnapshotHash(items []model.PrecreateItem) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		names := make([]string, 0, len(it.Partitions))
		for _, p := range it.Partitions {
			names = append(names, p.Name+"["+p.Lower+"|"+p.Upper+"]")
		}
		parts = append(parts, strings.Join([]string{
			"precreate", it.TableSchema + "." + it.TableName, it.PartitionMethod,
			it.TimeKind, it.PartitionInterval, it.TargetDate, it.BaseUpperBound,
			it.Status, strconv.Itoa(it.PartitionCount), strings.Join(names, ","), it.SQLText,
		}, ":"))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}
