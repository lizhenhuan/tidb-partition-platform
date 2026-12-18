package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	_ "github.com/go-sql-driver/mysql"
	"golang.org/x/crypto/bcrypt"

	"partition-platform/internal/api"
	"partition-platform/internal/scheduler"
	"partition-platform/internal/service"
	"partition-platform/internal/store"
)

const defaultTimezone = "Asia/Shanghai"

func defaultDSN(timezone string) string {
	return "root:root@tcp(192.168.2.1:4704)/?parseTime=true&loc=" + url.QueryEscape(timezone) + "&timeout=5s&readTimeout=60s&writeTimeout=60s"
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func loggingMiddleware(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		if len(r.URL.Path) >= 5 && r.URL.Path[:5] == "/api/" {
			log.Info("http request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration_ms", time.Since(start).Milliseconds())
		}
	})
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func runResetPassword(log *slog.Logger, loc *time.Location, dsnDefault string, args []string) {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: partition-platform reset-password <username> <new-password>")
		os.Exit(2)
	}
	username, password := args[0], args[1]
	db, err := sql.Open("mysql", envOr("TIDB_DSN", dsnDefault))
	if err != nil {
		log.Error("open db failed", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		log.Error("ping tidb failed", "error", err)
		os.Exit(1)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		log.Error("hash password failed", "error", err)
		os.Exit(1)
	}
	res, err := db.ExecContext(ctx,
		`UPDATE partition_admin.platform_user SET password_hash = ?, updated_at = ? WHERE username = ?`,
		string(hash), time.Now().In(loc), username)
	if err != nil {
		log.Error("update password failed", "error", err)
		os.Exit(1)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		log.Error("user not found", "username", username)
		os.Exit(1)
	}
	log.Info("password reset success", "username", username)
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	timezone := strings.TrimSpace(envOr("APP_TIMEZONE", defaultTimezone))
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		log.Error("invalid APP_TIMEZONE", "timezone", timezone, "error", err)
		os.Exit(1)
	}
	dsnDefault := defaultDSN(timezone)
	if len(os.Args) > 1 && os.Args[1] == "reset-password" {
		runResetPassword(log, loc, dsnDefault, os.Args[2:])
		return
	}

	dsn := envOr("TIDB_DSN", dsnDefault)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		log.Error("open db failed", "error", err)
		os.Exit(1)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	var pingErr error
	for i := 0; i < 10; i++ {
		if pingErr = db.PingContext(ctx); pingErr == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if pingErr != nil {
		log.Error("ping tidb failed", "error", pingErr)
		os.Exit(1)
	}

	st := store.New(db, loc)
	if err := st.EnsureSchema(ctx); err != nil {
		log.Error("ensure schema failed", "error", err)
		os.Exit(1)
	}
	if err := st.SeedUsers(ctx); err != nil {
		log.Error("seed users failed", "error", err)
		os.Exit(1)
	}
	cancel()

	svc := service.New(db, st, loc, log)
	sc := scheduler.New(svc, st, log, loc)
	if err := sc.Reload(context.Background()); err != nil {
		log.Error("load scheduler failed", "error", err)
	}
	srv := api.NewServer(svc, st, sc, log, loc)

	addr := envOr("ADDR", ":8080")
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           loggingMiddleware(log, srv.Handler()),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Info("server started", "addr", addr, "timezone", timezone)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Info("shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = httpServer.Shutdown(shutdownCtx)
}
