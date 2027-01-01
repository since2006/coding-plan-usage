package collector

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/model"
)

type fakeUsageClient struct {
	plan       *model.Plan
	planErr    error
	planCalls  atomic.Int32
	invoiceErr error
	active     atomic.Int32
	maxActive  atomic.Int32
}

func (client *fakeUsageClient) GetCodingPlanUsage(_ context.Context, accessKeyID, secretAccessKey string) (model.Usage, error) {
	active := client.active.Add(1)
	defer client.active.Add(-1)
	for {
		current := client.maxActive.Load()
		if active <= current || client.maxActive.CompareAndSwap(current, active) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	if accessKeyID == "bad-ak" {
		return model.Usage{}, errors.New("AccessDenied for bad-ak with bad-sk")
	}
	return model.Usage{Status: "Running"}, nil
}

func (client *fakeUsageClient) GetCodingPlan(ctx context.Context, _, _ string) (*model.Plan, error) {
	client.planCalls.Add(1)
	if _, limited := ctx.Deadline(); !limited {
		return nil, errors.New("plan query must have its own deadline")
	}
	return client.plan, client.planErr
}

func (client *fakeUsageClient) GetInvoice(context.Context, string, string) (*model.Invoice, error) {
	if client.invoiceErr != nil {
		return nil, client.invoiceErr
	}
	return &model.Invoice{AvailableCents: 29980}, nil
}

func (client *fakeUsageClient) PrepareInvoice(_ context.Context, accessKeyID, _ string) (*model.InvoiceDraft, error) {
	switch accessKeyID {
	case "blocked-ak":
		return nil, &model.InvoiceBlockedError{Reason: "没有可开票金额"}
	case "bad-ak":
		return nil, errors.New("denied for bad-ak")
	}
	return &model.InvoiceDraft{AmountCents: 100}, nil
}

func (client *fakeUsageClient) SubmitInvoice(_ context.Context, accessKeyID, _ string, confirmed model.InvoiceDraft, _ time.Time) (string, error) {
	switch accessKeyID {
	case "unknown-ak":
		return "", &model.InvoiceUnknownError{Err: errors.New("timeout for unknown-ak")}
	case "bad-ak":
		return "", errors.New("denied for bad-ak")
	}
	return "APP-" + strconv.FormatInt(confirmed.AmountCents, 10), nil
}

type fakeZhipuUsageClient struct {
	usage     *model.Usage
	plan      *model.Plan
	planErr   error
	planCalls atomic.Int32
	calls     atomic.Int32
}

func (client *fakeZhipuUsageClient) GetCodingPlanUsage(_ context.Context, apiKey string) (model.Usage, error) {
	client.calls.Add(1)
	if client.usage != nil {
		return *client.usage, nil
	}
	return model.Usage{}, errors.New("invalid api key " + apiKey)
}

func (client *fakeZhipuUsageClient) GetInvoice(context.Context, string) (*model.Invoice, error) {
	return &model.Invoice{AvailableCents: 141707}, nil
}

func (client *fakeZhipuUsageClient) PrepareInvoice(context.Context, string) (*model.InvoiceDraft, error) {
	return &model.InvoiceDraft{AmountCents: 200}, nil
}

func (client *fakeZhipuUsageClient) SubmitInvoice(_ context.Context, apiKey string, confirmed model.InvoiceDraft) error {
	if confirmed.AmountCents != 200 {
		return errors.New("unexpected draft for " + apiKey)
	}
	return nil
}

func (client *fakeZhipuUsageClient) GetCodingPlan(context.Context, string) (*model.Plan, error) {
	client.planCalls.Add(1)
	return client.plan, client.planErr
}

func TestCollectorLimitsConcurrencyAndRedactsCredentials(t *testing.T) {
	accounts := make([]config.Account, 0, 8)
	for index := 0; index < 7; index++ {
		accounts = append(accounts, config.Account{Name: string(rune('a' + index)), AccessKeyID: "ak", SecretAccessKey: "sk"})
	}
	accounts = append(accounts, config.Account{Name: "bad", AccessKeyID: "bad-ak", SecretAccessKey: "bad-sk"})
	client := &fakeUsageClient{}
	collector := New(accounts, client, WithMaxConcurrency(3))
	results := collector.Collect(context.Background())
	if got := client.maxActive.Load(); got > 3 {
		t.Fatalf("max concurrency = %d", got)
	}
	if len(results) != len(accounts) {
		t.Fatalf("result count = %d", len(results))
	}
	if results[7].Error != "AccessDenied for *** with ***" {
		t.Fatalf("redacted error = %q", results[7].Error)
	}
}

func TestCollectorDispatchesZhipuAccountAndRedactsAPIKey(t *testing.T) {
	zhipuClient := &fakeZhipuUsageClient{}
	accounts := []config.Account{
		{Name: "volc", Provider: config.ProviderVolcengine, AccessKeyID: "ak", SecretAccessKey: "sk"},
		{Name: "zhipu", Provider: config.ProviderZhipu, APIKey: "secret-zhipu-key"},
	}
	collector := New(accounts, &fakeUsageClient{}, WithZhipuClient(zhipuClient))
	results := collector.Collect(context.Background())
	if got := zhipuClient.calls.Load(); got != 1 {
		t.Fatalf("zhipu calls = %d, want 1", got)
	}
	if results[0].Status != "Running" {
		t.Fatalf("volc result = %+v", results[0])
	}
	if got, want := results[1].Error, "invalid api key ***"; got != want {
		t.Fatalf("zhipu error = %q, want %q", got, want)
	}
}

func TestCollectorAttachesPlanOnlyToSuccessfulVolcAccounts(t *testing.T) {
	client := &fakeUsageClient{plan: &model.Plan{Tier: "Pro"}}
	results := New([]config.Account{
		{Name: "volc", AccessKeyID: "ak", SecretAccessKey: "sk"},
		{Name: "bad", AccessKeyID: "bad-ak", SecretAccessKey: "bad-sk"},
		{Name: "zhipu", Provider: config.ProviderZhipu, APIKey: "key"},
	}, client, WithZhipuClient(&fakeZhipuUsageClient{})).Collect(context.Background())
	if results[0].Plan == nil || results[0].Plan.Tier != "Pro" || results[0].PlanError != "" {
		t.Fatalf("volc result = %+v", results[0])
	}
	if results[1].Plan != nil || results[2].Plan != nil || client.planCalls.Load() != 1 {
		t.Fatalf("results = %+v, plan calls = %d", results, client.planCalls.Load())
	}
}

func TestCollectorKeepsUsageWhenPlanQueryFails(t *testing.T) {
	client := &fakeUsageClient{planErr: errors.New("AccessDenied for my-ak with my-sk")}
	result := New([]config.Account{{Name: "volc", AccessKeyID: "my-ak", SecretAccessKey: "my-sk"}}, client).Collect(context.Background())[0]
	if result.Error != "" || result.Status != "Running" || result.Plan != nil {
		t.Fatalf("result = %+v", result)
	}
	if result.PlanError != "AccessDenied for *** with ***" {
		t.Fatalf("plan error = %q", result.PlanError)
	}
}

func TestCollectorAttachesZhipuPlan(t *testing.T) {
	accounts := []config.Account{{Name: "zhipu", Provider: config.ProviderZhipu, APIKey: "my-key"}}
	client := &fakeZhipuUsageClient{usage: &model.Usage{Status: "max"}, plan: &model.Plan{Tier: "Max"}}
	result := New(accounts, nil, WithZhipuClient(client)).Collect(context.Background())[0]
	if result.Plan == nil || result.Plan.Tier != "Max" || result.PlanError != "" {
		t.Fatalf("result = %+v", result)
	}

	client = &fakeZhipuUsageClient{usage: &model.Usage{Status: "max"}, planErr: errors.New("denied for my-key")}
	result = New(accounts, nil, WithZhipuClient(client)).Collect(context.Background())[0]
	if result.Error != "" || result.Status != "max" || result.PlanError != "denied for ***" {
		t.Fatalf("result = %+v", result)
	}

	client = &fakeZhipuUsageClient{}
	New(accounts, nil, WithZhipuClient(client)).Collect(context.Background())
	if got := client.planCalls.Load(); got != 0 {
		t.Fatalf("plan calls after failed usage query = %d, want 0", got)
	}
}

func TestCollectDetailsQueriesPlanAndInvoiceIndependently(t *testing.T) {
	accounts := []config.Account{
		{Name: "volc", AccessKeyID: "my-ak", SecretAccessKey: "my-sk"},
		{Name: "zhipu", Provider: config.ProviderZhipu, APIKey: "my-key"},
	}
	volcClient := &fakeUsageClient{planErr: errors.New("plan denied for my-ak")}
	zhipuClient := &fakeZhipuUsageClient{plan: &model.Plan{Tier: "Max"}}
	details := New(accounts, volcClient, WithZhipuClient(zhipuClient)).CollectDetails(context.Background())
	if got := details[0]; got.Account != "volc" || got.Provider != config.ProviderVolcengine || got.PlanError != "plan denied for ***" || got.Invoice == nil || got.Invoice.AvailableCents != 29980 {
		t.Fatalf("volc detail = %+v", got)
	}
	if got := details[1]; got.Account != "zhipu" || got.Plan == nil || got.Invoice == nil || got.Invoice.AvailableCents != 141707 || got.InvoiceError != "" {
		t.Fatalf("zhipu detail = %+v", got)
	}
	if zhipuClient.calls.Load() != 0 || volcClient.maxActive.Load() != 0 {
		t.Fatal("details must not query usage")
	}

	volcClient = &fakeUsageClient{plan: &model.Plan{Tier: "Pro"}, invoiceErr: errors.New("invoice denied for my-sk")}
	detail := New(accounts[:1], volcClient).CollectDetails(context.Background())[0]
	if detail.Plan == nil || detail.Invoice != nil || detail.InvoiceError != "invoice denied for ***" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestInvoicingCoversOnlySelectedAccounts(t *testing.T) {
	collector := New([]config.Account{
		{Name: "ok", AccessKeyID: "ok-ak"},
		{Name: "blocked", AccessKeyID: "blocked-ak"},
		{Name: "bad", AccessKeyID: "bad-ak"},
		{Name: "unknown", AccessKeyID: "unknown-ak"},
		{Name: "zhipu", Provider: config.ProviderZhipu, APIKey: "key"},
	}, &fakeUsageClient{}, WithZhipuClient(&fakeZhipuUsageClient{}))

	draft := model.InvoiceDraft{AmountCents: 100}
	wantPreviews := []model.InvoicePreview{
		{Account: "ok", Draft: &draft},
		{Account: "blocked", Blocked: "没有可开票金额"},
		{Account: "bad", Error: "denied for ***"},
		{Account: "unknown", Draft: &draft},
		{Account: "zhipu", Draft: &model.InvoiceDraft{AmountCents: 200}},
	}
	if got := collector.PreviewInvoices(context.Background()); !reflect.DeepEqual(got, wantPreviews) {
		t.Fatalf("previews = %+v", got)
	}

	wantResults := []model.InvoiceResult{
		{Account: "ok", Outcome: model.InvoiceSubmitted, ApplicationNo: "APP-100"},
		{Account: "bad", Outcome: model.InvoiceNotSubmitted, Message: "denied for ***"},
		{Account: "unknown", Outcome: model.InvoiceUnknown, Message: "timeout for ***"},
		{Account: "zhipu", Outcome: model.InvoiceSubmitted},
	}
	got := collector.SubmitInvoices(context.Background(), map[string]model.InvoiceDraft{"ok": draft, "bad": draft, "unknown": draft, "zhipu": {AmountCents: 200}}, time.Now())
	if !reflect.DeepEqual(got, wantResults) {
		t.Fatalf("results = %+v", got)
	}
}

type fakeChatGPTClient struct {
	accounts []model.ChatGPTAccount
	listErr  error
}

func (client fakeChatGPTClient) Accounts(context.Context) ([]model.ChatGPTAccount, error) {
	return client.accounts, client.listErr
}

func (client fakeChatGPTClient) GetCodingPlanUsage(_ context.Context, id string) (model.Usage, error) {
	if id == "id-2" {
		return model.Usage{}, errors.New("需要重新授权")
	}
	return model.Usage{Status: "plus"}, nil
}

func TestCollectorAppendsAuthorizedChatGPTAccounts(t *testing.T) {
	accounts := []config.Account{{Name: "volc", AccessKeyID: "ak", SecretAccessKey: "sk"}}
	client := &fakeChatGPTClient{accounts: []model.ChatGPTAccount{{ID: "id-1", Name: "gpt"}, {ID: "id-2", Name: "expired"}}}
	volcClient := &fakeUsageClient{}
	collector := New(accounts, volcClient, WithChatGPTClient(client))
	summary := func() []string {
		var lines []string
		for _, usage := range collector.Collect(context.Background()) {
			lines = append(lines, usage.Provider+"|"+usage.ID+"|"+usage.Account+"|"+usage.Status+"|"+usage.Error+"|"+usage.PlanError)
		}
		return lines
	}
	want := []string{"volcengine||volc|Running||", "chatgpt|id-1|gpt|plus||", "chatgpt|id-2|expired||需要重新授权|"}
	if got := summary(); !reflect.DeepEqual(got, want) {
		t.Fatalf("results = %q", got)
	}
	// 运行期间在页面上增删账号后，下一次查询立即生效。
	client.accounts = nil
	if got := summary(); !reflect.DeepEqual(got, want[:1]) {
		t.Fatalf("results = %q", got)
	}
	client.listErr = errors.New("database is locked")
	if got := summary(); !reflect.DeepEqual(got, []string{want[0], "chatgpt||ChatGPT||database is locked|"}) {
		t.Fatalf("results = %q", got)
	}
	// ChatGPT 没有到期日期和发票，不出现在账号信息和开票里。
	if details := collector.CollectDetails(context.Background()); len(details) != 1 {
		t.Fatalf("details = %+v", details)
	}
}
