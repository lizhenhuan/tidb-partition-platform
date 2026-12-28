package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"partition-platform/internal/model"
)

//go:embed schema.sql
var schemaSQL string

const TimeLayout = "2006-01-02 15:04:05"

type Store struct {
	DB  *sql.DB
	Loc *time.Location
}

func New(db *sql.DB, loc *time.Location) *Store {
	return &Store{DB: db, Loc: loc}
}

func (s *Store) Format(t time.Time) string {
	return t.In(s.Loc).Format(TimeLayout)
}

func (s *Store) FormatNull(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return s.Format(t.Time)
}

func (s *Store) Now() time.Time {
	return time.Now().In(s.Loc)
}

// upgradeColumns lists columns added after v1.0.0. EnsureSchema checks information_schema
// and only issues a plain ALTER TABLE ... ADD COLUMN when the column is missing, so the
// upgrade does not depend on ADD COLUMN IF NOT EXISTS support of a particular TiDB version.
var upgradeColumns = []struct{ table, column, def string }{
	{"partition_retention_config", "precreate_interval", "VARCHAR(16) NOT NULL DEFAULT ''"},
	{"partition_retention_config", "precreate_ahead", "INT NOT NULL DEFAULT 0"},
	{"partition_drop_item", "action", "VARCHAR(16) NOT NULL DEFAULT 'drop'"},
	{"execution_log", "plan_type", "VARCHAR(16) NOT NULL DEFAULT 'drop'"},
}

type upgradeIndex struct{ table, name, ddl string }

var upgradeIndexes = []upgradeIndex{
	{"execution_log", "idx_plan_type_plan", "ALTER TABLE partition_admin.execution_log ADD KEY idx_plan_type_plan (plan_type, plan_id)"},
}

func (s *Store) EnsureSchema(ctx context.Context) error {
	for _, stmt := range strings.Split(schemaSQL, ";") {
		q := strings.TrimSpace(stmt)
		if q == "" {
			continue
		}
		// 升级用的 ALTER 语句供 DBA 手工执行；程序内由 upgradeColumns 按需补列
		if strings.Contains(strings.ToUpper(q), "ALTER TABLE") {
			continue
		}
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("exec schema statement: %w", err)
		}
	}
	for _, c := range upgradeColumns {
		var n int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'partition_admin' AND table_name = ? AND column_name = ?`,
			c.table, c.column).Scan(&n); err != nil {
			return fmt.Errorf("check column %s.%s: %w", c.table, c.column, err)
		}
		if n > 0 {
			continue
		}
		q := fmt.Sprintf("ALTER TABLE partition_admin.%s ADD COLUMN %s %s", c.table, c.column, c.def)
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
				continue // 多副本同时启动时可能已被其他实例补上
			}
			return fmt.Errorf("升级控制面表结构失败（%s: %w）。请确认平台账号对 partition_admin 有 ALTER 权限，或由 DBA 手工执行 migrations/upgrade_v1.0.0_to_v1.1.0.sql 后重启", q, err)
		}
	}
	for _, idx := range upgradeIndexes {
		var n int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = 'partition_admin' AND table_name = ? AND index_name = ?`,
			idx.table, idx.name).Scan(&n); err != nil {
			return fmt.Errorf("check index %s.%s: %w", idx.table, idx.name, err)
		}
		if n > 0 {
			continue
		}
		if _, err := s.DB.ExecContext(ctx, idx.ddl); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate key name") {
			return fmt.Errorf("升级控制面索引失败（%s: %w）。请确认平台账号对 partition_admin 有 ALTER 权限，或由 DBA 手工执行 migrations/upgrade_v1.1.0_to_v1.2.0.sql 后重启", idx.ddl, err)
		}
	}
	return nil
}

