package accounts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

// testPasswordHash is the SHA-256 of "test-password".
const testPasswordHash = "c638833f69bbfb3c267afa0a74434812436b8f08a81fd263c6be6871de4f1265"

func serve(t *testing.T, method string, now time.Time, details []model.AccountDetail) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := NewHandler(Options{
		Query:    func(context.Context) ([]model.AccountDetail, error) { return details, nil },
		Location: time.FixedZone("CST", 8*60*60),
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = testPasswordHash
	request := httptest.NewRequest(method, Path, nil)
	request.SetBasicAuth("admin", "test-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestHandlerListsExpiryAndInvoices(t *testing.T) {
	now := time.Date(2027, 1, 10, 1, 0, 0, 0, time.UTC)
	response := serve(t, http.MethodGet, now, []model.AccountDetail{
		{Account: "failed", PlanError: "secret plan reason", InvoiceError: "secret invoice reason"},
		{Account: "later", Plan: &model.Plan{Tier: "Pro", EndAt: now.AddDate(0, 1, 0), AutoRenew: true}, Invoice: &model.Invoice{AvailableCents: 123456780, IssuedCents: 49980, InProgress: true}},
		{Account: "<soon>", Plan: &model.Plan{Tier: "Lite", EndAt: time.Date(2027, 1, 14, 16, 0, 0, 0, time.UTC)}, Invoice: &model.Invoice{AvailableCents: 29980, FrozenCents: 100}},
		{Account: "zhipu", Plan: &model.Plan{Tier: "Max", EndAt: now.AddDate(0, 2, 0), AutoRenew: true}},
	})
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "text/html; charset=utf-8" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d, headers = %v", response.Code, response.Header())
	}
	body := response.Body.String()
	for _, want := range []string{
		"¥1,234,867.60", "未计入 1 个查询失败的账号", "<dd>2027-01-15</dd>", "<dd>1 个</dd>",
		"&lt;soon&gt;", `2027-01-15 <span class="warn">剩 5 天</span>`, `class="warn">未开启`,
		`2027-02-10 <span class="muted">剩 31 天</span>`, "¥1,234,567.80", "申请中", "¥499.80", "冻结 ¥1.00",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q", want)
		}
	}
	if strings.Contains(body, "secret") {
		t.Error("error details must stay in the log")
	}
	previous := -1
	for _, account := range []string{"&lt;soon&gt;", ">later<", ">zhipu<", ">failed<"} {
		index := strings.Index(body, account)
		if index <= previous {
			t.Errorf("account %q is out of order", account)
		}
		previous = index
	}
	if t.Failed() {
		t.Log(body)
	}
}

func TestHandlerSavesPlatformIDs(t *testing.T) {
	for _, problem := range []error{nil, errors.New("database is locked")} {
		store := &fakeStore{problem: problem}
		handler, err := NewHandler(Options{
			Query: func(context.Context) ([]model.AccountDetail, error) {
				return []model.AccountDetail{
					{ID: "id-1", Account: "volc", Invoice: &model.Invoice{PlatformID: "2100000001"}},
					{ID: "id-2", Account: "zhipu", Invoice: &model.Invoice{}},
					{ID: "id-4", Account: "failed", InvoiceError: "denied"},
				}, nil
			},
			Store:  store,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		handler.passwordHash = testPasswordHash
		request := httptest.NewRequest(http.MethodGet, Path, nil)
		request.SetBasicAuth("admin", "test-password")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		// 保存失败不影响页面。
		if response.Code != http.StatusOK || !slices.Equal(store.calls, []string{"platform id-1 2100000001"}) {
			t.Errorf("status = %d, calls = %q", response.Code, store.calls)
		}
	}
}

func TestHandlerRejectsOtherMethods(t *testing.T) {
	response := serve(t, http.MethodPost, time.Now(), nil)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("status = %d, Allow = %q", response.Code, response.Header().Get("Allow"))
	}
}

func TestHandlerRequiresBasicAuthBeforeQuerying(t *testing.T) {
	handler, err := NewHandler(Options{Query: func(context.Context) ([]model.AccountDetail, error) {
		t.Error("unauthorized request must not query accounts")
		return nil, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = testPasswordHash
	for name, authenticate := range map[string]func(*http.Request){
		"missing":          func(*http.Request) {},
		"wrong username":   func(request *http.Request) { request.SetBasicAuth("root", "test-password") },
		"wrong password":   func(request *http.Request) { request.SetBasicAuth("admin", "wrong") },
		"empty password":   func(request *http.Request) { request.SetBasicAuth("admin", "") },
		"hash as password": func(request *http.Request) { request.SetBasicAuth("admin", testPasswordHash) },
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, Path, nil)
			authenticate(request)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || !strings.HasPrefix(response.Header().Get("WWW-Authenticate"), "Basic ") {
				t.Fatalf("status = %d, headers = %v", response.Code, response.Header())
			}
		})
	}
}

func TestRemainingDaysCountsCalendarDays(t *testing.T) {
	now := time.Date(2027, 1, 10, 23, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		endAt   time.Time
		expired bool
		want    string
	}{
		{endAt: now.Add(30 * time.Minute), want: "今天到期"},
		{endAt: now.Add(2 * time.Hour), want: "剩 1 天"},
		{endAt: now.Add(-time.Hour), expired: true, want: "已到期"},
	} {
		if got := remainingDays(test.endAt, now, test.expired); got != test.want {
			t.Errorf("remainingDays(%v) = %q, want %q", test.endAt, got, test.want)
		}
	}
}

func TestNewHandlerRejectsNilQuery(t *testing.T) {
	if _, err := NewHandler(Options{}); err == nil {
		t.Fatal("expected nil query error")
	}
}

func TestHandlerRejectsLoginsWithoutConfiguredPassword(t *testing.T) {
	handler, err := NewHandler(Options{Query: func(context.Context) ([]model.AccountDetail, error) {
		t.Error("query ran without authentication")
		return nil, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = ""
	for _, password := range []string{"", "test-password"} {
		request := httptest.NewRequest(http.MethodGet, Path, nil)
		request.SetBasicAuth("admin", password)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusUnauthorized {
			t.Errorf("password %q: status = %d", password, response.Code)
		}
	}
}
