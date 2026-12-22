package collector

import (
	"context"
	"fmt"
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
	collector.forEachAccount(func(index int, account config.Account) {
		provider := providerOf(account)
		detail := model.AccountDetail{Account: account.Name, Provider: provider}
		detail.Plan, detail.PlanError = collector.lookupPlan(ctx, provider, account)
		detail.Invoice, detail.InvoiceError = collector.lookupInvoice(ctx, provider, account)
		details[index] = detail
	})
	return details
}

// forEachAccount runs task for every account with bounded concurrency. 请求取消后
// 剩余任务仍会执行，但其中的查询会立即因 ctx 失败。
func (collector *Collector) forEachAccount(task func(index int, account config.Account)) {
	semaphore := make(chan struct{}, collector.maxConcurrency)
	var waitGroup sync.WaitGroup
	for index, account := range collector.accounts {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			task(index, account)
		}()
	}
	waitGroup.Wait()
}

func providerOf(account config.Account) string {
	if account.Provider == "" {
		return config.ProviderVolcengine
	}
	return account.Provider
}

func (collector *Collector) lookupInvoice(ctx context.Context, provider string, account config.Account) (*model.Invoice, string) {
	ctx, cancel := context.WithTimeout(ctx, invoiceQueryTimeout)
	defer cancel()
	var invoice *model.Invoice
	var err error
	switch {
	case provider == config.ProviderVolcengine && collector.volcClient != nil:
		invoice, err = collector.volcClient.GetInvoice(ctx, account.AccessKeyID, account.SecretAccessKey)
	case provider == config.ProviderZhipu && collector.zhipuClient != nil:
		invoice, err = collector.zhipuClient.GetInvoice(ctx, account.APIKey)
	default:
		err = fmt.Errorf("账号平台 %q 没有可用的客户端", provider)
	}
	if err != nil {
		return nil, redactError(err.Error(), account)
	}
	return invoice, ""
}
