package report

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

func TestRenderPreservesNonLimitOrderAndEscapesUserText(t *testing.T) {
	location, _ := time.LoadLocation("Asia/Shanghai")
	renderer := NewRenderer(location, 90)
	generatedAt := time.Date(2026, 8, 24, 9, 0, 0, 0, location)
	nearReset := generatedAt.Add(30 * time.Minute)
	farReset := generatedAt.Add(24 * time.Hour)
	usages := []model.AccountUsage{
		{Account: "<high_*>", Periods: []model.Period{{Level: model.LevelSession, Percent: 90}, {Level: model.LevelMonthly, Percent: 90.1, ResetAt: &farReset}}},
		{Account: "normal", Periods: []model.Period{{Level: model.LevelWeekly, Percent: 20, ResetAt: &nearReset}}},
		{Account: "failed", Error: "AccessDenied <secret>"},
	}
	messages := renderer.Render(KindOnce, usages, generatedAt)
	if len(messages) != 1 {
		t.Fatalf("message count = %d", len(messages))
	}
	message := messages[0]
	highIndex := strings.Index(message, "&lt;high\\_\\*&gt;")
	normalIndex := strings.Index(message, "normal")
	failedIndex := strings.Index(message, "failed")
	if highIndex < 0 || normalIndex < highIndex || failedIndex < normalIndex {
		t.Fatalf("unexpected order or escaping:\n%s", message)
	}
	if !strings.Contains(message, `**90.1%**`) {
		t.Fatalf("high period not highlighted:\n%s", message)
	}
	if strings.Contains(message, `**90.0%**`) {
		t.Fatal("threshold must be strictly greater than 90")
	}
	if !strings.Contains(message, "- **&lt;high\\_\\*&gt;**：5 小时 90.0%，月 **90.1%** *(1d 0h 0m)*\n") {
		t.Fatalf("compact account summary missing:\n%s", message)
	}
	if strings.Contains(message, "⚠️") || strings.Contains(message, "**1. &lt;high") {
		t.Fatalf("warning icon or account index should not be rendered:\n%s", message)
	}
	if strings.Contains(message, "周期 已用") {
		t.Fatalf("format explanation should not be rendered:\n%s", message)
	}
	if strings.Contains(message, "周 20.0% *(") || strings.Contains(message, "\n  - ") {
		t.Fatalf("reset time should be hidden at or below the configured threshold:\n%s", message)
	}
	if strings.Contains(message, "| 账号 |") || strings.Contains(message, "无数据") || strings.Contains(message, "暂无活跃窗口") {
		t.Fatalf("report should omit table markup and empty-period placeholders:\n%s", message)
	}
}

func TestRenderAlertSeparatesNewHighAccountsFromDailyOrderedStatistics(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	generatedAt := time.Date(2026, 8, 25, 8, 29, 30, 0, time.UTC)
	soonReset := generatedAt.Add(24 * time.Hour)
	lateReset := generatedAt.Add(14 * 24 * time.Hour)
	usages := []model.AccountUsage{
		{Account: "limit-late", Periods: []model.Period{{Level: model.LevelMonthly, Percent: 100, ResetAt: &lateReset}}},
		{Account: "normal", Periods: []model.Period{{Level: model.LevelWeekly, Percent: 20}}},
		{Account: "new-high", Periods: []model.Period{{Level: model.LevelSession, Percent: 92}}},
		{Account: "limit-soon", Periods: []model.Period{{Level: model.LevelMonthly, Percent: 100, ResetAt: &soonReset}}},
	}

	messages := renderer.RenderAlert(usages, []string{"new-high", "new-high"}, generatedAt)
	if len(messages) != 1 {
		t.Fatalf("message count = %d", len(messages))
	}
	message := messages[0]
	highHeading := "## 当前检测到的高用量账号（1 个）"
	allHeading := "## 全部账号用量统计"
	highIndex := strings.Index(message, highHeading)
	allIndex := strings.Index(message, allHeading)
	if highIndex < 0 || allIndex <= highIndex {
		t.Fatalf("alert sections missing or out of order:\n%s", message)
	}
	if strings.Count(message, "new-high") != 2 {
		t.Fatalf("new high account must appear once in each section:\n%s", message)
	}
	if strings.Contains(message[highIndex:allIndex], "limit-soon") || strings.Contains(message[highIndex:allIndex], "normal") {
		t.Fatalf("high-usage section contains an account that did not trigger this alert:\n%s", message)
	}

	allStatistics := message[allIndex:]
	wantOrder := []string{"limit-soon", "limit-late", "normal", "new-high"}
	previous := -1
	for _, account := range wantOrder {
		index := strings.Index(allStatistics, account)
		if index <= previous {
			t.Fatalf("account %q is out of daily-report order:\n%s", account, message)
		}
		previous = index
	}
}

