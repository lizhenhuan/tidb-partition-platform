package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDefaultDSN(t *testing.T) {
	dsn := defaultDSN("Asia/Shanghai")
	for _, want := range []string{"parseTime=true", "loc=Asia%2FShanghai", "timeout=5s", "readTimeout=60s", "writeTimeout=60s"} {
		if !strings.Contains(dsn, want) {
			t.Fatalf("dsn %q missing %q", dsn, want)
		}
	}
	if got := defaultDSN("America/New_York"); !strings.Contains(got, "loc=America%2FNew_York") {
		t.Fatalf("timezone not escaped: %q", got)
	}
}

func TestEnvOr(t *testing.T) {
	t.Setenv("PP_TEST_EMPTY", "")
	if got := envOr("PP_TEST_EMPTY", "fallback"); got != "fallback" {
		t.Fatalf("empty env must use default, got %q", got)
	}
	t.Setenv("PP_TEST_VALUE", "custom")
	if got := envOr("PP_TEST_VALUE", "fallback"); got != "custom" {
		t.Fatalf("set env must win, got %q", got)
	}
}

func TestStatusRecorderAndLoggingMiddleware(t *testing.T) {
	rec := &statusRecorder{ResponseWriter: httptest.NewRecorder(), status: 200}
	rec.WriteHeader(http.StatusTeapot)
	if rec.status != http.StatusTeapot {
		t.Fatalf("status = %d", rec.status)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := loggingMiddleware(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))
	out := httptest.NewRecorder()
	h.ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/api/configs", nil))
	if out.Code != http.StatusCreated || out.Body.String() != "ok" {
		t.Fatalf("middleware altered response: %d %q", out.Code, out.Body.String())
	}
}
