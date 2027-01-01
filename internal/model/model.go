package model

import (
	"fmt"
	"time"
)

const (
	LevelSession = "session"
	LevelWeekly  = "weekly"
	LevelMonthly = "monthly"
)

var levelLabels = map[string]string{
	LevelSession: "5 小时",
	LevelWeekly:  "周",
	LevelMonthly: "月",
}

// LevelLabel is the name of a quota window shown to people.
func LevelLabel(level string) string { return levelLabels[level] }

func FormatPercent(percent float64) string { return fmt.Sprintf("%.1f%%", percent) }

var CanonicalLevels = []string{LevelSession, LevelWeekly, LevelMonthly}

// Period represents one quota window returned by Coding Plan.
type Period struct {
	Level          string
	Percent        float64
	ResetTimestamp int64
	ResetAt        *time.Time
}

const (
	PlanStatusExpired = "Expired"
	// PlanExpiryNotice is how long before its end a plan counts as expiring soon.
	PlanExpiryNotice = 7 * 24 * time.Hour
)

// Plan describes the purchased subscription behind an account.
type Plan struct {
	Tier      string
	Status    string
	EndAt     time.Time
	AutoRenew bool
	// PlatformID 是平台上的账号 ID，只有智谱随套餐返回。
	PlatformID string
}

// Invoice summarizes how much of an account's spending can still be invoiced.
// Amounts are in cents (分) so that totals stay exact.
type Invoice struct {
	AvailableCents int64
	IssuedCents    int64
	FrozenCents    int64
	InProgress     bool
	// PlatformID 是平台上的账号 ID，只有火山随开票信息返回。
	PlatformID string
}

// AccountDetail holds the slowly changing account data shown on the accounts
// page. Plan and Invoice are looked up independently: either may be nil, with
// the matching error set when its lookup failed.
type AccountDetail struct {
	ID       string
	Account  string
	Provider string
	// PlatformID 是平台上的账号 ID，没有查到时为空。
	PlatformID string

	Plan      *Plan
	PlanError string

	Invoice      *Invoice
	InvoiceError string
}

// Usage is a provider-neutral Coding Plan quota snapshot.
type Usage struct {
	Status    string
	UpdatedAt *time.Time
	Periods   []Period
}

// AccountUsage is the normalized snapshot for one account.
type AccountUsage struct {
	// ID links stored data to the account. Account is its current name.
	ID          string
	Account     string
	Provider    string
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

	// PlatformID 是平台上的账号 ID，只在保存账号后的那次查询里填写。
	PlatformID string
}

// UsageSample is one recorded reading of a quota window. ResetAt is zero when
// the provider reported no reset time.
type UsageSample struct {
	At      time.Time
	Percent float64
	ResetAt time.Time
}

// UsageSeries holds the samples of one account in time order. It is never empty.
type UsageSeries struct {
	Account  string
	Provider string
	Samples  []UsageSample
}

func (u AccountUsage) Period(level string) (Period, bool) {
	for _, period := range u.Periods {
		if period.Level == level {
			return period, true
		}
	}
	return Period{}, false
}