func TestRenderSortsReachedLimitByItsOwnReset(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	generatedAt := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)
	sessionSoon := generatedAt.Add(4 * time.Hour)
	twoDays := generatedAt.Add(2 * 24 * time.Hour)
	sixDays := generatedAt.Add(6 * 24 * time.Hour)
	fifteenDays := generatedAt.Add(15 * 24 * time.Hour)

	message := renderer.Render(KindOnce, []model.AccountUsage{
		{Account: "limit-fifteen-days-a", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 0, ResetAt: &sessionSoon},
			{Level: model.LevelWeekly, Percent: 0, ResetAt: &sixDays},
			{Level: model.LevelMonthly, Percent: 100, ResetAt: &fifteenDays},
		}},
		{Account: "limit-fifteen-days-b", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 0, ResetAt: &sessionSoon},
			{Level: model.LevelWeekly, Percent: 0, ResetAt: &sixDays},
			{Level: model.LevelMonthly, Percent: 100, ResetAt: &fifteenDays},
		}},
		{Account: "limit-two-days", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 0},
			{Level: model.LevelWeekly, Percent: 0, ResetAt: &sixDays},
			{Level: model.LevelMonthly, Percent: 100, ResetAt: &twoDays},
		}},
		{Account: "below-limit", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 0},
			{Level: model.LevelWeekly, Percent: 0, ResetAt: &sixDays},
			{Level: model.LevelMonthly, Percent: 98.8, ResetAt: &twoDays},
		}},
	}, generatedAt)[0]

	wantOrder := []string{"limit-two-days", "limit-fifteen-days-a", "limit-fifteen-days-b", "below-limit"}
	previous := -1
	for _, account := range wantOrder {
		index := strings.Index(message, account)
		if index <= previous {
			t.Fatalf("account %q is out of order:\n%s", account, message)
		}
		previous = index
	}
}

func TestRenderPutsReachedLimitBeforeNearerReset(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	generatedAt := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)
	nearReset := generatedAt.Add(30 * time.Minute)
	farReset := generatedAt.Add(15 * 24 * time.Hour)

	message := renderer.Render(KindOnce, []model.AccountUsage{
		{Account: "below-limit-near", Periods: []model.Period{{Level: model.LevelSession, Percent: 89.9, ResetAt: &nearReset}}},
		{Account: "reached-limit-far", Periods: []model.Period{{Level: model.LevelMonthly, Percent: 100, ResetAt: &farReset}}},
	}, generatedAt)[0]

	reachedIndex := strings.Index(message, "reached-limit-far")
	belowIndex := strings.Index(message, "below-limit-near")
	if reachedIndex < 0 || belowIndex < reachedIndex {
		t.Fatalf("account at 100%% must come first:\n%s", message)
	}
	if !strings.Contains(message, "月 **100.0%** *(15d 0h 0m)*") || strings.Contains(message, "(30m)") {
		t.Fatalf("reset time must only be shown above the configured threshold:\n%s", message)
	}
}

func TestRenderPreservesCollectionOrderWhenReachedLimitResetIsEqualOrMissing(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	generatedAt := time.Date(2026, 8, 24, 0, 0, 0, 0, time.UTC)
	reset := generatedAt.Add(24 * time.Hour)

	message := renderer.Render(KindOnce, []model.AccountUsage{
		{Account: "z-equal", Periods: []model.Period{{Level: model.LevelSession, Percent: 100, ResetAt: &reset}}},
		{Account: "a-equal", Periods: []model.Period{{Level: model.LevelWeekly, Percent: 100, ResetAt: &reset}}},
		{Account: "z-missing", Error: "query failed"},
		{Account: "a-missing"},
	}, generatedAt)[0]

	wantOrder := []string{"z-equal", "a-equal", "z-missing", "a-missing"}
	previous := -1
	for _, account := range wantOrder {
		index := strings.Index(message, account)
		if index <= previous {
			t.Fatalf("account %q is out of order:\n%s", account, message)
		}
		previous = index
	}
}

