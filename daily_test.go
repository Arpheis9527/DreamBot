package main

import (
	"testing"
	"time"
)

func TestNextDailyAt(t *testing.T) {
	loc := shanghaiLoc
	mk := func(h, m int) time.Time { return time.Date(2026, 11, 25, h, m, 0, 0, loc) }

	cases := []struct {
		name string
		now  time.Time
		at   string
		want time.Time
	}{
		{"before", mk(0, 30), "01:00", mk(1, 0)},
		{"at exact", mk(1, 0), "01:00", mk(1, 0).Add(24 * time.Hour)},
		{"after", mk(15, 4), "01:00", mk(1, 0).Add(24 * time.Hour)},
		{"bad format falls back to 01:00", mk(2, 0), "abc", mk(1, 0).Add(24 * time.Hour)},
	}
	for _, c := range cases {
		got := nextDailyAt(c.at, c.now)
		if !got.Equal(c.want) {
			t.Errorf("%s: nextDailyAt(%q,%s)=%s want %s", c.name, c.at, c.now.Format("15:04"), got.Format("2006-01-02 15:04"), c.want.Format("2006-01-02 15:04"))
		}
	}
}

func TestCatchUpTime(t *testing.T) {
	loc := shanghaiLoc
	at := func(h, m int) time.Time { return time.Date(2026, 11, 25, h, m, 0, 0, loc) }

	if _, ok := catchUpTime("01:00", at(0, 30)); ok {
		t.Error("00:30 should not catch up before 01:00")
	}
	if _, ok := catchUpTime("01:00", at(1, 1)); ok {
		t.Error("01:01 should still be inside the 90s grace window")
	}
	if _, ok := catchUpTime("01:00", at(1, 2)); !ok {
		t.Error("01:02 should catch up")
	}
	if _, ok := catchUpTime("01:00", at(15, 0)); !ok {
		t.Error("15:00 should catch up")
	}
}

func TestTodayKeyUsesShanghai(t *testing.T) {
	// UTC 2026-11-24 16:30 = 上海 2026-11-25 00:30
	utc := time.Date(2026, 11, 24, 16, 30, 0, 0, time.UTC)
	if got := todayKey(utc.In(shanghaiLoc)); got != "2026-11-25" {
		t.Fatalf("todayKey=%s want 2026-11-25", got)
	}
}

func TestParseDailyAtInvalid(t *testing.T) {
	for _, bad := range []string{"", "abc", "25:00", "01:99"} {
		if _, _, err := parseDailyAt(bad); err == nil {
			t.Errorf("parseDailyAt(%q) should fail", bad)
		}
	}
	for _, ok := range []string{"00:00", "01:00", "23:59"} {
		if _, _, err := parseDailyAt(ok); err != nil {
			t.Errorf("parseDailyAt(%q) unexpected error: %v", ok, err)
		}
	}
}
