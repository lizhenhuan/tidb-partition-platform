package scheduler

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"partition-platform/internal/model"
	"partition-platform/internal/store"
)

func TestValidateCron(t *testing.T) {
	valid := []string{"0 2 * * *", "*/5 * * * *", "30 3 15 * *", "0 2 * * 1-5", "0 0 1 1 *"}
	for _, expr := range valid {
		if err := ValidateCron(expr); err != nil {
			t.Fatalf("ValidateCron(%q) unexpected error: %v", expr, err)
		}
	}
	invalid := []string{"", "* * *", "* * * *", "60 * * * *", "0 25 * * *", "not a cron", "@daily"}
	for _, expr := range invalid {
		if err := ValidateCron(expr); err == nil {
			t.Fatalf("ValidateCron(%q) expected error", expr)
		}
	}
}

func TestSchedulerCurrentAndNextRun(t *testing.T) {
	l, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	s := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), l)

	cur := s.Current()
	if cur.Enabled || cur.NextRun != "" || s.CurrentMode() != "" {
		t.Fatalf("unexpected zero scheduler state: %+v mode=%q", cur, s.CurrentMode())
	}

	s.current = model.ScheduleConfig{CronExpr: "0 2 * * *", Mode: "approve", Enabled: true}
	cur = s.Current()
	if cur.Mode != "approve" || s.CurrentMode() != "approve" {
		t.Fatalf("unexpected mode: %+v", cur)
	}
	next, err := time.ParseInLocation(store.TimeLayout, cur.NextRun, l)
	if err != nil {
		t.Fatalf("next run %q not parseable: %v", cur.NextRun, err)
	}
	if next.Hour() != 2 || next.Minute() != 0 || next.Second() != 0 {
		t.Fatalf("next run does not match cron: %s", cur.NextRun)
	}
	if !next.After(time.Now().In(l)) {
		t.Fatalf("next run must be in the future: %s", cur.NextRun)
	}

	s.current.Enabled = false
	if got := s.Current(); got.NextRun != "" {
		t.Fatalf("disabled scheduler must not report next run: %q", got.NextRun)
	}
}