func TestRenderSplitsLargeReportAtAccountBoundaries(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	usages := make([]model.AccountUsage, 0, 80)
	for index := 0; index < 80; index++ {
		usages = append(usages, model.AccountUsage{
			Account: fmt.Sprintf("account-%03d", index),
			Periods: []model.Period{
				{Level: model.LevelSession, Percent: float64(index)},
				{Level: model.LevelWeekly, Percent: 1},
				{Level: model.LevelMonthly, Percent: 2},
			},
		})
	}
	messages := renderer.Render(KindDaily, usages, time.Now())
	if len(messages) < 2 {
		t.Fatalf("message count = %d, want multiple", len(messages))
	}
	combined := strings.Join(messages, "\n")
	for _, usage := range usages {
		if got := strings.Count(combined, usage.Account); got != 1 {
			t.Fatalf("account %s count = %d", usage.Account, got)
		}
	}
	for _, message := range messages {
		if len(message) > weComMarkdownLimit {
			t.Fatalf("message length = %d", len(message))
		}
		if strings.Contains(message, "| 账号 |") {
			t.Fatalf("message unexpectedly contains a markdown table:\n%s", message)
		}
	}
}

func TestRenderVerboseAppendsRemainingTimeToEveryPeriod(t *testing.T) {
	location, _ := time.LoadLocation("Asia/Shanghai")
	renderer := NewRenderer(location, 90)
	generatedAt := time.Date(2026, 9, 1, 12, 0, 0, 0, location)
	at := func(remaining time.Duration) *time.Time {
		resetAt := generatedAt.Add(remaining)
		return &resetAt
	}
	usages := []model.AccountUsage{
		{Account: "火山-3261", Periods: []model.Period{
			{Level: model.LevelMonthly, Percent: 49, ResetAt: at(37*time.Hour + 20*time.Minute)},
			{Level: model.LevelSession, Percent: 1.9, ResetAt: at(3*time.Hour + 15*time.Minute)},
			{Level: model.LevelWeekly, Percent: 49.1, ResetAt: at(13*time.Hour + 20*time.Minute)},
		}},
		{Account: "high", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 92, ResetAt: at(45 * time.Minute)},
			{Level: model.LevelMonthly, Percent: 10},
		}},
		{Account: "expired", Periods: []model.Period{{Level: model.LevelSession, Percent: 0, ResetAt: at(-time.Minute)}}},
		{Account: "empty"},
		{Account: "failed", Error: "AccessDenied"},
	}

	messages := renderer.RenderVerbose(KindOnce, usages, generatedAt)
	if len(messages) != 1 {
		t.Fatalf("message count = %d", len(messages))
	}
	want := "# Coding Plan 用量汇总\n" +
		"> 统计时间：2026-09-01 12:00:00 CST\n\n" +
		"- **火山-3261**：5 小时 1.9% *(3h 15m)*，周 49.1% *(13h 20m)*，月 49.0% *(1d 13h 20m)*\n" +
		"- **high**：5 小时 **92.0%** *(45m)*，月 10.0%\n" +
		"- **expired**：5 小时 0.0% *(已重置)*\n" +
		"- **empty**：暂无用量数据\n" +
		"- ❌ **failed**：查询失败（AccessDenied）"
	if messages[0] != want {
		t.Fatalf("verbose message =\n%s\nwant\n%s", messages[0], want)
	}
}

func TestRenderEscapesMarkdownAndFlattensNewlines(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	message := renderer.Render(KindOnce, []model.AccountUsage{{
		Account: "account*_one\nnext",
		Error:   "failed_[reason]\nmore",
	}}, time.Now())[0]
	if !strings.Contains(message, `account\*\_one next`) || !strings.Contains(message, `failed\_\[reason\] more`) {
		t.Fatalf("inline markdown was not escaped:\n%s", message)
	}
}

