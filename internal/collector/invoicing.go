package collector

import (
	"context"
	"errors"
	"fmt"
	"time"

	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/model"
)

// PreviewInvoices prepares, without submitting, one invoice for every account.
func (collector *Collector) PreviewInvoices(ctx context.Context) []model.InvoicePreview {
	previews := make([]model.InvoicePreview, len(collector.accounts))
	collector.forEachAccount(func(index int, account config.Account) {
		preview := model.InvoicePreview{Account: account.Name}
		draft, err := collector.prepareInvoice(ctx, account)
		var blocked *model.InvoiceBlockedError
		switch {
		case err == nil:
			preview.Draft = draft
		case errors.As(err, &blocked):
			preview.Blocked = blocked.Reason
		default:
			preview.Error = redactError(err.Error(), account)
		}
		previews[index] = preview
	})
	return previews
}

func (collector *Collector) prepareInvoice(ctx context.Context, account config.Account) (*model.InvoiceDraft, error) {
	switch provider := providerOf(account); {
	case provider == config.ProviderVolcengine && collector.volcClient != nil:
		return collector.volcClient.PrepareInvoice(ctx, account.AccessKeyID, account.SecretAccessKey)
	case provider == config.ProviderZhipu && collector.zhipuClient != nil:
		return collector.zhipuClient.PrepareInvoice(ctx, account.APIKey)
	default:
		return nil, fmt.Errorf("账号平台 %q 没有可用的客户端", provider)
	}
}

func (collector *Collector) submitInvoice(ctx context.Context, account config.Account, draft model.InvoiceDraft, agreedAt time.Time) (string, error) {
	switch provider := providerOf(account); {
	case provider == config.ProviderVolcengine && collector.volcClient != nil:
		return collector.volcClient.SubmitInvoice(ctx, account.AccessKeyID, account.SecretAccessKey, draft, agreedAt)
	case provider == config.ProviderZhipu && collector.zhipuClient != nil:
		return "", collector.zhipuClient.SubmitInvoice(ctx, account.APIKey, draft)
	default:
		return "", fmt.Errorf("账号平台 %q 没有可用的客户端", provider)
	}
}

// SubmitInvoices applies for real invoices for exactly the accounts in
// confirmed, using the drafts the person confirmed.
func (collector *Collector) SubmitInvoices(ctx context.Context, confirmed map[string]model.InvoiceDraft, agreedAt time.Time) []model.InvoiceResult {
	results := make([]*model.InvoiceResult, len(collector.accounts))
	collector.forEachAccount(func(index int, account config.Account) {
		draft, selected := confirmed[account.Name]
		if !selected {
			return
		}
		result := &model.InvoiceResult{Account: account.Name, Outcome: model.InvoiceSubmitted}
		applicationNo, err := collector.submitInvoice(ctx, account, draft, agreedAt)
		result.ApplicationNo = applicationNo
		if err != nil {
			result.Outcome = model.InvoiceNotSubmitted
			var unknown *model.InvoiceUnknownError
			if errors.As(err, &unknown) {
				result.Outcome = model.InvoiceUnknown
			}
			result.Message = redactError(err.Error(), account)
		}
		results[index] = result
	})

	submitted := make([]model.InvoiceResult, 0, len(confirmed))
	for _, result := range results {
		if result != nil {
			submitted = append(submitted, *result)
		}
	}
	return submitted
}
