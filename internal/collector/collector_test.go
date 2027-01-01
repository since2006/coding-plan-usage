package collector

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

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
	return &model.Invoice{AvailableCents: 29980, PlatformID: "volc-id"}, nil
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

// accountList 返回副本，与数据库一样每次都是新的切片。
type accountList []model.Account

func (accounts accountList) Accounts(context.Context) ([]model.Account, error) {
	return slices.Clone(accounts), nil
}

func volcAccount(name, accessKeyID, secretAccessKey string) model.Account {
	return model.Account{ID: "id-" + name, Provider: model.ProviderVolcengine, Name: name, Credentials: model.Credentials{AccessKeyID: accessKeyID, SecretAccessKey: secretAccessKey}}
}

func zhipuAccount(name, apiKey string) model.Account {
	return model.Account{ID: "id-" + name, Provider: model.ProviderZhipu, Name: name, Credentials: model.Credentials{APIKey: apiKey}}
}

func collect(t *testing.T, collector *Collector) []model.AccountUsage {
	t.Helper()
	usages, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return usages
}

func TestCollectorLimitsConcurrencyAndRedactsCredentials(t *testing.T) {
	accounts := make(accountList, 0, 8)
	for index := 0; index < 7; index++ {
		accounts = append(accounts, volcAccount(string(rune('a'+index)), "ak", "sk"))
	}
	accounts = append(accounts, volcAccount("bad", "bad-ak", "bad-sk"))
	client := &fakeUsageClient{}
	collector := New(accounts, client, WithMaxConcurrency(3))
	results := collect(t, collector)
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
	accounts := accountList{
		volcAccount("volc", "ak", "sk"),
		zhipuAccount("zhipu", "secret-zhipu-key"),
	}
	collector := New(accounts, &fakeUsageClient{}, WithZhipuClient(zhipuClient))
	results := collect(t, collector)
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
	results := collect(t, New(accountList{
		volcAccount("volc", "ak", "sk"),
		volcAccount("bad", "bad-ak", "bad-sk"),
		zhipuAccount("zhipu", "key"),
	}, client, WithZhipuClient(&fakeZhipuUsageClient{})))
	if results[0].Plan == nil || results[0].Plan.Tier != "Pro" || results[0].PlanError != "" {
		t.Fatalf("volc result = %+v", results[0])
	}
	if results[1].Plan != nil || results[2].Plan != nil || client.planCalls.Load() != 1 {
		t.Fatalf("results = %+v, plan calls = %d", results, client.planCalls.Load())
	}
}

func TestCollectorKeepsUsageWhenPlanQueryFails(t *testing.T) {
	client := &fakeUsageClient{planErr: errors.New("AccessDenied for my-ak with my-sk")}
	result := collect(t, New(accountList{volcAccount("volc", "my-ak", "my-sk")}, client))[0]
	if result.Error != "" || result.Status != "Running" || result.Plan != nil {
		t.Fatalf("result = %+v", result)
	}
	if result.PlanError != "AccessDenied for *** with ***" {
		t.Fatalf("plan error = %q", result.PlanError)
	}
}

func TestCollectorAttachesZhipuPlan(t *testing.T) {
	accounts := accountList{zhipuAccount("zhipu", "my-key")}
	client := &fakeZhipuUsageClient{usage: &model.Usage{Status: "max"}, plan: &model.Plan{Tier: "Max"}}
	result := collect(t, New(accounts, nil, WithZhipuClient(client)))[0]
	if result.Plan == nil || result.Plan.Tier != "Max" || result.PlanError != "" {
		t.Fatalf("result = %+v", result)
	}

	client = &fakeZhipuUsageClient{usage: &model.Usage{Status: "max"}, planErr: errors.New("denied for my-key")}
	result = collect(t, New(accounts, nil, WithZhipuClient(client)))[0]
	if result.Error != "" || result.Status != "max" || result.PlanError != "denied for ***" {
		t.Fatalf("result = %+v", result)
	}

	client = &fakeZhipuUsageClient{}
	collect(t, New(accounts, nil, WithZhipuClient(client)))
	if got := client.planCalls.Load(); got != 0 {
		t.Fatalf("plan calls after failed usage query = %d, want 0", got)
	}
}

