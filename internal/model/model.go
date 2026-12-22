package model

import (
	"time"
)

const (
	LevelSession = "session"
	LevelWeekly  = "weekly"
	LevelMonthly = "monthly"
)

var CanonicalLevels = []string{LevelSession, LevelWeekly, LevelMonthly}

// Period represents one quota window returned by Coding Plan.
type Period struct {
	Level          string
	Percent        float64
	ResetTimestamp int64
	ResetAt        *time.Time
}

// Plan describes the purchased subscription behind an account.
type Plan struct {
	Tier      string
	Status    string
	EndAt     time.Time
	AutoRenew bool
}

// Usage is a provider-neutral Coding Plan quota snapshot.
type Usage struct {
	Status    string
	UpdatedAt *time.Time
	Periods   []Period
}

// AccountUsage is the normalized snapshot for one configured account.
type AccountUsage struct {
	Account     string
	Status      string
	UpdatedAt   *time.Time
	Periods     []Period
	CollectedAt time.Time
	Error       string

	// Plan is optional: it stays nil when the provider does not expose
	// subscription details or when looking them up failed.
	Plan *Plan
	// PlanError explains a failed lookup. It never invalidates Periods.
	PlanError string
}

func (u AccountUsage) Period(level string) (Period, bool) {
	for _, period := range u.Periods {
		if period.Level == level {
			return period, true
		}
	}
	return Period{}, false
}
