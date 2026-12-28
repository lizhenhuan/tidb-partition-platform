package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"partition-platform/internal/model"
	"partition-platform/internal/scheduler"
	"partition-platform/internal/service"
	"partition-platform/internal/store"
	"partition-platform/internal/tidbmeta"
	"partition-platform/web"
)

var identRe = regexp.MustCompile(`^[A-Za-z0-9_$]{1,64}$`)

type Server struct {
	svc     *service.Service
	store   *store.Store
	sched   *scheduler.Scheduler
	log     *slog.Logger
	loc     *time.Location
	secret  []byte
	appName string
}

const defaultAppName = "TiDB 分区管理平台"

func NewServer(svc *service.Service, st *store.Store, sc *scheduler.Scheduler, log *slog.Logger, loc *time.Location) *Server {
	secret := []byte(os.Getenv("SESSION_SECRET"))
	if len(secret) == 0 {
		secret = randomSecret()
	}
	appName := strings.TrimSpace(os.Getenv("APP_NAME"))
	if appName == "" {
		appName = defaultAppName
	}
	return &Server{svc: svc, store: st, sched: sc, log: log, loc: loc, secret: secret, appName: appName}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

type authedHandler func(w http.ResponseWriter, r *http.Request, u *Claims)

func (s *Server) auth(minRole string, h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或登录已过期")
			return
		}
		claims, err := parseToken(s.secret, c.Value)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "未登录或登录已过期")
			return
		}
		if roleLevel(claims.Role) < roleLevel(minRole) {
			writeErr(w, http.StatusForbidden, "权限不足")
			return
		}
		h(w, setClaims(r, claims), claims)
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.auth("viewer", s.me))

	mux.HandleFunc("GET /api/configs", s.auth("viewer", s.listConfigs))
	mux.HandleFunc("POST /api/configs", s.auth("operator", s.createConfig))
	mux.HandleFunc("PUT /api/configs/{id}", s.auth("operator", s.updateConfig))
	mux.HandleFunc("DELETE /api/configs/{id}", s.auth("operator", s.deleteConfig))
	mux.HandleFunc("POST /api/configs/{id}/toggle", s.auth("operator", s.toggleConfig))

	mux.HandleFunc("POST /api/plans/preview", s.auth("operator", s.previewPlan))
	mux.HandleFunc("GET /api/plans", s.auth("viewer", s.listPlans))
	mux.HandleFunc("GET /api/plans/{id}", s.auth("viewer", s.getPlan))
	mux.HandleFunc("POST /api/plans/{id}/confirm", s.auth("operator", s.confirmPlan))
	mux.HandleFunc("POST /api/plans/{id}/items/{itemId}/execute", s.auth("operator", s.executePlanItem))
	mux.HandleFunc("POST /api/plans/{id}/cancel", s.auth("operator", s.cancelPlan))
	mux.HandleFunc("GET /api/plans/{id}/logs", s.auth("viewer", s.planLogs))

	mux.HandleFunc("GET /api/precreate/schemas", s.auth("viewer", s.precreateSchemas))
	mux.HandleFunc("GET /api/precreate/schemas/{schema}/tables", s.auth("viewer", s.precreateSchemaTables))
	mux.HandleFunc("POST /api/precreate/plans/preview", s.auth("operator", s.previewPrecreate))
	mux.HandleFunc("GET /api/precreate/plans", s.auth("viewer", s.listPrecreatePlans))
	mux.HandleFunc("GET /api/precreate/plans/{id}", s.auth("viewer", s.getPrecreatePlan))
	mux.HandleFunc("POST /api/precreate/plans/{id}/confirm", s.auth("operator", s.confirmPrecreate))
	mux.HandleFunc("POST /api/precreate/plans/{id}/cancel", s.auth("operator", s.cancelPrecreate))
	mux.HandleFunc("GET /api/precreate/plans/{id}/logs", s.auth("viewer", s.precreatePlanLogs))

	mux.HandleFunc("GET /api/logs", s.auth("viewer", s.listLogs))
	mux.HandleFunc("GET /api/audits", s.auth("viewer", s.listAudits))
	mux.HandleFunc("GET /api/overview", s.auth("viewer", s.overview))
	mux.HandleFunc("GET /api/users", s.auth("viewer", s.listUsers))

	mux.HandleFunc("GET /api/schedule", s.auth("viewer", s.getSchedule))
	mux.HandleFunc("PUT /api/schedule", s.auth("operator", s.updateSchedule))
	mux.HandleFunc("POST /api/schedule/trigger", s.auth("operator", s.triggerSchedule))

	mux.HandleFunc("GET /api/meta/partitions", s.auth("viewer", s.metaPartitions))

	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /index.html", s.index)
	fileServer := http.FileServer(http.FS(web.FS))
	mux.Handle("GET /", fileServer)
	return mux
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	raw, err := web.FS.ReadFile("index.html")
	if err != nil {
		http.Error(w, "index unavailable", http.StatusInternalServerError)
		return
	}
	page := strings.ReplaceAll(string(raw), "{{APP_NAME}}", html.EscapeString(s.appName))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, page)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "time": time.Now().In(s.loc).Format(store.TimeLayout)})
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return true
		}
	}
	return false
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	uname := strings.TrimSpace(req.Username)
	pw := strings.TrimSpace(req.Password)
	u, err := s.store.GetUserByUsername(r.Context(), uname)
	if err != nil || !u.Enabled || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(pw)) != nil {
		s.log.Warn("login failed", "username", uname, "user_found", err == nil, "password_len", utf8.RuneCountInString(req.Password), "trimmed_len", utf8.RuneCountInString(pw), "non_ascii", hasNonASCII(req.Password))
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	claims := Claims{
		UID: u.ID, Username: u.Username, Role: u.Role, DisplayName: u.DisplayName,
		Exp: time.Now().Add(12 * time.Hour).Unix(),
	}
	token := signToken(s.secret, claims)
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: 12 * 3600, Expires: time.Now().Add(12 * time.Hour),
	})
	s.store.AddAudit(r.Context(), u.Username, "login", u.Username, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.ID, "username": u.Username, "role": u.Role, "display_name": u.DisplayName,
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", HttpOnly: true, MaxAge: -1, Expires: time.Unix(0, 0)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, u *Claims) {
	writeJSON(w, http.StatusOK, map[string]any{
		"id": u.UID, "username": u.Username, "role": u.Role, "display_name": u.DisplayName,
	})
}

