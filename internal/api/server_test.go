package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	l, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		loc:     l,
		secret:  []byte("test-secret"),
		appName: defaultAppName,
	}
}

func testToken(t *testing.T, role string) string {
	t.Helper()
	return signToken([]byte("test-secret"), Claims{
		UID: 1, Username: role, Role: role, DisplayName: role, Exp: time.Now().Add(time.Hour).Unix(),
	})
}

func requestWithCookie(method, target, token string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	if token != "" {
		r.AddCookie(&http.Cookie{Name: cookieName, Value: token})
	}
	return r
}

func TestListConfigsRejectsInvalidPagingParams(t *testing.T) {
	s := testServer(t)
	h := s.Handler()
	cases := []string{
		"/api/configs?page=0&page_size=20",
		"/api/configs?page=abc&page_size=20",
		"/api/configs?page=1&page_size=0",
		"/api/configs?page=1&page_size=9999",
		"/api/configs?page=1&page_size=abc",
	}
	for _, target := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, requestWithCookie(http.MethodGet, target, testToken(t, "viewer")))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400, body=%s", target, rec.Code, rec.Body.String())
		}
	}
}

func TestHealthEndpoint(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" {
		t.Fatalf("unexpected body: %v", body)
	}
	if txt, _ := body["time"].(string); len(txt) != len("2006-01-02 15:04:05") {
		t.Fatalf("unexpected time: %q", txt)
	}
}

func TestAuthMiddleware(t *testing.T) {
	s := testServer(t)
	called := false
	next := func(w http.ResponseWriter, r *http.Request, u *Claims) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}
	protected := s.auth("operator", next)

	cases := []struct {
		name   string
		token  string
		status int
		allow  bool
	}{
		{name: "missing cookie", token: "", status: http.StatusUnauthorized},
		{name: "bad token", token: "bad.token", status: http.StatusUnauthorized},
		{name: "expired token", token: signToken(s.secret, Claims{Role: "admin", Exp: time.Now().Add(-time.Minute).Unix()}), status: http.StatusUnauthorized},
		{name: "viewer forbidden", token: testToken(t, "viewer"), status: http.StatusForbidden},
		{name: "unknown role forbidden", token: testToken(t, "guest"), status: http.StatusForbidden},
		{name: "operator allowed", token: testToken(t, "operator"), status: http.StatusNoContent, allow: true},
		{name: "admin allowed", token: testToken(t, "admin"), status: http.StatusNoContent, allow: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			rec := httptest.NewRecorder()
			protected(rec, requestWithCookie(http.MethodGet, "/api/test", tc.token))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, tc.status, rec.Body.String())
			}
			if called != tc.allow {
				t.Fatalf("handler called = %v, want %v", called, tc.allow)
			}
		})
	}
}

