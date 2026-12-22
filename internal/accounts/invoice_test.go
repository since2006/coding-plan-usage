package accounts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

type fakeInvoicer struct {
	submissions []map[string]model.InvoiceDraft
	outcome     model.InvoiceOutcome
	agreedAt    time.Time
}

var testDraft = model.InvoiceDraft{AmountCents: 29980, Title: "示例公司", TaxNo: "91440101000000000X", Email: "fp@example.com", Project: "*服务*技术服务费"}

func (invoicer *fakeInvoicer) PreviewInvoices(context.Context) []model.InvoicePreview {
	first, second := testDraft, testDraft
	return []model.InvoicePreview{
		{Account: "a", Draft: &first},
		{Account: "b", Draft: &second},
		{Account: "empty", Blocked: "没有可开票金额"},
		{Account: "failed", Error: "secret reason"},
	}
}

func (invoicer *fakeInvoicer) SubmitInvoices(ctx context.Context, confirmed map[string]model.InvoiceDraft, agreedAt time.Time) []model.InvoiceResult {
	invoicer.submissions = append(invoicer.submissions, confirmed)
	invoicer.agreedAt = agreedAt
	results := make([]model.InvoiceResult, 0, len(confirmed))
	for account := range confirmed {
		results = append(results, model.InvoiceResult{Account: account, Outcome: invoicer.outcome, ApplicationNo: "APP-1"})
	}
	return results
}

type invoiceBrowser struct {
	t       *testing.T
	handler *Handler
	now     time.Time
}

func newInvoiceBrowser(t *testing.T, invoicer Invoicer) *invoiceBrowser {
	t.Helper()
	browser := &invoiceBrowser{t: t, now: time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)}
	handler, err := NewHandler(func(context.Context) []model.AccountDetail { return nil }, invoicer, time.UTC,
		slog.New(slog.NewTextHandler(io.Discard, nil)), func() time.Time { return browser.now })
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = testPasswordHash
	browser.handler = handler
	return browser
}

