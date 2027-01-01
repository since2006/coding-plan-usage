package zhipu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

// 控制台使用的订阅接口，未见于官方公开文档，字段可能随时变化。
const defaultPlanEndpoint = "https://open.bigmodel.cn/api/biz/subscription/list"

// 接口返回的时间不带时区，按北京时间解释。
var beijing = time.FixedZone("CST", 8*60*60)

type subscription struct {
	CustomerID      json.RawMessage `json:"customerId"`
	ProductName     string          `json:"productName"`
	Status          string          `json:"status"`
	AutoRenew       flexibleNumber  `json:"autoRenew"`
	NextRenewTime   string          `json:"nextRenewTime"`
	Valid           string          `json:"valid"`
	InCurrentPeriod bool            `json:"inCurrentPeriod"`
}

// GetCodingPlan returns the subscription covering the current period, or nil
// when the account has none.
func (client *Client) GetCodingPlan(ctx context.Context, apiKey string) (*model.Plan, error) {
	raw, err := client.get(ctx, client.planEndpoint, apiKey)
	if err != nil {
		return nil, err
	}
	envelope, err := decodeEnvelope(raw)
	if err != nil {
		return nil, err
	}
	if len(envelope.Data) == 0 {
		return nil, errors.New("智谱订阅响应缺少 data")
	}
	var subscriptions []subscription
	if err := json.Unmarshal(envelope.Data, &subscriptions); err != nil {
		return nil, fmt.Errorf("解析智谱订阅数据: %w", err)
	}
	for _, current := range subscriptions {
		if !current.InCurrentPeriod {
			continue
		}
		// 字段缺失时不能当作“未开自动续费”，否则会误报。
		if !current.AutoRenew.Valid {
			return nil, errors.New("智谱订阅响应缺少 autoRenew")
		}
		endAt, err := current.endAt()
		if err != nil {
			return nil, err
		}
		return &model.Plan{
			Tier:       strings.TrimPrefix(strings.TrimSpace(current.ProductName), "GLM Coding "),
			Status:     current.Status,
			EndAt:      endAt,
			AutoRenew:  current.AutoRenew.Value != 0,
			PlatformID: model.ParsePlatformID(current.CustomerID),
		}, nil
	}
	return nil, nil
}

// endAt returns the end of the current period. The "valid" range describes the
// following period, so its end must not be reported as the expiry; its start is
// only used to refine the date in nextRenewTime with a time of day.
func (current subscription) endAt() (time.Time, error) {
	date := strings.TrimSpace(current.NextRenewTime)
	endAt, err := time.ParseInLocation(time.DateOnly, date, beijing)
	if err != nil {
		return time.Time{}, fmt.Errorf("无法解析智谱下次续费日期 %q", date)
	}
	if valid := strings.TrimSpace(current.Valid); len(valid) >= len(time.DateTime) && strings.HasPrefix(valid, date) {
		if startAt, err := time.ParseInLocation(time.DateTime, valid[:len(time.DateTime)], beijing); err == nil {
			return startAt, nil
		}
	}
	return endAt, nil
}
