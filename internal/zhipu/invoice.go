package zhipu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"

	"coding-plan-usage/internal/model"
)

// 控制台“发票开具”页面使用的接口，未见于官方公开文档。
const defaultInvoiceEndpoint = "https://open.bigmodel.cn/api/finance/invoice"

// GetInvoice returns the invoice balance of an account.
func (client *Client) GetInvoice(ctx context.Context, apiKey string) (*model.Invoice, error) {
	var data struct {
		Available flexibleNumber `json:"amountInvoicing"`
		Issued    flexibleNumber `json:"amountInvoiced"`
	}
	if err := client.invoiceRead(ctx, apiKey, "profile", nil, &data); err != nil {
		return nil, err
	}
	if !data.Available.Valid || !data.Issued.Valid {
		return nil, errors.New("智谱开票响应缺少金额")
	}
	return &model.Invoice{
		AvailableCents: toCents(data.Available),
		IssuedCents:    toCents(data.Issued),
	}, nil
}

func toCents(amount flexibleNumber) int64 { return int64(math.Round(amount.Value * 100)) }

func (client *Client) invoiceRead(ctx context.Context, apiKey, name string, parameters url.Values, result any) error {
	endpoint := client.invoiceEndpoint.JoinPath(name)
	endpoint.RawQuery = parameters.Encode()
	raw, err := client.get(ctx, endpoint, apiKey)
	if err != nil {
		return err
	}
	envelope, err := decodeEnvelope(raw)
	if err != nil {
		return err
	}
	if len(envelope.Data) == 0 {
		return errors.New("智谱开票响应缺少 data")
	}
	if err := json.Unmarshal(envelope.Data, result); err != nil {
		return fmt.Errorf("解析智谱开票数据: %w", err)
	}
	return nil
}