func (s *Store) SeedUsers(ctx context.Context) error {
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM partition_admin.platform_user").Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	now := s.Now()
	seeds := []struct {
		username, password, role, name string
	}{
		{"admin", "admin123", "admin", "管理员"},
		{"operator", "operator123", "operator", "运维人员"},
		{"viewer", "viewer123", "viewer", "只读用户"},
	}
	for _, u := range seeds {
		hash, err := bcrypt.GenerateFromPassword([]byte(u.password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		_, err = s.DB.ExecContext(ctx,
			`INSERT INTO partition_admin.platform_user (username, password_hash, role, display_name, enabled, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 1, ?, ?)`,
			u.username, string(hash), u.role, u.name, now, now)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*model.User, error) {
	u := &model.User{}
	var enabled int
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, username, password_hash, role, display_name, enabled FROM partition_admin.platform_user WHERE username = ?`,
		username).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.DisplayName, &enabled)
	if err != nil {
		return nil, err
	}
	u.Enabled = enabled == 1
	return u, nil
}

func (s *Store) ListUsers(ctx context.Context) ([]model.User, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, username, role, display_name, enabled FROM partition_admin.platform_user ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		var u model.User
		var enabled int
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.DisplayName, &enabled); err != nil {
			return nil, err
		}
		u.Enabled = enabled == 1
		out = append(out, u)
	}
	return out, rows.Err()
}

// ---------- Config ----------

const configCols = `id, cluster_id, table_schema, table_name, partition_retention_days, time_kind, enabled, max_drop_per_run, remark, version, created_by, created_at, updated_by, updated_at`

func scanConfig(sc interface{ Scan(...any) error }) (*model.Config, error) {
	c := &model.Config{}
	var enabled int
	var created, updated time.Time
	if err := sc.Scan(&c.ID, &c.ClusterID, &c.TableSchema, &c.TableName, &c.RetentionDays, &c.TimeKind,
		&enabled, &c.MaxDropPerRun, &c.Remark, &c.Version, &c.CreatedBy, &created, &c.UpdatedBy, &updated); err != nil {
		return nil, err
	}
	c.Enabled = enabled == 1
	c.CreatedAt = created.Format(TimeLayout)
	c.UpdatedAt = updated.Format(TimeLayout)
	return c, nil
}

func (s *Store) ListConfigs(ctx context.Context, onlyEnabled bool) ([]model.Config, error) {
	q := "SELECT " + configCols + " FROM partition_admin.partition_retention_config"
	if onlyEnabled {
		q += " WHERE enabled = 1"
	}
	q += " ORDER BY id"
	rows, err := s.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Config
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ConfigPageQuery 用于保留策略配置表的分页与条件查询。
type ConfigPageQuery struct {
	Schema   string
	Table    string
	Page     int
	PageSize int
}

const (
	DefaultConfigPageSize = 20
	MaxConfigPageSize     = 200
)

// escapeLikeKeyword 转义 LIKE 通配符，使用 '!' 作为 ESCAPE 字符。
func escapeLikeKeyword(s string) string {
	r := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return r.Replace(s)
}

func configFilterClause(schema, table string) (string, []any) {
	var where []string
	var args []any
	if schema != "" {
		where = append(where, "table_schema = ?")
		args = append(args, schema)
	}
	if table != "" {
		where = append(where, "LOWER(table_name) LIKE ? ESCAPE '!'")
		args = append(args, "%"+strings.ToLower(escapeLikeKeyword(table))+"%")
	}
	if len(where) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(where, " AND "), args
}

// ListConfigsPaged 按数据库（精确）和表名（不区分大小写子串）+ 分页返回配置。
func (s *Store) ListConfigsPaged(ctx context.Context, q ConfigPageQuery) ([]model.Config, int64, error) {
	whereSQL, args := configFilterClause(strings.TrimSpace(q.Schema), strings.TrimSpace(q.Table))
	var total int64
	if err := s.DB.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM partition_admin.partition_retention_config"+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = DefaultConfigPageSize
	}
	page := q.Page
	if page <= 0 {
		page = 1
	}
	offset := (page - 1) * pageSize
	listArgs := append(append([]any{}, args...), pageSize, offset)
	rows, err := s.DB.QueryContext(ctx,
		"SELECT "+configCols+" FROM partition_admin.partition_retention_config"+whereSQL+" ORDER BY id LIMIT ? OFFSET ?", listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []model.Config
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *c)
	}
	return out, total, rows.Err()
}

// ListConfigSchemas 返回配置表中出现过的全部数据库名，供下拉筛选使用。
func (s *Store) ListConfigSchemas(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx,
		"SELECT DISTINCT table_schema FROM partition_admin.partition_retention_config ORDER BY table_schema")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var schema string
		if err := rows.Scan(&schema); err != nil {
			return nil, err
		}
		out = append(out, schema)
	}
	return out, rows.Err()
}

func (s *Store) GetConfig(ctx context.Context, id int64) (*model.Config, error) {
	row := s.DB.QueryRowContext(ctx, "SELECT "+configCols+" FROM partition_admin.partition_retention_config WHERE id = ?", id)
	return scanConfig(row)
}

func (s *Store) GetConfigByTable(ctx context.Context, schema, table string) (*model.Config, error) {
	row := s.DB.QueryRowContext(ctx,
		"SELECT "+configCols+" FROM partition_admin.partition_retention_config WHERE table_schema = ? AND table_name = ?",
		schema, table)
	return scanConfig(row)
}

func (s *Store) ListConfigsByIDs(ctx context.Context, ids []int64) ([]model.Config, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx,
		"SELECT "+configCols+" FROM partition_admin.partition_retention_config WHERE enabled = 1 AND id IN ("+ph+") ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Config
	for rows.Next() {
		c, err := scanConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (s *Store) CreateConfig(ctx context.Context, c *model.Config) error {
	now := s.Now()
	c.Version = 1
	c.CreatedAt = s.Format(now)
	c.UpdatedAt = c.CreatedAt
	enabled := 0
	if c.Enabled {
		enabled = 1
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO partition_admin.partition_retention_config
		 (cluster_id, table_schema, table_name, partition_retention_days, time_kind, enabled, max_drop_per_run, remark, version, created_by, created_at, updated_by, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ClusterID, c.TableSchema, c.TableName, c.RetentionDays, c.TimeKind, enabled, c.MaxDropPerRun, c.Remark,
		c.Version, c.CreatedBy, now, c.UpdatedBy, now)
	if err != nil {
		return err
	}
	c.ID, err = res.LastInsertId()
	return err
}

func (s *Store) UpdateConfig(ctx context.Context, c *model.Config) error {
	now := s.Now()
	enabled := 0
	if c.Enabled {
		enabled = 1
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_retention_config
		 SET table_schema = ?, table_name = ?, partition_retention_days = ?, time_kind = ?, enabled = ?, max_drop_per_run = ?, remark = ?,
		     version = version + 1, updated_by = ?, updated_at = ?
		 WHERE id = ?`,
		c.TableSchema, c.TableName, c.RetentionDays, c.TimeKind, enabled, c.MaxDropPerRun, c.Remark, c.UpdatedBy, now, c.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) DeleteConfig(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, "DELETE FROM partition_admin.partition_retention_config WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) ToggleConfig(ctx context.Context, id int64, operator string) (*model.Config, error) {
	now := s.Now()
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_retention_config
		 SET enabled = 1 - enabled, version = version + 1, updated_by = ?, updated_at = ? WHERE id = ?`,
		operator, now, id); err != nil {
		return nil, err
	}
	return s.GetConfig(ctx, id)
}

// ---------- Plan ----------

func (s *Store) CreatePlan(ctx context.Context, p *model.Plan) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.Now()
	p.CreatedAt = s.Format(now)
	p.ConfirmedAt = ""
	p.FinishedAt = ""
	res, err := tx.ExecContext(ctx,
		`INSERT INTO partition_admin.partition_drop_plan (plan_no, trigger_type, mode, status, snapshot_hash, operator, created_at, error)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.PlanNo, p.TriggerType, p.Mode, p.Status, p.SnapshotHash, p.Operator, now, p.Error)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	for i := range p.Items {
		it := &p.Items[i]
		it.PlanID = p.ID
		pj, _ := json.Marshal(it.Partitions)
		ires, err := tx.ExecContext(ctx,
			`INSERT INTO partition_admin.partition_drop_item
			 (plan_id, action, table_schema, table_name, retention_days, cutoff_time, partition_count, partitions_json, sql_text, status, note, error, duration_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, it.ActionOrDefault(), it.TableSchema, it.TableName, it.RetentionDays, nullableTime(it.CutoffTime, s.Loc), it.PartitionCount,
			string(pj), it.SQLText, it.Status, it.Note, it.Error, it.DurationMs)
		if err != nil {
			return err
		}
		it.ID, err = ires.LastInsertId()
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func nullableTime(v string, loc *time.Location) any {
	if v == "" {
		return nil
	}
	t, err := time.ParseInLocation(TimeLayout, v, loc)
	if err != nil {
		return nil
	}
	return t
}

func (s *Store) GetPlan(ctx context.Context, id int64) (*model.Plan, error) {
	p := &model.Plan{}
	var created time.Time
	var confirmed, finished sql.NullTime
	var errText sql.NullString
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, plan_no, trigger_type, mode, status, snapshot_hash, operator, created_at, confirmed_at, finished_at, error
		 FROM partition_admin.partition_drop_plan WHERE id = ?`, id).
		Scan(&p.ID, &p.PlanNo, &p.TriggerType, &p.Mode, &p.Status, &p.SnapshotHash, &p.Operator, &created, &confirmed, &finished, &errText)
	if err != nil {
		return nil, err
	}
	p.CreatedAt = created.Format(TimeLayout)
	p.ConfirmedAt = s.FormatNull(confirmed)
	p.FinishedAt = s.FormatNull(finished)
	p.Error = errText.String
	items, err := s.listItems(ctx, id)
	if err != nil {
		return nil, err
	}
	p.Items = items
	return p, nil
}

func (s *Store) listItems(ctx context.Context, planID int64) ([]model.Item, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, plan_id, COALESCE(action,'drop'), table_schema, table_name, retention_days, cutoff_time, partition_count, partitions_json,
		        COALESCE(sql_text,''), status, note, COALESCE(error,''), duration_ms
		 FROM partition_admin.partition_drop_item WHERE plan_id = ? ORDER BY id`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Item
	for rows.Next() {
		it := model.Item{}
		var cutoff sql.NullTime
		var pj sql.NullString
		if err := rows.Scan(&it.ID, &it.PlanID, &it.Action, &it.TableSchema, &it.TableName, &it.RetentionDays, &cutoff,
			&it.PartitionCount, &pj, &it.SQLText, &it.Status, &it.Note, &it.Error, &it.DurationMs); err != nil {
			return nil, err
		}
		it.CutoffTime = s.FormatNull(cutoff)
		it.Partitions = []model.PartitionBound{}
		if pj.Valid && pj.String != "" {
			_ = json.Unmarshal([]byte(pj.String), &it.Partitions)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ListPlans(ctx context.Context, limit int) ([]model.Plan, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, plan_no, trigger_type, mode, status, snapshot_hash, operator, created_at, confirmed_at, finished_at, error
		 FROM partition_admin.partition_drop_plan ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Plan
	for rows.Next() {
		p := model.Plan{}
		var created time.Time
		var confirmed, finished sql.NullTime
		var errText sql.NullString
		if err := rows.Scan(&p.ID, &p.PlanNo, &p.TriggerType, &p.Mode, &p.Status, &p.SnapshotHash, &p.Operator,
			&created, &confirmed, &finished, &errText); err != nil {
			return nil, err
		}
		p.CreatedAt = created.Format(TimeLayout)
		p.ConfirmedAt = s.FormatNull(confirmed)
		p.FinishedAt = s.FormatNull(finished)
		p.Error = errText.String
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) SetPlanStatus(ctx context.Context, id int64, status, errMsg string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_plan SET status = ?, error = ? WHERE id = ?`, status, errMsg, id)
	return err
}

func (s *Store) SetPlanExecuting(ctx context.Context, id int64, operator string) error {
	now := s.Now()
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_plan SET status = 'executing', operator = ?, confirmed_at = ?, error = '' WHERE id = ?`,
		operator, now, id)
	return err
}

func (s *Store) SetPlanFinished(ctx context.Context, id int64, status, errMsg string) error {
	now := s.Now()
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_plan SET status = ?, finished_at = ?, error = ? WHERE id = ?`,
		status, now, errMsg, id)
	return err
}

func (s *Store) CancelPlan(ctx context.Context, id int64, operator string) error {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_plan SET status = 'cancelled', operator = ?, finished_at = ?, error = '人工取消'
		 WHERE id = ? AND status = 'pending_confirm'`, operator, s.Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("只有待确认的计划可以取消")
	}
	return nil
}

func (s *Store) UpdateItemResult(ctx context.Context, itemID int64, status, errMsg string, durationMs int64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_item SET status = ?, error = ?, duration_ms = ? WHERE id = ?`,
		status, errMsg, durationMs, itemID)
	return err
}

