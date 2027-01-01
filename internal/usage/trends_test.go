package usage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

var trendsNow = time.Date(2027, 1, 8, 4, 0, 0, 0, time.UTC)

// samples returns one reading per interval, the last one at trendsNow.
func samples(interval time.Duration, resetAt time.Time, percents ...float64) []model.UsageSample {
	result := make([]model.UsageSample, len(percents))
	for index, percent := range percents {
		result[index] = model.UsageSample{At: trendsNow.Add(time.Duration(index-len(percents)+1) * interval), Percent: percent, ResetAt: resetAt}
	}
	return result
}

func getTrends(t *testing.T, query string, history History) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := NewTrendsHandler(TrendsOptions{
		History:      history,
		PollInterval: 10 * time.Minute,
		Threshold:    90,
		Location:     time.FixedZone("CST", 8*60*60),
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:          func() time.Time { return trendsNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, TrendsPath+query, nil))
	return response
}

func TestTrendsPage(t *testing.T) {
	reset := trendsNow.Add(48 * time.Hour)
	history := []model.UsageSeries{
		{Account: "idle", Provider: model.ProviderZhipu, Samples: samples(12*time.Hour, reset, 10, 10, 10)},
		{Account: "<busy>", Provider: model.ProviderVolcengine, Samples: samples(12*time.Hour, reset, 0, 30, 60)},
		{Account: "full", Provider: model.ProviderChatGPT, Samples: samples(12*time.Hour, reset, 95, 100, 100)},
		{Account: "new", Provider: model.ProviderZhipu, Samples: samples(time.Hour, reset, 1, 50)},
	}
	response := getTrends(t, "", func(_ context.Context, level string, since time.Time) ([]model.UsageSeries, error) {
		if level != model.LevelWeekly || !since.Equal(trendsNow.Add(-7*24*time.Hour)) {
			t.Errorf("level = %q, since = %v", level, since)
		}
		return history, nil
	})
	body := response.Body.String()
	// busy 每天用 60%，剩余 40% 在 16 小时后用完，也就是北京时间次日 04:00。
	for _, want := range []string{"2 个账号", "&lt;busy&gt;", "约 01-09 04 时用完", "已用完", "约用到 10%", "60.0%", "01-07 12:00 至 01-08 12:00", "90% 预警线"} {
		if response.Code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("status = %d, body does not contain %q", response.Code, want)
		}
	}
	order := []int{strings.Index(body, "full"), strings.Index(body, "&lt;busy&gt;"), strings.Index(body, "new"), strings.Index(body, "idle")}
	for index := 1; index < len(order); index++ {
		if order[index-1] >= order[index] {
			t.Errorf("accounts are in the wrong order: %v", order)
		}
	}

	// 浏览器只执行与哈希一致的脚本。
	script := regexp.MustCompile(`(?s)<script>(.*)</script>`).FindStringSubmatch(body)
	if len(script) != 2 {
		t.Fatal("the page has no script")
	}
	sum := sha256.Sum256([]byte(script[1]))
	if policy := response.Header().Get("Content-Security-Policy"); !strings.Contains(policy, "script-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
		t.Errorf("Content-Security-Policy = %q", policy)
	}
}

func TestTrendsForecastsOnlyLongWindows(t *testing.T) {
	history := func(context.Context, string, time.Time) ([]model.UsageSeries, error) {
		return []model.UsageSeries{{Account: "a", Provider: model.ProviderZhipu, Samples: samples(12*time.Hour, trendsNow.Add(time.Hour), 0, 50, 99)}}, nil
	}
	if body := getTrends(t, "?level=session&range=30d", history).Body.String(); strings.Contains(body, "重置前") || !strings.Contains(body, "99.0%") {
		t.Error("the session window must not be forecast")
	}
}

func TestTrendsHandlesMissingHistoryAndBadRequests(t *testing.T) {
	empty := func(context.Context, string, time.Time) ([]model.UsageSeries, error) { return nil, nil }
	if response := getTrends(t, "?level=monthly", empty); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "没有月额度的记录") {
		t.Errorf("status = %d, body = %s", response.Code, response.Body)
	}
	for _, query := range []string{"?level=daily", "?range=1y"} {
		if response := getTrends(t, query, empty); response.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", query, response.Code)
		}
	}
	broken := func(context.Context, string, time.Time) ([]model.UsageSeries, error) {
		return nil, errors.New("database is locked")
	}
	if response := getTrends(t, "", broken); response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "locked") {
		t.Errorf("status = %d, body = %s", response.Code, response.Body)
	}
}

func TestAnalyzeCountsUsageAcrossResets(t *testing.T) {
	reset, next := trendsNow.Add(-12*time.Hour), trendsNow.Add(7*24*time.Hour)
	series := samples(6*time.Hour, next, 40, 70, 70, 5, 20)
	series[0].ResetAt, series[1].ResetAt = reset, reset
	series[2].ResetAt = reset // 已到重置时间，但平台还没有切换周期
	got := analyze(model.UsageSeries{Samples: series}, trendsNow, true)
	// 30（重置前）+ 5 + 15（重置后），共 24 小时。
	if math.Abs(got.daily-50) > 1e-9 || got.peak != 70 || !got.runsOut() {
		t.Errorf("trend = %+v", got)
	}

	// 同一个周期里数值小幅回落不是重置。
	got = analyze(model.UsageSeries{Samples: samples(12*time.Hour, next, 40, 39.9, 41)}, trendsNow, true)
	if math.Abs(got.daily-1.1) > 1e-9 || math.Abs(got.atReset-48.7) > 1e-9 || got.runsOut() {
		t.Errorf("trend = %+v", got)
	}

	if got = analyze(model.UsageSeries{Samples: samples(time.Hour, next, 1, 50)}, trendsNow, true); got.daily >= 0 || got.atReset >= 0 || got.runsOut() {
		t.Errorf("one hour must not be extrapolated: %+v", got)
	}
	if got = analyze(model.UsageSeries{Samples: samples(12*time.Hour, reset, 1, 50, 99)}, trendsNow, true); got.daily < 0 || got.atReset >= 0 || got.runsOut() {
		t.Errorf("an ended window must not be forecast: %+v", got)
	}
}

func TestLinePathKeepsPeaksAndBreaksAtGaps(t *testing.T) {
	start := trendsNow
	at := func(minutes int, percent float64) model.UsageSample {
		return model.UsageSample{At: start.Add(time.Duration(minutes) * time.Minute), Percent: percent}
	}
	series := []model.UsageSample{at(0, 10), at(10, 80), at(20, 5), at(30, 6), at(40, 7), at(200, 50), at(210, 105), at(215, 1)}
	if got, want := linePath(series, start, 30*time.Minute, 90*time.Minute), "M10 20.0h0L40 93.0M200 50.0h0L210 -5.0L215 99.0"; got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
}
