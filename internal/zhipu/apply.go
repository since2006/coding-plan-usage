package zhipu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	// 企业普票。控制台把它的抬头与个人、专票分开保存。
	enterpriseInvoice = "ENTERPRISES_REG"
	billPageSize      = 50
	maxBillPages      = 20
	billHistoryYears  = 5
)

var taxNoPattern = regexp.MustCompile(`^[A-Z0-9]{15,20}$`)

type createInvoiceRequest struct {
	BillNumbers []string        `json:"chooseBillNoList"`
	ProfileID   json.RawMessage `json:"profileId"`
	Remarks     string          `json:"remarks"`
	Amount      json.Number     `json:"applyAmount"`
}

// PrepareInvoice collects what would be submitted for every bill that can still
// be invoiced. It only calls read actions.
func (client *Client) PrepareInvoice(ctx context.Context, apiKey string) (*model.InvoiceDraft, error) {
	draft, _, err := client.prepareInvoice(ctx, apiKey)
	return draft, err
}

// SubmitInvoice applies for a real invoice. Everything is looked up again first,
// and nothing is submitted unless it still equals confirmed.
//
// The application itself is sent exactly once. An InvoiceUnknownError means it
// may have been accepted; any other error means it was not.
func (client *Client) SubmitInvoice(ctx context.Context, apiKey string, confirmed model.InvoiceDraft) error {
	draft, application, err := client.prepareInvoice(ctx, apiKey)
	if err != nil {
		return err
	}
	if *draft != confirmed {
		return &model.InvoiceBlockedError{Reason: "开票信息在确认后发生变化，请重新预览"}
	}
	body, err := json.Marshal(application)
	if err != nil {
		return fmt.Errorf("编码开票申请: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 直接使用 sendOnce：重试可能造成重复开票。
	raw, _, err := client.sendOnce(ctx, http.MethodPost, client.invoiceEndpoint.JoinPath("create"), body, apiKey)
	if err == nil {
		var envelope quotaResponse
		if envelope, err = decodeEnvelope(raw); err == nil && envelope.Code.Valid && envelope.Code.Value == http.StatusOK {
			return nil
		}
		if err == nil {
			err = errors.New("智谱开票响应缺少成功标志")
		}
	}
	if wasRejected(err) {
		return err
	}
	return &model.InvoiceUnknownError{Err: err}
}

// wasRejected reports whether the provider definitely refused the request.
// 5xx（含响应体中的 5xx 业务码）无法排除申请已经创建。
func wasRejected(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code == "" || apiErr.StatusCode >= http.StatusInternalServerError {
		return false
	}
	code, parseErr := strconv.Atoi(apiErr.Code)
	return parseErr == nil && code != http.StatusOK && (code < 500 || code > 599)
}

func blocked(reason string) error { return &model.InvoiceBlockedError{Reason: reason} }

func (client *Client) prepareInvoice(ctx context.Context, apiKey string) (*model.InvoiceDraft, *createInvoiceRequest, error) {
	balance, err := client.GetInvoice(ctx, apiKey)
	if err != nil {
		return nil, nil, err
	}
	if balance.AvailableCents <= 0 {
		return nil, nil, blocked("没有可开票金额")
	}

	var title struct {
		ProfileID json.RawMessage `json:"profileId"`
		ApplyType string          `json:"applyType"`
		Name      string          `json:"titleName"`
		TaxNo     string          `json:"titleTaxNo"`
		Email     string          `json:"titleEmail"`
		Mismatch  *bool           `json:"titleMismatch"`
	}
	if err := client.invoiceRead(ctx, apiKey, "title", url.Values{"applyType": {enterpriseInvoice}}, &title); err != nil {
		return nil, nil, err
	}
	taxNo := strings.ToUpper(strings.TrimSpace(title.TaxNo))
	switch {
	case len(title.ProfileID) == 0 || string(title.ProfileID) == "null" || title.ApplyType != enterpriseInvoice || strings.TrimSpace(title.Name) == "":
		return nil, nil, blocked("没有预填企业普票抬头，请先在控制台填写")
	case !taxNoPattern.MatchString(taxNo):
		return nil, nil, blocked("预填的纳税人识别号无效")
	case strings.TrimSpace(title.Email) == "":
		return nil, nil, blocked("没有预填接收邮箱，请先在控制台填写")
	case title.Mismatch != nil && *title.Mismatch:
		return nil, nil, blocked("抬头信息与平台记录不符，请到控制台处理")
	}

	application := &createInvoiceRequest{ProfileID: title.ProfileID}
	var totalCents int64
	seller := ""
	projects := make([]string, 0, 1)
	now := time.Now()
	for page := 1; ; page++ {
		if page > maxBillPages {
			return nil, nil, blocked("可开票账单过多，请到控制台开票")
		}
		var bills struct {
			TotalPages int `json:"totalPage"`
			Bills      []struct {
				Number    string         `json:"billBillingNo"`
				Available flexibleNumber `json:"billInvoicingAmount"`
				Project   string         `json:"billGoodsName"`
				Seller    string         `json:"billSellerCode"`
			} `json:"data"`
		}
		if err := client.invoiceRead(ctx, apiKey, "bills", url.Values{
			"pageNum":         {strconv.Itoa(page)},
			"pageSize":        {strconv.Itoa(billPageSize)},
			"billPaymentType": {""},
			"billProductType": {""},
			"billTimeStart":   {strconv.FormatInt(now.AddDate(-billHistoryYears, 0, 0).UnixMilli(), 10)},
			"billTimeEnd":     {strconv.FormatInt(now.UnixMilli(), 10)},
		}, &bills); err != nil {
			return nil, nil, err
		}
		for _, bill := range bills.Bills {
			cents := toCents(bill.Available)
			if cents <= 0 {
				continue
			}
			if bill.Number == "" {
				return nil, nil, errors.New("智谱账单缺少编号")
			}
			if seller != "" && bill.Seller != seller {
				return nil, nil, blocked("账单涉及多个开票主体，请到控制台开票")
			}
			seller = bill.Seller
			totalCents += cents
			application.BillNumbers = append(application.BillNumbers, bill.Number)
			if bill.Project != "" && !contains(projects, bill.Project) {
				projects = append(projects, bill.Project)
			}
		}
		if page >= bills.TotalPages {
			break
		}
	}
	if totalCents != balance.AvailableCents {
		return nil, nil, errors.New("智谱账单合计与可开票金额不一致")
	}
	application.Amount = json.Number(fmt.Sprintf("%d.%02d", totalCents/100, totalCents%100))
	return &model.InvoiceDraft{
		AmountCents: totalCents,
		Title:       strings.TrimSpace(title.Name),
		TaxNo:       taxNo,
		Email:       strings.TrimSpace(title.Email),
		Project:     strings.Join(projects, "、"),
	}, application, nil
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
