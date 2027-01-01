package collector

import (
	"context"
	"errors"
	"time"

	"coding-plan-usage/internal/model"
)

// PreviewInvoices prepares, without submitting, one invoice for every account.
func (collector *Collector) PreviewInvoices(ctx context.Context) ([]model.InvoicePreview, error) {
	accounts, err := collector.billedAccounts(ctx)
	if err != nil {
		return nil, err
	}
	previews := make([]model.InvoicePreview, len(accounts))
	collector.forEach(accounts, func(index int, account model.Account) {
		preview := model.InvoicePreview{ID: account.ID, Account: account.Name}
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
	return previews, nil
}

func (collector *Collector) prepareInvoice(ctx context.Context, account model.Account) (*model.InvoiceDraft, error) {
	switch {
	case account.Provider == model.ProviderVolcengine && collector.volcClient != nil:
		return collector.volcClient.PrepareInvoice(ctx, account.AccessKeyID, account.SecretAccessKey)
	case account.Provider == model.ProviderZhipu && collector.zhipuClient != nil:
		return collector.zhipuClient.PrepareInvoice(ctx, account.APIKey)
	default:
		return nil, unsupported(account)
	}
}

func (collector *Collector) submitInvoice(ctx context.Context, account model.Account, draft model.InvoiceDraft, agreedAt time.Time) (string, error) {
	switch {
	case account.Provider == model.ProviderVolcengine && collector.volcClient != nil:
		return collector.volcClient.SubmitInvoice(ctx, account.AccessKeyID, account.SecretAccessKey, draft, agreedAt)
	case account.Provider == model.ProviderZhipu && collector.zhipuClient != nil:
		return "", collector.zhipuClient.SubmitInvoice(ctx, account.APIKey, draft)
	default:
		return "", unsupported(account)
	}
}

// SubmitInvoices applies for real invoices for exactly the accounts in
// confirmed, using the drafts the person confirmed. confirmed is keyed by
// account ID. After an error nothing was submitted.
func (collector *Collector) SubmitInvoices(ctx context.Context, confirmed map[string]model.InvoiceDraft, agreedAt time.Time) ([]model.InvoiceResult, error) {
	accounts, err := collector.billedAccounts(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]*model.InvoiceResult, len(accounts))
	collector.forEach(accounts, func(index int, account model.Account) {
		draft, selected := confirmed[account.ID]
		if !selected {
			return
		}
		result := &model.InvoiceResult{ID: account.ID, Account: account.Name, Outcome: model.InvoiceSubmitted}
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
	return submitted, nil
}