func (browser *invoiceBrowser) do(method string, form url.Values) (int, string) {
	request := httptest.NewRequest(method, InvoicePath, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	request.SetBasicAuth("admin", "test-password")
	response := httptest.NewRecorder()
	browser.handler.ServeHTTP(response, request)
	return response.Code, response.Body.String()
}

func (browser *invoiceBrowser) preview() (string, string) {
	browser.t.Helper()
	status, body := browser.do(http.MethodGet, nil)
	match := regexp.MustCompile(`name="token" value="([0-9a-f]{64})"`).FindStringSubmatch(body)
	if status != http.StatusOK || match == nil {
		browser.t.Fatalf("status = %d, body = %s", status, body)
	}
	return match[1], body
}

func TestInvoicePreviewShowsDraftsWithoutSubmitting(t *testing.T) {
	invoicer := &fakeInvoicer{}
	_, body := newInvoiceBrowser(t, invoicer).preview()
	for _, want := range []string{"2 个账号", "¥599.60", "示例公司", "91440101000000000X", "fp@example.com", "没有可开票金额", "查询失败", `name="agree" value="1" required`} {
		if !strings.Contains(body, want) {
			t.Errorf("preview does not contain %q", want)
		}
	}
	if strings.Contains(body, "secret") || strings.Contains(body, `value="empty"`) || strings.Contains(body, `value="failed"`) {
		t.Errorf("preview leaks an error or offers an unavailable account:\n%s", body)
	}
	if len(invoicer.submissions) != 0 {
		t.Fatal("preview submitted invoices")
	}
}

func TestInvoiceSubmitsSelectedAccountsExactlyOnce(t *testing.T) {
	invoicer := &fakeInvoicer{outcome: model.InvoiceSubmitted}
	browser := newInvoiceBrowser(t, invoicer)
	token, _ := browser.preview()
	form := url.Values{"token": {token}, "agree": {"1"}, "account": {"b"}}
	status, body := browser.do(http.MethodPost, form)
	if status != http.StatusOK || !strings.Contains(body, "申请编号 APP-1") || !strings.Contains(body, "¥299.80") {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if status, _ := browser.do(http.MethodPost, form); status != http.StatusConflict {
		t.Fatalf("repeated submission status = %d", status)
	}
	if want := []map[string]model.InvoiceDraft{{"b": testDraft}}; !reflect.DeepEqual(invoicer.submissions, want) || !invoicer.agreedAt.Equal(browser.now) {
		t.Fatalf("submissions = %+v at %v", invoicer.submissions, invoicer.agreedAt)
	}
}

func TestInvoiceRejectsUnconfirmedForms(t *testing.T) {
	for name, change := range map[string]func(*invoiceBrowser, url.Values){
		"missing token": func(_ *invoiceBrowser, form url.Values) { form.Del("token") },
		"wrong token":   func(_ *invoiceBrowser, form url.Values) { form.Set("token", strings.Repeat("0", 64)) },
		"expired": func(browser *invoiceBrowser, _ url.Values) {
			browser.now = browser.now.Add(previewLifetime + time.Second)
		},
		"superseded preview":  func(browser *invoiceBrowser, _ url.Values) { browser.preview() },
		"no agreement":        func(_ *invoiceBrowser, form url.Values) { form.Del("agree") },
		"no account":          func(_ *invoiceBrowser, form url.Values) { form.Del("account") },
		"unavailable account": func(_ *invoiceBrowser, form url.Values) { form.Add("account", "empty") },
	} {
		t.Run(name, func(t *testing.T) {
			invoicer := &fakeInvoicer{}
			browser := newInvoiceBrowser(t, invoicer)
			token, _ := browser.preview()
			form := url.Values{"token": {token}, "agree": {"1"}, "account": {"a"}}
			change(browser, form)
			if status, _ := browser.do(http.MethodPost, form); status < 400 || len(invoicer.submissions) != 0 {
				t.Fatalf("status = %d, submissions = %d", status, len(invoicer.submissions))
			}
		})
	}
}

func TestInvoiceLocksAccountsWithUnknownOutcome(t *testing.T) {
	browser := newInvoiceBrowser(t, &fakeInvoicer{outcome: model.InvoiceUnknown})
	token, _ := browser.preview()
	_, body := browser.do(http.MethodPost, url.Values{"token": {token}, "agree": {"1"}, "account": {"a"}})
	if !strings.Contains(body, "请不要重复提交") {
		t.Fatalf("result does not warn about the unknown outcome:\n%s", body)
	}
	_, body = browser.preview()
	if strings.Contains(body, `value="a"`) || !strings.Contains(body, `value="b"`) || !strings.Contains(body, "上次提交结果未知") {
		t.Fatalf("uncertain account can be submitted again:\n%s", body)
	}
}

func TestInvoiceRequiresAuthentication(t *testing.T) {
	invoicer := &fakeInvoicer{}
	browser := newInvoiceBrowser(t, invoicer)
	response := httptest.NewRecorder()
	browser.handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, InvoicePath, nil))
	if response.Code != http.StatusUnauthorized || len(invoicer.submissions) != 0 {
		t.Fatalf("status = %d", response.Code)
	}
}

func TestInvoicePreviewAllowsOnlyItsSelectionScript(t *testing.T) {
	browser := newInvoiceBrowser(t, &fakeInvoicer{})
	request := httptest.NewRequest(http.MethodGet, InvoicePath, nil)
	request.SetBasicAuth("admin", "test-password")
	response := httptest.NewRecorder()
	browser.handler.ServeHTTP(response, request)
	body := response.Body.String()
	scripts := regexp.MustCompile(`(?s)<script>(.*?)</script>`).FindAllStringSubmatch(body, -1)
	if len(scripts) != 1 || !strings.Contains(body, `id="select-all"`) || !strings.Contains(body, `type="button" id="invert"`) {
		t.Fatalf("selection controls are missing:\n%s", body)
	}
	sum := sha256.Sum256([]byte(scripts[0][1]))
	want := "; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if got := response.Header().Get("Content-Security-Policy"); !strings.HasSuffix(got, want) {
		t.Fatalf("Content-Security-Policy = %q, want suffix %q", got, want)
	}
}
