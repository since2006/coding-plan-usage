// Package chatgpt reads the Codex quota of ChatGPT subscriptions. OpenAI has no
// public API for it, so this uses the endpoints and the OAuth client of the
// open-source Codex CLI.
package chatgpt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	defaultUsageURL = "https://chatgpt.com/backend-api/wham/usage"
	defaultTokenURL = "https://auth.openai.com/oauth/token"

	userAgent        = "coding-plan-usage/1.0"
	requestTimeout   = 10 * time.Second
	usageAttempts    = 2
	maxResponseBytes = 1 << 20
)

var (
	errUnauthorized = errors.New("ChatGPT 拒绝了当前凭证（HTTP 401）")
	errNoQuota      = errors.New("ChatGPT 没有返回套餐额度，该账号可能没有 Codex 额度窗口")
)

// Client talks to OpenAI. It holds no credentials.
type Client struct {
	httpClient *http.Client
	usageURL   string
	tokenURL   string
	retryDelay time.Duration
	now        func() time.Time
}

// NewClient sends every request through proxy, which may be an http, https,
// socks5 or socks5h URL. Both SOCKS schemes let the proxy resolve host names.
// Without a proxy the standard proxy environment variables apply.
func NewClient(proxy *url.URL) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	}
	return &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			// 凭证只发给固定地址，不跟随重定向。
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		usageURL:   defaultUsageURL,
		tokenURL:   defaultTokenURL,
		retryDelay: 500 * time.Millisecond,
		now:        time.Now,
	}
}

type usageResponse struct {
	PlanType  string `json:"plan_type"`
	RateLimit *struct {
		Primary   *usageWindow `json:"primary_window"`
		Secondary *usageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
}

type usageWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowSeconds int64    `json:"limit_window_seconds"`
	ResetAfter    int64    `json:"reset_after_seconds"`
	ResetAt       int64    `json:"reset_at"`
}

// Usage returns the quota windows; Status carries the plan type. It returns
// errUnauthorized when the access token is no longer accepted.
func (client *Client) Usage(ctx context.Context, accessToken, accountID string) (model.Usage, error) {
	var lastErr error
	for attempt := range usageAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return model.Usage{}, ctx.Err()
			case <-time.After(client.retryDelay):
			}
		}
		usage, retryable, err := client.usageOnce(ctx, accessToken, accountID)
		if err == nil || !retryable {
			return usage, err
		}
		lastErr = err
	}
	return model.Usage{}, lastErr
}

func (client *Client) usageOnce(ctx context.Context, accessToken, accountID string) (model.Usage, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, client.usageURL, nil)
	if err != nil {
		return model.Usage{}, false, fmt.Errorf("构造 ChatGPT 用量请求: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("ChatGPT-Account-Id", accountID)
	status, body, err := client.send(request)
	if err != nil {
		return model.Usage{}, ctx.Err() == nil, fmt.Errorf("请求 ChatGPT 用量接口: %w", err)
	}
	switch {
	case status == http.StatusOK:
	case status == http.StatusUnauthorized:
		return model.Usage{}, false, errUnauthorized
	case status == http.StatusForbidden:
		return model.Usage{}, false, errors.New("ChatGPT 拒绝访问（HTTP 403），请检查服务器出口地区或 chatgpt.proxy_url")
	default:
		retryable := status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
		return model.Usage{}, retryable, fmt.Errorf("ChatGPT 用量接口返回 HTTP %d", status)
	}

	var decoded usageResponse
	if err := json.Unmarshal(body, &decoded); err != nil {
		return model.Usage{}, false, errors.New("ChatGPT 用量接口返回了无法解析的内容")
	}
	periods, err := client.periods(decoded)
	return model.Usage{Status: decoded.PlanType, Periods: periods}, false, err
}

func (client *Client) periods(response usageResponse) ([]model.Period, error) {
	if response.RateLimit == nil {
		return nil, errNoQuota
	}
	var periods []model.Period
	var unknown []string
	for _, window := range []*usageWindow{response.RateLimit.Primary, response.RateLimit.Secondary} {
		if window == nil {
			continue
		}
		duration := time.Duration(window.WindowSeconds) * time.Second
		level := windowLevel(duration)
		if level == "" || window.UsedPercent == nil {
			unknown = append(unknown, duration.String())
			continue
		}
		period := model.Period{Level: level, Percent: *window.UsedPercent, ResetTimestamp: window.ResetAt}
		if period.ResetTimestamp <= 0 && window.ResetAfter > 0 {
			period.ResetTimestamp = client.now().Unix() + window.ResetAfter
		}
		if period.ResetTimestamp > 0 {
			resetAt := time.Unix(period.ResetTimestamp, 0)
			period.ResetAt = &resetAt
		}
		periods = append(periods, period)
	}
	switch {
	case len(periods) > 0:
		return periods, nil
	case len(unknown) > 0:
		return nil, fmt.Errorf("ChatGPT 返回了无法识别的额度窗口（%s）", strings.Join(unknown, "、"))
	default:
		return nil, errNoQuota
	}
}

// windowLevel identifies a window by its length, because which slot holds the
// 5-hour or the weekly window is not guaranteed. Codex allows the same 5%.
func windowLevel(duration time.Duration) string {
	const day = 24 * time.Hour
	for _, known := range []struct {
		level  string
		length time.Duration
	}{
		{model.LevelSession, 5 * time.Hour},
		{model.LevelWeekly, 7 * day},
		{model.LevelMonthly, 30 * day},
	} {
		if (duration - known.length).Abs() <= known.length/20 {
			return known.level
		}
	}
	return ""
}

func (client *Client) send(request *http.Request) (int, []byte, error) {
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", "application/json")
	response, err := client.httpClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, fmt.Errorf("读取响应: %w", err)
	}
	if len(body) > maxResponseBytes {
		return 0, nil, errors.New("响应超过 1 MiB 限制")
	}
	return response.StatusCode, body, nil
}