func TestCollectDetailsQueriesPlanAndInvoiceIndependently(t *testing.T) {
	accounts := accountList{
		volcAccount("volc", "my-ak", "my-sk"),
		zhipuAccount("zhipu", "my-key"),
	}
	volcClient := &fakeUsageClient{planErr: errors.New("plan denied for my-ak")}
	zhipuClient := &fakeZhipuUsageClient{plan: &model.Plan{Tier: "Max", PlatformID: "zhipu-id"}}
	details, err := New(accounts, volcClient, WithZhipuClient(zhipuClient)).CollectDetails(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := details[0]; got.ID != "id-volc" || got.PlatformID != "volc-id" || got.Account != "volc" || got.Provider != model.ProviderVolcengine || got.PlanError != "plan denied for ***" || got.Invoice == nil || got.Invoice.AvailableCents != 29980 {
		t.Fatalf("volc detail = %+v", got)
	}
	if got := details[1]; got.Account != "zhipu" || got.PlatformID != "zhipu-id" || got.Plan == nil || got.Invoice == nil || got.Invoice.AvailableCents != 141707 || got.InvoiceError != "" {
		t.Fatalf("zhipu detail = %+v", got)
	}
	if zhipuClient.calls.Load() != 0 || volcClient.maxActive.Load() != 0 {
		t.Fatal("details must not query usage")
	}

	volcClient = &fakeUsageClient{plan: &model.Plan{Tier: "Pro"}, invoiceErr: errors.New("invoice denied for my-sk")}
	if details, err = New(accounts[:1], volcClient).CollectDetails(context.Background()); err != nil {
		t.Fatal(err)
	}
	detail := details[0]
	if detail.Plan == nil || detail.PlatformID != "" || detail.Invoice != nil || detail.InvoiceError != "invoice denied for ***" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestCheckAccountAddsPlatformID(t *testing.T) {
	volcClient := &fakeUsageClient{plan: &model.Plan{Tier: "Pro"}}
	zhipuClient := &fakeZhipuUsageClient{usage: &model.Usage{Status: "max"}, plan: &model.Plan{Tier: "Max", PlatformID: "zhipu-id"}}
	collector := New(accountList{}, volcClient, WithZhipuClient(zhipuClient), WithChatGPTClient(fakeChatGPTClient{}))
	for _, test := range []struct {
		account model.Account
		want    string
	}{
		{volcAccount("volc", "ak", "sk"), "volc-id"},
		{zhipuAccount("zhipu", "key"), "zhipu-id"},
		{model.Account{ID: "id-gpt", Provider: model.ProviderChatGPT, Name: "gpt"}, ""},
		{volcAccount("bad", "bad-ak", "bad-sk"), ""},
	} {
		if got := collector.CheckAccount(context.Background(), test.account); got.PlatformID != test.want || got.Account != test.account.Name {
			t.Errorf("%s: usage = %+v, want ID %q", test.account.Name, got, test.want)
		}
	}
	// 没有开票权限时只是没有 ID，用量照常显示。
	volcClient.invoiceErr = errors.New("denied")
	if got := collector.CheckAccount(context.Background(), volcAccount("volc", "ak", "sk")); got.Error != "" || got.Status != "Running" || got.PlatformID != "" {
		t.Errorf("usage = %+v", got)
	}
}

func TestInvoicingCoversOnlySelectedAccounts(t *testing.T) {
	collector := New(accountList{
		volcAccount("ok", "ok-ak", ""),
		volcAccount("blocked", "blocked-ak", ""),
		volcAccount("bad", "bad-ak", ""),
		volcAccount("unknown", "unknown-ak", ""),
		zhipuAccount("zhipu", "key"),
	}, &fakeUsageClient{}, WithZhipuClient(&fakeZhipuUsageClient{}))

	draft := model.InvoiceDraft{AmountCents: 100}
	wantPreviews := []model.InvoicePreview{
		{ID: "id-ok", Account: "ok", Draft: &draft},
		{ID: "id-blocked", Account: "blocked", Blocked: "没有可开票金额"},
		{ID: "id-bad", Account: "bad", Error: "denied for ***"},
		{ID: "id-unknown", Account: "unknown", Draft: &draft},
		{ID: "id-zhipu", Account: "zhipu", Draft: &model.InvoiceDraft{AmountCents: 200}},
	}
	if got, err := collector.PreviewInvoices(context.Background()); err != nil || !reflect.DeepEqual(got, wantPreviews) {
		t.Fatalf("previews = %+v, %v", got, err)
	}

	wantResults := []model.InvoiceResult{
		{ID: "id-ok", Account: "ok", Outcome: model.InvoiceSubmitted, ApplicationNo: "APP-100"},
		{ID: "id-bad", Account: "bad", Outcome: model.InvoiceNotSubmitted, Message: "denied for ***"},
		{ID: "id-unknown", Account: "unknown", Outcome: model.InvoiceUnknown, Message: "timeout for ***"},
		{ID: "id-zhipu", Account: "zhipu", Outcome: model.InvoiceSubmitted},
	}
	got, err := collector.SubmitInvoices(context.Background(), map[string]model.InvoiceDraft{"id-ok": draft, "id-bad": draft, "id-unknown": draft, "id-zhipu": {AmountCents: 200}}, time.Now())
	if err != nil || !reflect.DeepEqual(got, wantResults) {
		t.Fatalf("results = %+v, %v", got, err)
	}
}

type fakeChatGPTClient struct{}

func (fakeChatGPTClient) GetCodingPlanUsage(_ context.Context, id string) (model.Usage, error) {
	if id == "id-expired" {
		return model.Usage{}, errors.New("需要重新授权")
	}
	return model.Usage{Status: "plus"}, nil
}

func TestCollectorQueriesChatGPTByID(t *testing.T) {
	accounts := accountList{
		{ID: "id-gpt", Provider: model.ProviderChatGPT, Name: "gpt"},
		volcAccount("volc", "ak", "sk"),
		{ID: "id-expired", Provider: model.ProviderChatGPT, Name: "expired"},
	}
	collector := New(accounts, &fakeUsageClient{}, WithChatGPTClient(fakeChatGPTClient{}))
	var got []string
	for _, usage := range collect(t, collector) {
		got = append(got, usage.Provider+"|"+usage.ID+"|"+usage.Account+"|"+usage.Status+"|"+usage.Error+"|"+usage.PlanError)
	}
	if want := []string{"chatgpt|id-gpt|gpt|plus||", "volcengine|id-volc|volc|Running||", "chatgpt|id-expired|expired||需要重新授权|"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("results = %q", got)
	}
	// ChatGPT 没有到期日期和发票，不出现在账号信息和开票里。
	if details, err := collector.CollectDetails(context.Background()); err != nil || len(details) != 1 || details[0].Account != "volc" {
		t.Fatalf("details = %+v, %v", details, err)
	}
}

type brokenSource struct{}

func (brokenSource) Accounts(context.Context) ([]model.Account, error) {
	return nil, errors.New("database is locked")
}

func TestCollectorReportsUnreadableAccounts(t *testing.T) {
	ctx := context.Background()
	collector := New(brokenSource{}, &fakeUsageClient{})
	_, usageErr := collector.Collect(ctx)
	_, detailErr := collector.CollectDetails(ctx)
	_, previewErr := collector.PreviewInvoices(ctx)
	_, submitErr := collector.SubmitInvoices(ctx, nil, time.Now())
	for _, err := range []error{usageErr, detailErr, previewErr, submitErr} {
		if err == nil {
			t.Error("an unreadable account list must be reported")
		}
	}
}
