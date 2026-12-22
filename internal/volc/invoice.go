package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"coding-plan-usage/internal/model"
)

// 费用中心控制台使用的只读接口，未见于官方公开文档，字段可能随时变化。
const (
	invoiceAction  = "GetInvoiceAccount"
	invoiceVersion = "2020-01-01"
	invoiceService = "bill_volcano_engine"
	invoiceRegion  = "cn-north-1"
)

// GetInvoice returns the invoice balance of an account. It never applies for an
// invoice.
func (client *Client) GetInvoice(ctx context.Context, accessKeyID, secretAccessKey string) (*model.Invoice, error) {
	query := url.Values{}
	query.Set("Action", invoiceAction)
	query.Set("Version", invoiceVersion)
	raw, err := client.call(ctx, http.MethodGet, client.endpoint, query, nil, Credentials{
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		Region:          invoiceRegion,
		Service:         invoiceService,
	})
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Result struct {
			InvoiceAccount *struct {
				AvailableAmount       string `json:"AvailableAmount"`
				IssueAmount           string `json:"IssueAmount"`
				FreezeAmount          string `json:"FreezeAmount"`
				InProgressApplication bool   `json:"InProgressApplication"`
			} `json:"InvoiceAccount"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("解析火山开票响应 JSON: %w", err)
	}
	account := envelope.Result.InvoiceAccount
	if account == nil {
		return nil, errors.New("火山开票响应缺少 InvoiceAccount")
	}
	invoice := &model.Invoice{InProgress: account.InProgressApplication}
	for _, amount := range []struct {
		name   string
		value  string
		target *int64
	}{
		{"AvailableAmount", account.AvailableAmount, &invoice.AvailableCents},
		{"IssueAmount", account.IssueAmount, &invoice.IssuedCents},
		{"FreezeAmount", account.FreezeAmount, &invoice.FrozenCents},
	} {
		cents, err := parseCents(amount.value)
		if err != nil {
			return nil, fmt.Errorf("火山开票响应的 %s 无效: %w", amount.name, err)
		}
		*amount.target = cents
	}
	return invoice, nil
}

func parseCents(value string) (int64, error) {
	yuan, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(yuan) || math.Abs(yuan) > 1e12 {
		return 0, fmt.Errorf("金额 %q 不是有效数字", value)
	}
	return int64(math.Round(yuan * 100)), nil
}