type configRequest struct {
	TableSchema            string `json:"table_schema"`
	TableName              string `json:"table_name"`
	PartitionRetentionDays int    `json:"partition_retention_days"`
	TimeKind               string `json:"time_kind"`
	Enabled                *bool  `json:"enabled"`
	MaxDropPerRun          int    `json:"max_drop_per_run"`
	Remark                 string `json:"remark"`
}

var validTimeKinds = map[string]bool{
	"auto": true, "datetime": true, "epoch_seconds": true, "epoch_millis": true, "yyyymmdd": true, "to_days": true,
}

func (s *Server) validateConfigReq(r *http.Request, req *configRequest) error {
	req.TableSchema = strings.TrimSpace(req.TableSchema)
	req.TableName = strings.TrimSpace(req.TableName)
	if !identRe.MatchString(req.TableSchema) || !identRe.MatchString(req.TableName) {
		return errors.New("库名/表名格式不合法")
	}
	if req.PartitionRetentionDays < 1 || req.PartitionRetentionDays > 36500 {
		return errors.New("保留天数必须在 1~36500 之间")
	}
	if req.TimeKind == "" {
		req.TimeKind = "auto"
	}
	if !validTimeKinds[req.TimeKind] {
		return fmt.Errorf("不支持的 time_kind: %s", req.TimeKind)
	}
	if req.MaxDropPerRun == 0 {
		req.MaxDropPerRun = 100
	}
	if req.MaxDropPerRun < 1 || req.MaxDropPerRun > 10000 {
		return errors.New("单次最大删除分区数必须在 1~10000 之间")
	}
	if _, err := s.svc.ValidateTable(r.Context(), req.TableSchema, req.TableName); err != nil {
		return err
	}
	return nil
}