func TestRenderIgnoresNonCanonicalPeriods(t *testing.T) {
	renderer := NewRenderer(time.UTC, 90)
	message := renderer.Render(KindOnce, []model.AccountUsage{{
		Account: "mixed",
		Periods: []model.Period{
			{Level: model.LevelMonthly, Percent: 12},
			{Level: "mcp_monthly", Percent: 34},
		},
	}}, time.Now())[0]
	if !strings.Contains(message, "- **mixed**：月 12.0%") || strings.Contains(message, "34.0%") || strings.Contains(message, "MCP") {
		t.Fatalf("non-canonical period was rendered:\n%s", message)
	}
}

func TestFormatRemainingTime(t *testing.T) {
	tests := []struct {
		name      string
		remaining time.Duration
		want      string
	}{
		{name: "days", remaining: 24*time.Hour + 13*time.Hour + 20*time.Minute, want: "1d 13h 20m"},
		{name: "days keep zero hours", remaining: 2*24*time.Hour + 5*time.Minute, want: "2d 0h 5m"},
		{name: "hours", remaining: 3*time.Hour + 15*time.Minute, want: "3h 15m"},
		{name: "minutes", remaining: 30 * time.Minute, want: "30m"},
		{name: "round seconds up", remaining: 10 * time.Second, want: "1m"},
		{name: "expired", remaining: -time.Second, want: "已重置"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatRemainingTime(test.remaining); got != test.want {
				t.Fatalf("formatRemainingTime() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestRenderPlanExpiry(t *testing.T) {
	location, _ := time.LoadLocation("Asia/Shanghai")
	renderer := NewRenderer(location, 90)
	generatedAt := time.Date(2027, 1, 10, 9, 0, 0, 0, location)
	// UTC input must be shown as the date in the configured time zone.
	soon := time.Date(2027, 1, 14, 16, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		plan    *model.Plan
		concise string
		verbose string
	}{
		{name: "unknown"},
		{
			name:    "soon",
			plan:    &model.Plan{Tier: "Pro", Status: "Running", EndAt: soon},
			concise: "；**套餐 2027-01-15 到期，未开自动续费** *(4d 15h 0m)*",
			verbose: "；*Pro · 2027-01-15 到期*",
		},
		{
			name:    "soon with auto renew",
			plan:    &model.Plan{Tier: "Pro", Status: "Running", EndAt: soon, AutoRenew: true},
			verbose: "；*Pro · 2027-01-15 到期（自动续费）*",
		},
		{
			name:    "exactly seven days",
			plan:    &model.Plan{EndAt: generatedAt.Add(planExpiryNotice)},
			concise: "；**套餐 2027-01-17 到期，未开自动续费** *(7d 0h 0m)*",
			verbose: "；*2027-01-17 到期*",
		},
		{
			name:    "later",
			plan:    &model.Plan{Tier: "Lite", EndAt: generatedAt.Add(planExpiryNotice + time.Minute)},
			verbose: "；*Lite · 2027-01-17 到期*",
		},
		{
			name:    "expired",
			plan:    &model.Plan{Tier: "Lite", Status: "Expired", EndAt: generatedAt.Add(-24 * time.Hour)},
			concise: "；**套餐已于 2027-01-09 到期**",
			verbose: "；*Lite · 2027-01-09 已到期*",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			usages := []model.AccountUsage{{Account: "a", Periods: []model.Period{{Level: model.LevelMonthly, Percent: 10}}, Plan: test.plan}}
			prefix := "- **a**：月 10.0%"
			if got := renderer.Render(KindDaily, usages, generatedAt)[0]; !strings.HasSuffix(got, prefix+test.concise) {
				t.Errorf("concise report =\n%s\nwant suffix %q", got, prefix+test.concise)
			}
			if got := renderer.RenderVerbose(KindOnce, usages, generatedAt)[0]; !strings.HasSuffix(got, prefix+test.verbose) {
				t.Errorf("verbose report =\n%s\nwant suffix %q", got, prefix+test.verbose)
			}
		})
	}
}
