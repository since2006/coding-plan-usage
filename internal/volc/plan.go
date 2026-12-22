package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	// 官方文档为该接口给出的是方舟专属域名，而不是通用的 open.volcengineapi.com。
	defaultPlanEndpoint = "https://ark.cn-beijing.volcengineapi.com/"
	planAction          = "GetPersonalPlan"
	planRequestBody     = `{"Plan":"CodingPlan"}`
	planNotFoundCode    = "ResourceNotFound.Plan"
)

// GetCodingPlan returns the personal Coding Plan subscription of an account, or
// nil when the account has none.
func (client *Client) GetCodingPlan(ctx context.Context, accessKeyID, secretAccessKey string) (*model.Plan, error) {
	query := url.Values{}
	query.Set("Action", planAction)
	query.Set("Version", defaultVersion)
	raw, err := client.call(ctx, http.MethodPost, client.planEndpoint, query, []byte(planRequestBody), newCredentials(accessKeyID, secretAccessKey))
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == planNotFoundCode {
			return nil, nil
		}
		return nil, err
	}

	var envelope struct {
		Result *struct {
			PlanType  string `json:"PlanType"`
			Status    string `json:"Status"`
			EndTime   string `json:"EndTime"`
			AutoRenew bool   `json:"AutoRenew"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("解析火山套餐响应 JSON: %w", err)
	}
	if envelope.Result == nil {
		return nil, errors.New("火山套餐响应缺少 Result")
	}
	endAt, err := parseISOTime(envelope.Result.EndTime)
	if err != nil {
		return nil, err
	}
	return &model.Plan{
		Tier:      strings.TrimSpace(envelope.Result.PlanType),
		Status:    envelope.Result.Status,
		EndAt:     endAt,
		AutoRenew: envelope.Result.AutoRenew,
	}, nil
}

// parseISOTime requires an explicit offset: guessing the time zone could shift
// the displayed expiry by a day.
func parseISOTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析套餐到期时间 %q", value)
}
