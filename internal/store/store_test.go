package store

import (
	"database/sql"
	"testing"
	"time"
)

func TestEscapeLikeKeyword(t *testing.T) {
	cases := map[string]string{
		"abc":     "abc",
		"a%b_c!d": "a!%b!_c!!d",
		"":        "",
	}
	for in, want := range cases {
		if got := escapeLikeKeyword(in); got != want {
			t.Fatalf("escapeLikeKeyword(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConfigFilterClause(t *testing.T) {
	if clause, args := configFilterClause("", ""); clause != "" || len(args) != 0 {
		t.Fatalf("empty filter = %q %v", clause, args)
	}
	clause, args := configFilterClause("cy3_nwm", "Way%Bill")
	if clause != " WHERE table_schema = ? AND LOWER(table_name) LIKE ? ESCAPE '!'" {
		t.Fatalf("clause = %q", clause)
	}
	if len(args) != 2 || args[0] != "cy3_nwm" || args[1] != "%way!%bill%" {
		t.Fatalf("args = %#v", args)
	}
	clause, args = configFilterClause("", "OMS_WAYBILL")
	if clause != " WHERE LOWER(table_name) LIKE ? ESCAPE '!'" {
		t.Fatalf("table-only clause = %q", clause)
	}
	if len(args) != 1 || args[0] != "%oms!_waybill%" {
		t.Fatalf("table-only args = %#v", args)
	}
}

func TestStoreTimeFormatting(t *testing.T) {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{Loc: sh}
	utc := time.Date(2026, 12, 17, 16, 30, 45, 0, time.UTC)
	if got := s.Format(utc); got != "2026-12-18 00:30:45" {
		t.Fatalf("Format = %q", got)
	}
	if got := s.FormatNull(sql.NullTime{}); got != "" {
		t.Fatalf("invalid NullTime = %q", got)
	}
	if got := s.FormatNull(sql.NullTime{Time: utc, Valid: true}); got != "2026-12-18 00:30:45" {
		t.Fatalf("valid NullTime = %q", got)
	}
	now := s.Now()
	if now.Location().String() != sh.String() {
		t.Fatalf("Now location = %s", now.Location())
	}
}

func TestNullableTime(t *testing.T) {
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	if got := nullableTime("", sh); got != nil {
		t.Fatalf("empty should be nil, got %v", got)
	}
	if got := nullableTime("bad", sh); got != nil {
		t.Fatalf("invalid should be nil, got %v", got)
	}
	got := nullableTime("2026-12-18 00:30:45", sh)
	tm, ok := got.(time.Time)
	if !ok {
		t.Fatalf("expected time.Time, got %T", got)
	}
	want := time.Date(2026, 12, 18, 0, 30, 45, 0, sh)
	if !tm.Equal(want) {
		t.Fatalf("parsed time = %v, want %v", tm, want)
	}
}