func TestRoutesEnforceRBACBeforeHandlers(t *testing.T) {
	s := testServer(t)
	h := s.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodGet, "/api/me", testToken(t, "viewer")))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"role":"viewer"`) {
		t.Fatalf("viewer /api/me failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodPost, "/api/configs", testToken(t, "viewer")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer creating config must be forbidden: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodPost, "/api/plans/preview", testToken(t, "viewer")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer previewing plan must be forbidden: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodPost, "/api/plans/1/items/2/execute", testToken(t, "viewer")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer executing plan item must be forbidden: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodPost, "/api/precreate/plans/preview", testToken(t, "viewer")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer previewing precreate plan must be forbidden: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, requestWithCookie(http.MethodPost, "/api/precreate/plans/1/confirm", testToken(t, "viewer")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer confirming precreate plan must be forbidden: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/overview", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous overview must be unauthorized: %d", rec.Code)
	}
}

func TestPrecreateSchemaTablesRequiresAuth(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/precreate/schemas/db1/tables", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous schema tables must be unauthorized: %d", rec.Code)
	}
}

func TestPrecreateSchemaTablesRejectsInvalidIdentifier(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, requestWithCookie(http.MethodGet, "/api/precreate/schemas/bad-name/tables", testToken(t, "viewer")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestMetaPartitionsRejectsInvalidIdentifiers(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/meta/partitions?schema=bad-name&table=t1", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: testToken(t, "viewer")})
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestIndexRendersEscapedAppName(t *testing.T) {
	s := testServer(t)
	s.appName = `<b>平台</b>&`
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "{{APP_NAME}}") {
		t.Fatal("placeholder was not replaced")
	}
	if strings.Contains(body, `<b>平台</b>&`) {
		t.Fatal("app name must be HTML escaped")
	}
	if !strings.Contains(body, "&lt;b&gt;平台&lt;/b&gt;&amp;") {
		t.Fatalf("escaped app name missing")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected cache control: %q", rec.Header().Get("Cache-Control"))
	}
}

func TestLogoutClearsSessionCookie(t *testing.T) {
	s := testServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/logout", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != cookieName || cookies[0].Value != "" {
		t.Fatalf("unexpected cookies: %+v", cookies)
	}
}

func TestDecodeJSON(t *testing.T) {
	var dst struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"}`)), &dst); err != nil || dst.Name != "a" {
		t.Fatalf("valid decode failed: %+v %v", dst, err)
	}
	dst.Name = ""
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader("")), &dst); err != nil || dst.Name != "" {
		t.Fatalf("empty body must be allowed: %+v %v", dst, err)
	}
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{bad")), &dst); err == nil {
		t.Fatal("invalid json must fail")
	}
}

func TestHasNonASCIIAndIdentRe(t *testing.T) {
	if hasNonASCII("") || hasNonASCII("abc_123") || !hasNonASCII("中文") || !hasNonASCII("aé") {
		t.Fatal("hasNonASCII mismatch")
	}
	valid := []string{"db1", "table_name", "a$b", strings.Repeat("a", 64)}
	for _, v := range valid {
		if !identRe.MatchString(v) {
			t.Fatalf("identRe should accept %q", v)
		}
	}
	invalid := []string{"", "a-b", "a b", "中文", "a`b", strings.Repeat("a", 65)}
	for _, v := range invalid {
		if identRe.MatchString(v) {
			t.Fatalf("identRe should reject %q", v)
		}
	}
}

func TestValidateConfigReqRejectsInvalidRequests(t *testing.T) {
	s := testServer(t)
	valid := func() configRequest {
		return configRequest{TableSchema: "db", TableName: "t", PartitionRetentionDays: 30, TimeKind: "auto", MaxDropPerRun: 100}
	}
	cases := []struct {
		name string
		edit func(*configRequest)
		want string
	}{
		{name: "bad schema", edit: func(r *configRequest) { r.TableSchema = "bad-name" }, want: "库名/表名格式不合法"},
		{name: "bad table", edit: func(r *configRequest) { r.TableName = "" }, want: "库名/表名格式不合法"},
		{name: "retention too low", edit: func(r *configRequest) { r.PartitionRetentionDays = 0 }, want: "保留天数"},
		{name: "retention too high", edit: func(r *configRequest) { r.PartitionRetentionDays = 36501 }, want: "保留天数"},
		{name: "bad time kind", edit: func(r *configRequest) { r.TimeKind = "iso" }, want: "不支持的 time_kind"},
		{name: "bad max drop", edit: func(r *configRequest) { r.MaxDropPerRun = -1 }, want: "单次最大删除分区数"},
		{name: "max drop too high", edit: func(r *configRequest) { r.MaxDropPerRun = 10001 }, want: "单次最大删除分区数"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid()
			tc.edit(&req)
			err := s.validateConfigReq(httptest.NewRequest(http.MethodPost, "/api/configs", nil), &req)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestWriteErrFormat(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, http.StatusTeapot, "boom")
	if rec.Code != http.StatusTeapot || !strings.Contains(rec.Body.String(), `"error":"boom"`) {
		t.Fatalf("unexpected response: %d %s", rec.Code, rec.Body.String())
	}
}