type configPageResponse struct {
	Items    []model.Config `json:"items"`
	Total    int64          `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
	Schemas  []string       `json:"schemas"`
}

func (s *Server) listConfigs(w http.ResponseWriter, r *http.Request, u *Claims) {
	q := r.URL.Query()
	// 未携带分页/筛选参数时保持旧行为，直接返回全部配置数组，兼容既有调用方。
	paged := q.Has("page") || q.Has("page_size") || q.Has("schema") || q.Has("table")
	if !paged {
		cfgs, err := s.store.ListConfigs(r.Context(), false)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if cfgs == nil {
			cfgs = []model.Config{}
		}
		writeJSON(w, http.StatusOK, cfgs)
		return
	}
	schema := strings.TrimSpace(q.Get("schema"))
	table := strings.TrimSpace(q.Get("table"))
	page := 1
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			writeErr(w, http.StatusBadRequest, "无效的页码")
			return
		}
		page = v
	}
	pageSize := store.DefaultConfigPageSize
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > store.MaxConfigPageSize {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("每页条数必须在 1~%d 之间", store.MaxConfigPageSize))
			return
		}
		pageSize = v
	}
	items, total, err := s.store.ListConfigsPaged(r.Context(), store.ConfigPageQuery{
		Schema: schema, Table: table, Page: page, PageSize: pageSize,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	schemas, err := s.store.ListConfigSchemas(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []model.Config{}
	}
	if schemas == nil {
		schemas = []string{}
	}
	writeJSON(w, http.StatusOK, configPageResponse{
		Items: items, Total: total, Page: page, PageSize: pageSize, Schemas: schemas,
	})
}

func (s *Server) createConfig(w http.ResponseWriter, r *http.Request, u *Claims) {
	var req configRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.validateConfigReq(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	cfg := &model.Config{
		ClusterID: "default", TableSchema: req.TableSchema, TableName: req.TableName,
		RetentionDays: req.PartitionRetentionDays, TimeKind: req.TimeKind, Enabled: enabled,
		MaxDropPerRun: req.MaxDropPerRun, Remark: strings.TrimSpace(req.Remark),
		CreatedBy: u.Username, UpdatedBy: u.Username,
	}
	if err := s.store.CreateConfig(r.Context(), cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "创建失败: "+err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "create_config", fmt.Sprintf("%s.%s", cfg.TableSchema, cfg.TableName), fmt.Sprintf("retention_days=%d", cfg.RetentionDays))
	created, _ := s.store.GetConfig(r.Context(), cfg.ID)
	writeJSON(w, http.StatusOK, created)
}

func (s *Server) updateConfig(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的配置 ID")
		return
	}
	existing, err := s.store.GetConfig(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "配置不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var req configRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	if err := s.validateConfigReq(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	existing.TableSchema = req.TableSchema
	existing.TableName = req.TableName
	existing.RetentionDays = req.PartitionRetentionDays
	existing.TimeKind = req.TimeKind
	existing.MaxDropPerRun = req.MaxDropPerRun
	existing.Remark = strings.TrimSpace(req.Remark)
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	existing.UpdatedBy = u.Username
	if err := s.store.UpdateConfig(r.Context(), existing); err != nil {
		writeErr(w, http.StatusBadRequest, "更新失败: "+err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "update_config", fmt.Sprintf("%s.%s", existing.TableSchema, existing.TableName), fmt.Sprintf("retention_days=%d enabled=%v", existing.RetentionDays, existing.Enabled))
	updated, _ := s.store.GetConfig(r.Context(), id)
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteConfig(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的配置 ID")
		return
	}
	existing, err := s.store.GetConfig(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "配置不存在")
		return
	}
	if err := s.store.DeleteConfig(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "delete_config", fmt.Sprintf("%s.%s", existing.TableSchema, existing.TableName), "")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) toggleConfig(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的配置 ID")
		return
	}
	cfg, err := s.store.ToggleConfig(r.Context(), id, u.Username)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "配置不存在")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "toggle_config", fmt.Sprintf("%s.%s", cfg.TableSchema, cfg.TableName), fmt.Sprintf("enabled=%v", cfg.Enabled))
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) previewPlan(w http.ResponseWriter, r *http.Request, u *Claims) {
	var req struct {
		ConfigIDs []int64 `json:"config_ids"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	plan, err := s.svc.Preview(r.Context(), u.Username, "manual", "approve", req.ConfigIDs)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) listPlans(w http.ResponseWriter, r *http.Request, u *Claims) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	plans, err := s.store.ListPlans(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if plans == nil {
		plans = []model.Plan{}
	}
	writeJSON(w, http.StatusOK, plans)
}

