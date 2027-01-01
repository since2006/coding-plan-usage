package collector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"coding-plan-usage/internal/config"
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

// ChatGPTUsageClient owns its accounts: they are authorized on a web page while
// the service is running, so the list is read again for every collection.
type ChatGPTUsageClient interface {
	Accounts(ctx context.Context) ([]model.ChatGPTAccount, error)
	GetCodingPlanUsage(ctx context.Context, id string) (model.Usage, error)
}

type Collector struct {
	accounts       []config.Account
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

func New(accounts []config.Account, volcClient VolcUsageClient, options ...Option) *Collector {
	collector := &Collector{
		accounts:       append([]config.Account(nil), accounts...),
		volcClient:     volcClient,
		maxConcurrency: defaultMaxConcurrency,
		now:            time.Now,
	}
	for _, option := range options {
		option(collector)
	}
	return collector
}

// Collect queries the configured accounts, followed by the ChatGPT accounts.
func (collector *Collector) Collect(ctx context.Context) []model.AccountUsage {
	accounts := collector.accounts
	var chatGPTFailure []model.AccountUsage
	if collector.chatGPTClient != nil {
		authorized, err := collector.chatGPTClient.Accounts(ctx)
		if err != nil {
			chatGPTFailure = []model.AccountUsage{{
				Account:     "ChatGPT",
				Provider:    config.ProviderChatGPT,
				CollectedAt: collector.now(),
				Error:       err.Error(),
			}}
		}
		accounts = slices.Clone(accounts)
		for _, account := range authorized {
			accounts = append(accounts, config.Account{ID: account.ID, Name: account.Name, Provider: config.ProviderChatGPT})
		}
	}
	return append(collector.collectUsage(ctx, accounts), chatGPTFailure...)
}

func (collector *Collector) collectUsage(ctx context.Context, accounts []config.Account) []model.AccountUsage {
	results := make([]model.AccountUsage, len(accounts))
	semaphore := make(chan struct{}, collector.maxConcurrency)
	var waitGroup sync.WaitGroup

	for index, account := range accounts {
		provider := providerOf(account)
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				results[index] = model.AccountUsage{
					ID:          account.ID,
					Account:     account.Name,
					Provider:    provider,
					CollectedAt: collector.now(),
					Error:       ctx.Err().Error(),
				}
				return
			}

			collectedAt := collector.now()
			var usage model.Usage
			var err error
			switch provider {
			case config.ProviderVolcengine:
				if collector.volcClient == nil {
					err = errors.New("火山用量客户端未配置")
				} else {
					usage, err = collector.volcClient.GetCodingPlanUsage(ctx, account.AccessKeyID, account.SecretAccessKey)
				}
			case config.ProviderZhipu:
				if collector.zhipuClient == nil {
					err = errors.New("智谱用量客户端未配置")
				} else {
					usage, err = collector.zhipuClient.GetCodingPlanUsage(ctx, account.APIKey)
				}
			case config.ProviderChatGPT:
				usage, err = collector.chatGPTClient.GetCodingPlanUsage(ctx, account.ID)
			default:
				err = fmt.Errorf("不支持的账号平台 %q", provider)
			}
			if err != nil {
				results[index] = model.AccountUsage{
					ID:          account.ID,
					Account:     account.Name,
					Provider:    provider,
					CollectedAt: collectedAt,
					Error:       redactError(err.Error(), account),
				}
				return
			}
			results[index] = model.AccountUsage{
				ID:          account.ID,
				Account:     account.Name,
				Provider:    provider,
				Status:      usage.Status,
				UpdatedAt:   usage.UpdatedAt,
				Periods:     usage.Periods,
				CollectedAt: collectedAt,
			}
			if provider != config.ProviderChatGPT { // ChatGPT 不提供到期日期
				results[index].Plan, results[index].PlanError = collector.lookupPlan(ctx, provider, account)
			}
		}()
	}
	waitGroup.Wait()
	return results
}

// lookupPlan returns the plan, or a redacted message when the lookup failed.
func (collector *Collector) lookupPlan(ctx context.Context, provider string, account config.Account) (*model.Plan, string) {
	ctx, cancel := context.WithTimeout(ctx, planQueryTimeout)
	defer cancel()
	var plan *model.Plan
	var err error
	switch {
	case provider == config.ProviderVolcengine && collector.volcClient != nil:
		plan, err = collector.volcClient.GetCodingPlan(ctx, account.AccessKeyID, account.SecretAccessKey)
	case provider == config.ProviderZhipu && collector.zhipuClient != nil:
		plan, err = collector.zhipuClient.GetCodingPlan(ctx, account.APIKey)
	default:
		err = fmt.Errorf("账号平台 %q 没有可用的客户端", provider)
	}
	if err != nil {
		return nil, redactError(err.Error(), account)
	}
	return plan, ""
}

func redactError(message string, account config.Account) string {
	for _, secret := range []string{account.AccessKeyID, account.SecretAccessKey, account.APIKey} {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "***")
		}
	}
	return message
}
