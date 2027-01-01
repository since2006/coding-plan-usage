package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

func TestStoreSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	store := NewStore(path)
	value := New()
	value.LastDailySlot = "2026-08-24T18:00"
	value.Alerts["key"] = AlertRecord{Account: "a", Level: model.LevelWeekly, ResetTimestamp: 123, NotifiedAt: time.Unix(1, 0)}
	if err := store.Save(value); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.LastDailySlot != value.LastDailySlot || loaded.Alerts["key"].Account != "a" {
		t.Fatalf("loaded = %+v", loaded)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
}

func TestAlertDedupByResetWindowAndNoResetRearm(t *testing.T) {
	now := time.Date(2026, 8, 24, 9, 0, 0, 0, time.UTC)
	value := New()
	usage := model.AccountUsage{ID: "a", Account: "a", Periods: []model.Period{
		{Level: model.LevelWeekly, Percent: 91, ResetTimestamp: now.Add(24 * time.Hour).Unix()},
		{Level: model.LevelSession, Percent: 95, ResetTimestamp: -1},
	}}
	if got := len(NewHighPeriods(value, []model.AccountUsage{usage}, 90)); got != 2 {
		t.Fatalf("new alerts = %d, want 2", got)
	}
	MarkHighPeriods(&value, []model.AccountUsage{usage}, 90, now)
	if got := len(NewHighPeriods(value, []model.AccountUsage{usage}, 90)); got != 0 {
		t.Fatalf("new alerts after mark = %d", got)
	}

	usage.Periods[0].ResetTimestamp = now.Add(7 * 24 * time.Hour).Unix()
	usage.Periods[1].Percent = 20
	if !RearmAndPrune(&value, []model.AccountUsage{usage}, 90, now) {
		t.Fatal("expected no-reset rearm to change state")
	}
	alerts := NewHighPeriods(value, []model.AccountUsage{usage}, 90)
	if len(alerts) != 1 || alerts[0].Level != model.LevelWeekly {
		t.Fatalf("alerts = %+v", alerts)
	}

	usage.Periods[1].Percent = 95
	alerts = NewHighPeriods(value, []model.AccountUsage{usage}, 90)
	if len(alerts) != 2 {
		t.Fatalf("alerts after no-reset rearm = %+v", alerts)
	}
}

func TestAlertDedupToleratesResetDrift(t *testing.T) {
	now := time.Date(2026, 8, 24, 9, 0, 0, 0, time.UTC)
	reset := now.Add(3 * time.Hour)
	value := New()
	usageAt := func(account, level string, resetAt time.Time) []model.AccountUsage {
		return []model.AccountUsage{{ID: account, Account: account, Periods: []model.Period{{Level: level, Percent: 95, ResetTimestamp: resetAt.Unix()}}}}
	}
	MarkHighPeriods(&value, usageAt("a", model.LevelSession, reset), 90, now)
	for _, test := range []struct {
		name   string
		usages []model.AccountUsage
		want   int
	}{
		{"later by seconds", usageAt("a", model.LevelSession, reset.Add(3*time.Second)), 0},
		{"earlier by seconds", usageAt("a", model.LevelSession, reset.Add(-3*time.Second)), 0},
		{"next window", usageAt("a", model.LevelSession, reset.Add(5*time.Hour)), 1},
		{"other level", usageAt("a", model.LevelWeekly, reset.Add(time.Second)), 1},
		{"other account", usageAt("b", model.LevelSession, reset.Add(time.Second)), 1},
	} {
		if got := len(NewHighPeriods(value, test.usages, 90)); got != test.want {
			t.Errorf("%s: new alerts = %d, want %d", test.name, got, test.want)
		}
	}
}

func TestAlertDedupFollowsRenamedAccounts(t *testing.T) {
	now := time.Date(2026, 8, 24, 9, 0, 0, 0, time.UTC)
	value := New()
	usageOf := func(id, name string, resetAt time.Time) []model.AccountUsage {
		return []model.AccountUsage{{ID: id, Account: name, Periods: []model.Period{{Level: model.LevelWeekly, Percent: 95, ResetTimestamp: resetAt.Unix()}}}}
	}
	MarkHighPeriods(&value, usageOf("id-1", "old", now), 90, now)
	for _, resetAt := range []time.Time{now, now.Add(time.Second)} {
		if got := NewHighPeriods(value, usageOf("id-1", "new", resetAt), 90); len(got) != 0 {
			t.Errorf("the renamed account is alerted again: %+v", got)
		}
		if got := NewHighPeriods(value, usageOf("id-2", "old", resetAt), 90); len(got) != 1 {
			t.Errorf("alerts of another account = %+v", got)
		}
	}
}