// UpdateItemSkipped marks an item skipped at confirm time and clears the preview SQL/partitions
// so the plan detail does not show stale DDL for an action that will not run.
func (s *Store) UpdateItemSkipped(ctx context.Context, itemID int64, note string) error {
	r := []rune(note)
	if len(r) > 512 {
		note = string(r[:512])
	}
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_drop_item
		 SET status = 'skipped', note = ?, error = '', sql_text = '', partitions_json = '[]', partition_count = 0, duration_ms = 0
		 WHERE id = ?`, note, itemID)
	return err
}

// ---------- Logs / Audit ----------

func (s *Store) AddExecutionLog(ctx context.Context, l *model.ExecutionLog) error {
	now := s.Now()
	l.CreatedAt = s.Format(now)
	if l.PlanType == "" {
		l.PlanType = "drop"
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO partition_admin.execution_log
		 (plan_id, item_id, plan_type, trigger_type, table_schema, table_name, sql_text, status, affected_partitions, error, duration_ms, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.PlanID, l.ItemID, l.PlanType, l.TriggerType, l.TableSchema, l.TableName, l.SQLText, l.Status, l.AffectedPartitions, l.Error, l.DurationMs, now)
	if err != nil {
		return err
	}
	l.ID, _ = res.LastInsertId()
	return nil
}

const logCols = `id, plan_id, item_id, COALESCE(plan_type,'drop'), trigger_type, table_schema, table_name, COALESCE(sql_text,''), status,
		        affected_partitions, COALESCE(error,''), duration_ms, created_at`

func (s *Store) ListPlanLogs(ctx context.Context, planID int64) ([]model.ExecutionLog, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+logCols+`
		 FROM partition_admin.execution_log WHERE plan_type = 'drop' AND plan_id = ? ORDER BY id`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLogs(rows)
}

func (s *Store) ListPrecreatePlanLogs(ctx context.Context, planID int64) ([]model.ExecutionLog, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+logCols+`
		 FROM partition_admin.execution_log WHERE plan_type = 'precreate' AND plan_id = ? ORDER BY id`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLogs(rows)
}

func (s *Store) ListLogs(ctx context.Context, limit int, planType string) ([]model.ExecutionLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT ` + logCols + ` FROM partition_admin.execution_log`
	args := []any{}
	if planType != "" {
		q += ` WHERE plan_type = ?`
		args = append(args, planType)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLogs(rows)
}

func scanLogs(rows *sql.Rows) ([]model.ExecutionLog, error) {
	var out []model.ExecutionLog
	for rows.Next() {
		l := model.ExecutionLog{}
		var created time.Time
		if err := rows.Scan(&l.ID, &l.PlanID, &l.ItemID, &l.PlanType, &l.TriggerType, &l.TableSchema, &l.TableName, &l.SQLText,
			&l.Status, &l.AffectedPartitions, &l.Error, &l.DurationMs, &created); err != nil {
			return nil, err
		}
		l.CreatedAt = created.Format(TimeLayout)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) AddAudit(ctx context.Context, actor, action, target, detail string) {
	_, _ = s.DB.ExecContext(ctx,
		`INSERT INTO partition_admin.audit_log (actor, action, target, detail, created_at) VALUES (?, ?, ?, ?, ?)`,
		actor, action, target, detail, s.Now())
}

func (s *Store) ListAudits(ctx context.Context, limit int) ([]model.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, actor, action, target, COALESCE(detail,''), created_at FROM partition_admin.audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AuditLog
	for rows.Next() {
		a := model.AuditLog{}
		var created time.Time
		if err := rows.Scan(&a.ID, &a.Actor, &a.Action, &a.Target, &a.Detail, &created); err != nil {
			return nil, err
		}
		a.CreatedAt = created.Format(TimeLayout)
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---------- Precreate Plan ----------

func (s *Store) CreatePrecreatePlan(ctx context.Context, p *model.PrecreatePlan) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.Now()
	p.CreatedAt = s.Format(now)
	p.ConfirmedAt = ""
	p.FinishedAt = ""
	schemasJSON, _ := json.Marshal(p.SelectedSchemas)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO partition_admin.partition_precreate_plan
		 (plan_no, trigger_type, status, target_date, selected_schemas_json, snapshot_hash, operator, created_at, error)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.PlanNo, p.TriggerType, p.Status, p.TargetDate, string(schemasJSON), p.SnapshotHash, p.Operator, now, p.Error)
	if err != nil {
		return err
	}
	p.ID, err = res.LastInsertId()
	if err != nil {
		return err
	}
	for i := range p.Items {
		it := &p.Items[i]
		it.PlanID = p.ID
		pj, _ := json.Marshal(it.Partitions)
		ires, err := tx.ExecContext(ctx,
			`INSERT INTO partition_admin.partition_precreate_item
			 (plan_id, table_schema, table_name, partition_method, time_kind, partition_interval, target_date, base_upper_bound,
			  partition_count, partitions_json, sql_text, status, note, error, duration_ms)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, it.TableSchema, it.TableName, it.PartitionMethod, it.TimeKind, it.PartitionInterval, it.TargetDate, it.BaseUpperBound,
			it.PartitionCount, string(pj), it.SQLText, it.Status, it.Note, it.Error, it.DurationMs)
		if err != nil {
			return err
		}
		it.ID, err = ires.LastInsertId()
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

const precreatePlanCols = `id, plan_no, trigger_type, status, target_date, COALESCE(selected_schemas_json,''), snapshot_hash, operator, created_at, confirmed_by, confirmed_at, finished_at, COALESCE(error,'')`

func (s *Store) scanPrecreatePlan(sc interface{ Scan(...any) error }) (*model.PrecreatePlan, error) {
	p := &model.PrecreatePlan{}
	var targetDate time.Time
	var created time.Time
	var confirmed, finished sql.NullTime
	var schemasJSON string
	if err := sc.Scan(&p.ID, &p.PlanNo, &p.TriggerType, &p.Status, &targetDate, &schemasJSON, &p.SnapshotHash,
		&p.Operator, &created, &p.ConfirmedBy, &confirmed, &finished, &p.Error); err != nil {
		return nil, err
	}
	p.TargetDate = targetDate.Format("2006-01-02")
	p.SelectedSchemas = []string{}
	if schemasJSON != "" {
		_ = json.Unmarshal([]byte(schemasJSON), &p.SelectedSchemas)
	}
	p.CreatedAt = created.Format(TimeLayout)
	p.ConfirmedAt = s.FormatNull(confirmed)
	p.FinishedAt = s.FormatNull(finished)
	return p, nil
}

func (s *Store) GetPrecreatePlan(ctx context.Context, id int64) (*model.PrecreatePlan, error) {
	row := s.DB.QueryRowContext(ctx,
		`SELECT `+precreatePlanCols+` FROM partition_admin.partition_precreate_plan WHERE id = ?`, id)
	p, err := s.scanPrecreatePlan(row)
	if err != nil {
		return nil, err
	}
	items, err := s.listPrecreateItems(ctx, id)
	if err != nil {
		return nil, err
	}
	p.Items = items
	return p, nil
}

func (s *Store) listPrecreateItems(ctx context.Context, planID int64) ([]model.PrecreateItem, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, plan_id, table_schema, table_name, partition_method, time_kind, partition_interval, target_date, base_upper_bound,
		        partition_count, partitions_json, COALESCE(sql_text,''), status, note, COALESCE(error,''), duration_ms
		 FROM partition_admin.partition_precreate_item WHERE plan_id = ? ORDER BY id`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PrecreateItem
	for rows.Next() {
		it := model.PrecreateItem{}
		var targetDate time.Time
		var pj sql.NullString
		if err := rows.Scan(&it.ID, &it.PlanID, &it.TableSchema, &it.TableName, &it.PartitionMethod, &it.TimeKind,
			&it.PartitionInterval, &targetDate, &it.BaseUpperBound, &it.PartitionCount, &pj, &it.SQLText, &it.Status,
			&it.Note, &it.Error, &it.DurationMs); err != nil {
			return nil, err
		}
		it.TargetDate = targetDate.Format("2006-01-02")
		it.Partitions = []model.PrecreatePartitionBound{}
		if pj.Valid && pj.String != "" {
			_ = json.Unmarshal([]byte(pj.String), &it.Partitions)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ListPrecreatePlans(ctx context.Context, limit int) ([]model.PrecreatePlan, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT `+precreatePlanCols+` FROM partition_admin.partition_precreate_plan ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PrecreatePlan
	for rows.Next() {
		p, err := s.scanPrecreatePlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *Store) SetPrecreatePlanStatus(ctx context.Context, id int64, status, errMsg string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_precreate_plan SET status = ?, error = ? WHERE id = ?`, status, errMsg, id)
	return err
}

func (s *Store) SetPrecreatePlanExecuting(ctx context.Context, id int64, confirmedBy string) error {
	now := s.Now()
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_precreate_plan SET status = 'executing', confirmed_by = ?, confirmed_at = ?, error = '' WHERE id = ?`,
		confirmedBy, now, id)
	return err
}

func (s *Store) SetPrecreatePlanFinished(ctx context.Context, id int64, status, errMsg string) error {
	now := s.Now()
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_precreate_plan SET status = ?, finished_at = ?, error = ? WHERE id = ?`,
		status, now, errMsg, id)
	return err
}

func (s *Store) CancelPrecreatePlan(ctx context.Context, id int64) error {
	now := s.Now()
	res, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_precreate_plan SET status = 'canceled', finished_at = ?, error = '人工取消'
		 WHERE id = ? AND status = 'pending_confirm'`, now, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("只有待确认的预创建计划可以取消")
	}
	return nil
}

func (s *Store) UpdatePrecreateItemResult(ctx context.Context, itemID int64, status, errMsg string, durationMs int64) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.partition_precreate_item SET status = ?, error = ?, duration_ms = ? WHERE id = ?`,
		status, errMsg, durationMs, itemID)
	return err
}

// ---------- Schedule ----------

func (s *Store) GetSchedule(ctx context.Context) (*model.ScheduleConfig, error) {
	sc := &model.ScheduleConfig{}
	var enabled int
	var updated sql.NullTime
	err := s.DB.QueryRowContext(ctx,
		`SELECT cron_expr, timezone, mode, enabled, updated_by, updated_at FROM partition_admin.schedule_config WHERE id = 1`).
		Scan(&sc.CronExpr, &sc.Timezone, &sc.Mode, &enabled, &sc.UpdatedBy, &updated)
	if err != nil {
		return nil, err
	}
	sc.Enabled = enabled == 1
	sc.UpdatedAt = s.FormatNull(updated)
	return sc, nil
}

func (s *Store) SetScheduleTimezone(ctx context.Context, timezone string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.schedule_config SET timezone = ? WHERE id = 1`, timezone)
	return err
}

func (s *Store) UpdateSchedule(ctx context.Context, sc *model.ScheduleConfig, operator string) error {
	enabled := 0
	if sc.Enabled {
		enabled = 1
	}
	now := s.Now()
	_, err := s.DB.ExecContext(ctx,
		`UPDATE partition_admin.schedule_config SET cron_expr = ?, timezone = ?, mode = ?, enabled = ?, updated_by = ?, updated_at = ? WHERE id = 1`,
		sc.CronExpr, sc.Timezone, sc.Mode, enabled, operator, now)
	if err != nil {
		return err
	}
	sc.UpdatedBy = operator
	sc.UpdatedAt = s.Format(now)
	return nil
}

// ---------- Lock ----------

func (s *Store) AcquireLock(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO partition_admin.cluster_lock (name, owner, expires_at) VALUES (?, '', NULL)`, name); err != nil {
		return false, err
	}
	var curOwner string
	var expires sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT owner, expires_at FROM partition_admin.cluster_lock WHERE name = ? FOR UPDATE`, name).
		Scan(&curOwner, &expires); err != nil {
		return false, err
	}
	now := s.Now()
	if curOwner != "" && expires.Valid && expires.Time.After(now) {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE partition_admin.cluster_lock SET owner = ?, expires_at = ? WHERE name = ?`,
		owner, now.Add(ttl), name); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) ReleaseLock(ctx context.Context, name, owner string) {
	_, _ = s.DB.ExecContext(ctx, `UPDATE partition_admin.cluster_lock SET owner = '', expires_at = NULL WHERE name = ? AND owner = ?`, name, owner)
}

// ---------- Overview ----------

func (s *Store) Overview(ctx context.Context) (*model.Overview, error) {
	o := &model.Overview{}
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM partition_admin.partition_retention_config`).Scan(&o.ConfigCount)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM partition_admin.partition_retention_config WHERE enabled = 1`).Scan(&o.EnabledCount)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM partition_admin.partition_drop_plan WHERE status = 'pending_confirm'`).Scan(&o.PendingPlans)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM partition_admin.partition_drop_plan`).Scan(&o.PlanCount)
	plans, err := s.ListPlans(ctx, 5)
	if err != nil {
		return nil, err
	}
	o.RecentPlans = plans
	if len(plans) > 0 {
		o.LastPlan = &plans[0]
	}
	logs, err := s.ListLogs(ctx, 5, "")
	if err != nil {
		return nil, err
	}
	o.RecentLogs = logs
	return o, nil
}
