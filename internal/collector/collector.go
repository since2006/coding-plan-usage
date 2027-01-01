package collector

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	defaultMaxConcurrency = 5
	// 套餐信息只是附加展示，单独限时以免拖慢用量汇总。
	planQueryTimeout = 5 * time.Second
)

type VolcUsageClient interface {
	GetCodingPlanUsage(ctx context.Context, accessKeyID, secretAccessKey string) (model.Usage, error)
	GetCodingPlan(ctx context.Context, accessKeyID, secretAccessKey string) (*model.Plan, error)
	GetInvoice(ctx context.Context, accessKeyID, secretAccessKey string) (*model.Invoice, error)
	PrepareInvoice(ctx context.Context, accessKeyID, secretAccessKey string) (*model.InvoiceDraft, error)
	SubmitInvoice(ctx context.Context, accessKeyID, secretAccessKey string, confirmed model.InvoiceDraft, agreedAt time.Time) (string, error)
}

type ZhipuUsageClient interface {
	GetCodingPlanUsage(ctx context.Context, apiKey string) (model.Usage, error)
	GetCodingPlan(ctx context.Context, apiKey string) (*model.Plan, error)
	GetInvoice(ctx context.Context, apiKey string) (*model.Invoice, error)
	PrepareInvoice(ctx context.Context, apiKey string) (*model.InvoiceDraft, error)
	SubmitInvoice(ctx context.Context, apiKey string, confirmed model.InvoiceDraft) error
}

// ChatGPTUsageClient looks up the tokens itself, because it has to refresh them.
type ChatGPTUsageClient interface {
	GetCodingPlanUsage(ctx context.Context, id string) (model.Usage, error)
}

// AccountSource lists the accounts. They are managed on a web page while the
// service is running, so the list is read again for every query.
type AccountSource interface {
	Accounts(ctx context.Context) ([]model.Account, error)
}

type Collector struct {
	source         AccountSource
	volcClient     VolcUsageClient
	zhipuClient    ZhipuUsageClient
	chatGPTClient  ChatGPTUsageClient
	maxConcurrency int
	now            func() time.Time
}

type Option func(*Collector)

func WithMaxConcurrency(maxConcurrency int) Option {
	return func(collector *Collector) {
		if maxConcurrency > 0 {
			collector.maxConcurrency = maxConcurrency
		}
	}
}

func WithZhipuClient(client ZhipuUsageClient) Option {
	return func(collector *Collector) {
		collector.zhipuClient = client
	}
}

func WithChatGPTClient(client ChatGPTUsageClient) Option {
	return func(collector *Collector) {
		collector.chatGPTClient = client
	}
}

func WithNow(now func() time.Time) Option {
	return func(collector *Collector) {
		if now != nil {
			collector.now = now
		}
	}
}

func New(source AccountSource, volcClient VolcUsageClient, options ...Option) *Collector {
	collector := &Collector{
		source:         source,
		volcClient:     volcClient,
		maxConcurrency: defaultMaxConcurrency,
		now:            time.Now,
	}
	for _, option := range options {
		option(collector)
	}
	return collector
}

// Collect queries the usage of every account.
func (collector *Collector) Collect(ctx context.Context) ([]model.AccountUsage, error) {
	accounts, err := collector.source.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]model.AccountUsage, len(accounts))
	collector.forEach(accounts, func(index int, account model.Account) {
		results[index] = collector.CollectAccount(ctx, account)
	})
	return results, nil
}

// CollectAccount queries the usage of one account.
func (collector *Collector) CollectAccount(ctx context.Context, account model.Account) model.AccountUsage {
	result := model.AccountUsage{ID: account.ID, Account: account.Name, Provider: account.Provider, CollectedAt: collector.now()}
	usage, err := collector.queryUsage(ctx, account)
	if err != nil {
		result.Error = redactError(err.Error(), account)
		return result
	}
	result.Status, result.UpdatedAt, result.Periods = usage.Status, usage.UpdatedAt, usage.Periods
	if account.Provider != model.ProviderChatGPT { // ChatGPT 不提供到期日期
		result.Plan, result.PlanError = collector.lookupPlan(ctx, account)
	}
	return result
}

// CheckAccount queries an account that was just saved, including its ID on the
// platform. Scheduled queries do not need the ID, which costs another request.
func (collector *Collector) CheckAccount(ctx context.Context, account model.Account) model.AccountUsage {
	result := collector.CollectAccount(ctx, account)
	if result.Error != "" {
		return result
	}
	var invoice *model.Invoice
	if account.Provider == model.ProviderVolcengine {
		invoice, _ = collector.lookupInvoice(ctx, account)
	}
	result.PlatformID = platformID(result.Plan, invoice)
	return result
}

func (collector *Collector) queryUsage(ctx context.Context, account model.Account) (model.Usage, error) {
	switch {
	case account.Provider == model.ProviderVolcengine && collector.volcClient != nil:
		return collector.volcClient.GetCodingPlanUsage(ctx, account.AccessKeyID, account.SecretAccessKey)
	case account.Provider == model.ProviderZhipu && collector.zhipuClient != nil:
		return collector.zhipuClient.GetCodingPlanUsage(ctx, account.APIKey)
	case account.Provider == model.ProviderChatGPT && collector.chatGPTClient != nil:
		return collector.chatGPTClient.GetCodingPlanUsage(ctx, account.ID)
	default:
		return model.Usage{}, unsupported(account)
	}
}

func unsupported(account model.Account) error {
	return fmt.Errorf("账号平台 %q 没有可用的客户端", account.Provider)
}

// forEach runs task for every account with bounded concurrency. 请求取消后剩余任务
// 仍会执行，但其中的查询会立即因 ctx 失败。
func (collector *Collector) forEach(accounts []model.Account, task func(index int, account model.Account)) {
	semaphore := make(chan struct{}, collector.maxConcurrency)
	var waitGroup sync.WaitGroup
	for index, account := range accounts {
		waitGroup.Go(func() {
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			task(index, account)
		})
	}
	waitGroup.Wait()
}

// lookupPlan returns the plan, or a redacted message when the lookup failed.
func (collector *Collector) lookupPlan(ctx context.Context, account model.Account) (*model.Plan, string) {
	ctx, cancel := context.WithTimeout(ctx, planQueryTimeout)
	defer cancel()
	var plan *model.Plan
	var err error
	switch {
	case account.Provider == model.ProviderVolcengine && collector.volcClient != nil:
		plan, err = collector.volcClient.GetCodingPlan(ctx, account.AccessKeyID, account.SecretAccessKey)
	case account.Provider == model.ProviderZhipu && collector.zhipuClient != nil:
		plan, err = collector.zhipuClient.GetCodingPlan(ctx, account.APIKey)
	default:
		err = unsupported(account)
	}
	if err != nil {
		return nil, redactError(err.Error(), account)
	}
	return plan, ""
}

func redactError(message string, account model.Account) string {
	for _, secret := range []string{account.AccessKeyID, account.SecretAccessKey, account.APIKey} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "***")
		}
	}
	return message
}
