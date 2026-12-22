package collector

import (
	"context"
	"sync"
	"time"

	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/model"
)

const invoiceQueryTimeout = 10 * time.Second

// CollectDetails looks up the plan and invoice balance of every account, in
// configuration order. It does not query usage.
func (collector *Collector) CollectDetails(ctx context.Context) []model.AccountDetail {
	details := make([]model.AccountDetail, len(collector.accounts))
	semaphore := make(chan struct{}, collector.maxConcurrency)
	var waitGroup sync.WaitGroup
	for index, account := range collector.accounts {
		provider := account.Provider
		if provider == "" {
			provider = config.ProviderVolcengine
		}
		detail := &details[index]
		detail.Account = account.Name
		detail.Provider = provider

		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			// 名额用尽而请求已取消时，后续查询会立即因 ctx 失败，无需单独处理。
			semaphore <- struct{}{}
			defer func() { <-semaphore }()

			detail.Plan, detail.PlanError = collector.lookupPlan(ctx, provider, account)
			if provider == config.ProviderVolcengine && collector.volcClient != nil {
				detail.Invoice, detail.InvoiceError = collector.lookupInvoice(ctx, account)
			}
		}()
	}
	waitGroup.Wait()
	return details
}

func (collector *Collector) lookupInvoice(ctx context.Context, account config.Account) (*model.Invoice, string) {
	ctx, cancel := context.WithTimeout(ctx, invoiceQueryTimeout)
	defer cancel()
	invoice, err := collector.volcClient.GetInvoice(ctx, account.AccessKeyID, account.SecretAccessKey)
	if err != nil {
		return nil, redactError(err.Error(), account)
	}
	return invoice, ""
}