func (s *Server) getPlan(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.store.GetPlan(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "计划不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) confirmPlan(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.svc.Confirm(r.Context(), id, u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) executePlanItem(w http.ResponseWriter, r *http.Request, u *Claims) {
	planID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	itemID, err := strconv.ParseInt(r.PathValue("itemId"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划明细 ID")
		return
	}
	plan, err := s.svc.ExecuteItem(r.Context(), planID, itemID, u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) cancelPlan(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.svc.Cancel(r.Context(), id, u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) planLogs(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	logs, err := s.store.ListPlanLogs(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if logs == nil {
		logs = []model.ExecutionLog{}
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) listLogs(w http.ResponseWriter, r *http.Request, u *Claims) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	planType := strings.TrimSpace(r.URL.Query().Get("plan_type"))
	if planType != "" && planType != "drop" && planType != "precreate" {
		writeErr(w, http.StatusBadRequest, "plan_type 仅支持 drop / precreate")
		return
	}
	logs, err := s.store.ListLogs(r.Context(), limit, planType)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if logs == nil {
		logs = []model.ExecutionLog{}
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) listAudits(w http.ResponseWriter, r *http.Request, u *Claims) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	audits, err := s.store.ListAudits(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if audits == nil {
		audits = []model.AuditLog{}
	}
	writeJSON(w, http.StatusOK, audits)
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, u *Claims) {
	o, err := s.store.Overview(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, u *Claims) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, users)
}

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request, u *Claims) {
	writeJSON(w, http.StatusOK, s.sched.Current())
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request, u *Claims) {
	var req struct {
		CronExpr string `json:"cron_expr"`
		Mode     string `json:"mode"`
		Enabled  *bool  `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	cur := s.sched.Current()
	if strings.TrimSpace(req.CronExpr) != "" {
		cur.CronExpr = strings.TrimSpace(req.CronExpr)
	}
	if err := scheduler.ValidateCron(cur.CronExpr); err != nil {
		writeErr(w, http.StatusBadRequest, "cron 表达式不合法: "+err.Error())
		return
	}
	if req.Mode != "" {
		if req.Mode != "dry_run" && req.Mode != "approve" && req.Mode != "auto" {
			writeErr(w, http.StatusBadRequest, "mode 仅支持 dry_run / approve / auto")
			return
		}
		cur.Mode = req.Mode
	}
	cur.Timezone = s.loc.String()
	if req.Enabled != nil {
		cur.Enabled = *req.Enabled
	}
	sc := &model.ScheduleConfig{CronExpr: cur.CronExpr, Timezone: cur.Timezone, Mode: cur.Mode, Enabled: cur.Enabled}
	if err := s.store.UpdateSchedule(r.Context(), sc, u.Username); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.sched.Reload(r.Context()); err != nil {
		writeErr(w, http.StatusBadRequest, "加载调度失败: "+err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "update_schedule", "schedule", fmt.Sprintf("cron=%s mode=%s enabled=%v", sc.CronExpr, sc.Mode, sc.Enabled))
	writeJSON(w, http.StatusOK, s.sched.Current())
}

func (s *Server) triggerSchedule(w http.ResponseWriter, r *http.Request, u *Claims) {
	plan, err := s.sched.TriggerNow(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.AddAudit(r.Context(), u.Username, "trigger_schedule", plan.PlanNo, "mode="+plan.Mode)
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) precreateSchemas(w http.ResponseWriter, r *http.Request, u *Claims) {
	schemas, err := s.svc.ListPrecreateSchemas(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if schemas == nil {
		schemas = []service.PrecreateSchema{}
	}
	writeJSON(w, http.StatusOK, schemas)
}

func (s *Server) precreateSchemaTables(w http.ResponseWriter, r *http.Request, u *Claims) {
	schema := strings.TrimSpace(r.PathValue("schema"))
	if !identRe.MatchString(schema) {
		writeErr(w, http.StatusBadRequest, "schema 参数不合法")
		return
	}
	tables, err := s.svc.ListPrecreateSchemaTables(r.Context(), schema)
	if err != nil {
		if errors.Is(err, service.ErrInvalidPrecreateSchema) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if tables == nil {
		tables = []service.PrecreateTableInfo{}
	}
	writeJSON(w, http.StatusOK, tables)
}

func (s *Server) previewPrecreate(w http.ResponseWriter, r *http.Request, u *Claims) {
	var req struct {
		Schemas    []string `json:"schemas"`
		TargetDate string   `json:"target_date"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	plan, err := s.svc.PreviewPrecreate(r.Context(), u.Username, req.Schemas, req.TargetDate)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) listPrecreatePlans(w http.ResponseWriter, r *http.Request, u *Claims) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	plans, err := s.store.ListPrecreatePlans(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if plans == nil {
		plans = []model.PrecreatePlan{}
	}
	writeJSON(w, http.StatusOK, plans)
}

func (s *Server) getPrecreatePlan(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.store.GetPrecreatePlan(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "预创建计划不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) confirmPrecreate(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.svc.ConfirmPrecreate(r.Context(), id, u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) cancelPrecreate(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	plan, err := s.svc.CancelPrecreate(r.Context(), id, u.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) precreatePlanLogs(w http.ResponseWriter, r *http.Request, u *Claims) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的计划 ID")
		return
	}
	logs, err := s.store.ListPrecreatePlanLogs(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if logs == nil {
		logs = []model.ExecutionLog{}
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) metaPartitions(w http.ResponseWriter, r *http.Request, u *Claims) {
	schema := strings.TrimSpace(r.URL.Query().Get("schema"))
	table := strings.TrimSpace(r.URL.Query().Get("table"))
	if !identRe.MatchString(schema) || !identRe.MatchString(table) {
		writeErr(w, http.StatusBadRequest, "schema/table 参数不合法")
		return
	}
	meta, err := tidbmeta.Load(r.Context(), s.svc.DB, schema, table)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type partView struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Rows        int64  `json:"table_rows"`
		Ordinal     int    `json:"ordinal"`
	}
	parts := make([]partView, 0, len(meta.Partitions))
	for _, p := range meta.Partitions {
		parts = append(parts, partView{Name: p.Name, Description: p.Description, Rows: p.Rows, Ordinal: p.Ordinal})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"table_schema": schema, "table_name": table, "exists": meta.Exists, "partitioned": meta.Partitioned,
		"partition_method": meta.Method, "partition_expression": meta.Expression, "partitions": parts,
	})
}
