package collector

import (
	"cmp"
	"context"
	"slices"
	"time"

	"coding-plan-usage/internal/model"
)

const invoiceQueryTimeout = 10 * time.Second

// CollectDetails looks up the plan and invoice balance of every account that
// has them. It does not query usage.
func (collector *Collector) CollectDetails(ctx context.Context) ([]model.AccountDetail, error) {
	accounts, err := collector.billedAccounts(ctx)
	if err != nil {
		return nil, err
	}
	details := make([]model.AccountDetail, len(accounts))
	collector.forEach(accounts, func(index int, account model.Account) {
		detail := model.AccountDetail{ID: account.ID, Account: account.Name, Provider: account.Provider}
		detail.Plan, detail.PlanError = collector.lookupPlan(ctx, account)
		detail.Invoice, detail.InvoiceError = collector.lookupInvoice(ctx, account)
		// 智谱随套餐返回账号 ID，火山随开票信息返回。
		if detail.Plan != nil {
			detail.PlatformID = detail.Plan.PlatformID
		}
		if detail.Invoice != nil {
			detail.PlatformID = cmp.Or(detail.PlatformID, detail.Invoice.PlatformID)
		}
		details[index] = detail
	})
	return details, nil
}

// billedAccounts leaves out ChatGPT, which exposes neither plans nor invoices.
func (collector *Collector) billedAccounts(ctx context.Context) ([]model.Account, error) {
	accounts, err := collector.source.Accounts(ctx)
	return slices.DeleteFunc(accounts, func(account model.Account) bool {
		return account.Provider == model.ProviderChatGPT
	}), err
}

func (collector *Collector) lookupInvoice(ctx context.Context, account model.Account) (*model.Invoice, string) {
	ctx, cancel := context.WithTimeout(ctx, invoiceQueryTimeout)
	defer cancel()
	var invoice *model.Invoice
	var err error
	switch {
	case account.Provider == model.ProviderVolcengine && collector.volcClient != nil:
		invoice, err = collector.volcClient.GetInvoice(ctx, account.AccessKeyID, account.SecretAccessKey)
	case account.Provider == model.ProviderZhipu && collector.zhipuClient != nil:
		invoice, err = collector.zhipuClient.GetInvoice(ctx, account.APIKey)
	default:
		err = unsupported(account)
	}
	if err != nil {
		return nil, redactError(err.Error(), account)
	}
	return invoice, ""
}
