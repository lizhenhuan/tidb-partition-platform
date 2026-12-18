package scheduler

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"partition-platform/internal/model"
	"partition-platform/internal/service"
	"partition-platform/internal/store"
)

type Scheduler struct {
	svc   *service.Service
	store *store.Store
	log   *slog.Logger
	loc   *time.Location

	mu      sync.Mutex
	cron    *cron.Cron
	current model.ScheduleConfig
	parser  cron.Parser
}

func New(svc *service.Service, st *store.Store, log *slog.Logger, loc *time.Location) *Scheduler {
	return &Scheduler{
		svc:    svc,
		store:  st,
		log:    log,
		loc:    loc,
		parser: cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow),
	}
}

func ValidateCron(expr string) error {
	_, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(expr)
	return err
}

func (s *Scheduler) Reload(ctx context.Context) error {
	sc, err := s.store.GetSchedule(ctx)
	if err != nil {
		return err
	}
	timezone := s.loc.String()
	if sc.Timezone != timezone {
		if err := s.store.SetScheduleTimezone(ctx, timezone); err != nil {
			return err
		}
		sc.Timezone = timezone
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cron != nil {
		s.cron.Stop()
		s.cron = nil
	}
	s.current = *sc
	if !sc.Enabled {
		s.log.Info("scheduler disabled")
		return nil
	}
	c := cron.New(cron.WithLocation(s.loc))
	if _, err := c.AddFunc(sc.CronExpr, func() {
		s.log.Info("scheduled run triggered", "cron", sc.CronExpr, "mode", sc.Mode)
		mode := s.CurrentMode()
		if _, err := s.svc.RunScheduled(context.Background(), mode); err != nil {
			s.log.Error("scheduled run failed", "mode", mode, "error", err)
		}
	}); err != nil {
		return err
	}
	c.Start()
	s.cron = c
	s.log.Info("scheduler started", "cron", sc.CronExpr, "mode", sc.Mode, "timezone", sc.Timezone, "next_run", s.nextRunLocked())
	return nil
}

func (s *Scheduler) CurrentMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current.Mode
}

func (s *Scheduler) Current() model.ScheduleConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.current
	out.NextRun = s.nextRunLocked()
	return out
}

func (s *Scheduler) nextRunLocked() string {
	if !s.current.Enabled {
		return ""
	}
	sched, err := s.parser.Parse(s.current.CronExpr)
	if err != nil {
		return ""
	}
	next := sched.Next(time.Now().In(s.loc))
	if next.IsZero() {
		return ""
	}
	return next.Format(store.TimeLayout)
}

func (s *Scheduler) TriggerNow(ctx context.Context) (*model.Plan, error) {
	mode := s.CurrentMode()
	return s.svc.RunScheduled(ctx, mode)
}
