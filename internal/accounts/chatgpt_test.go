package accounts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"coding-plan-usage/internal/model"
)

type fakeChatGPT struct {
	pending  bool
	problem  error
	usageErr error
	calls    []string
}

func (fake *fakeChatGPT) Accounts(context.Context) ([]model.ChatGPTAccount, error) {
	return []model.ChatGPTAccount{
		{Name: "<main>", Identity: model.ChatGPTIdentity{Email: "a@example.com", PlanType: "plus"}},
		{Name: "old", ReauthReason: "refresh_token_expired"},
	}, fake.problem
}

func (fake *fakeChatGPT) Authorize(_ context.Context, name string, reauthorize bool) (string, error) {
	call := "authorize " + name
	if reauthorize {
		call = "re" + call
	}
	fake.calls = append(fake.calls, call)
	return "state&1", fake.problem
}

func (fake *fakeChatGPT) Pending(state string) (model.ChatGPTAuthorization, bool) {
	return model.ChatGPTAuthorization{State: state, Name: "main", URL: "https://auth.openai.com/oauth/authorize?a=1&b=2"}, fake.pending
}

func (fake *fakeChatGPT) Complete(_ context.Context, state, callback string) (string, error) {
	fake.calls = append(fake.calls, "complete "+state+" "+callback)
	return "main", fake.problem
}

func (fake *fakeChatGPT) Delete(_ context.Context, name string) error {
	fake.calls = append(fake.calls, "delete "+name)
	return fake.problem
}

func (fake *fakeChatGPT) GetCodingPlanUsage(context.Context, string) (model.Usage, error) {
	if fake.usageErr != nil {
		return model.Usage{}, fake.usageErr
	}
	return model.Usage{Periods: []model.Period{{Level: model.LevelWeekly, Percent: 42}}}, nil
}

// requestChatGPT sends a GET for target, or a POST when form is set. The valid
// form token is filled in unless the form brings its own.
func requestChatGPT(t *testing.T, fake ChatGPTManager, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var options []Option
	if fake != nil {
		options = append(options, WithChatGPT(fake))
	}
	handler, err := NewHandler(func(context.Context) []model.AccountDetail { return nil }, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, options...)
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = testPasswordHash
	request := httptest.NewRequest(http.MethodGet, target, nil)
	if form != nil {
		if !form.Has("token") {
			form.Set("token", handler.formToken)
		}
		request = httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	request.SetBasicAuth("admin", "test-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestChatGPTPageListsAccounts(t *testing.T) {
	response := requestChatGPT(t, &fakeChatGPT{}, ChatGPTPath, nil)
	body := response.Body.String()
	for _, want := range []string{"&lt;main&gt;", "a@example.com", "plus", "正常", "需要重新授权", "refresh_token_expired", "/accounts/chatgpt?delete=%3cmain%3e"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q", want)
		}
	}
	if response.Code != http.StatusOK || t.Failed() {
		t.Fatalf("status = %d, body = %s", response.Code, body)
	}
}

func TestChatGPTPageIsOptional(t *testing.T) {
	if response := requestChatGPT(t, nil, ChatGPTPath, nil); response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if body := requestChatGPT(t, nil, Path, nil).Body.String(); strings.Contains(body, ChatGPTPath) {
		t.Fatal("the accounts page must not link to a disabled page")
	}
	if body := requestChatGPT(t, &fakeChatGPT{}, Path, nil).Body.String(); !strings.Contains(body, ChatGPTPath) {
		t.Fatal("the accounts page must link to the ChatGPT page")
	}
}

func TestChatGPTPageRejectsForgedForms(t *testing.T) {
	for _, token := range []string{"", "forged"} {
		fake := &fakeChatGPT{}
		response := requestChatGPT(t, fake, ChatGPTPath, url.Values{"action": {"delete"}, "name": {"main"}, "token": {token}})
		if response.Code != http.StatusForbidden || len(fake.calls) != 0 {
			t.Errorf("token %q: status = %d, calls = %v", token, response.Code, fake.calls)
		}
	}
}

func TestChatGPTPageActions(t *testing.T) {
	for _, test := range []struct{ action, call, location string }{
		{"authorize", "authorize main", ChatGPTPath + "?state=state%261"},
		{"reauthorize", "reauthorize main", ChatGPTPath + "?state=state%261"},
		{"delete", "delete main", ChatGPTPath},
	} {
		fake := &fakeChatGPT{}
		response := requestChatGPT(t, fake, ChatGPTPath, url.Values{"action": {test.action}, "name": {"main"}})
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") != test.location || len(fake.calls) != 1 || fake.calls[0] != test.call {
			t.Errorf("%s: status = %d, location = %q, calls = %v", test.action, response.Code, response.Header().Get("Location"), fake.calls)
		}
		response = requestChatGPT(t, &fakeChatGPT{problem: errors.New("名称冲突")}, ChatGPTPath, url.Values{"action": {test.action}, "name": {"main"}})
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "名称冲突") {
			t.Errorf("%s failure: status = %d", test.action, response.Code)
		}
	}
	if response := requestChatGPT(t, &fakeChatGPT{}, ChatGPTPath+"?delete=main", nil); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "确认删除") {
		t.Errorf("confirmation status = %d", response.Code)
	}
}

func TestChatGPTPageCompletesAuthorization(t *testing.T) {
	page := requestChatGPT(t, &fakeChatGPT{pending: true}, ChatGPTPath+"?state=abc", nil)
	if body := page.Body.String(); page.Code != http.StatusOK || !strings.Contains(body, "https://auth.openai.com/oauth/authorize?a=1&amp;b=2") || !strings.Contains(body, `name="state" value="abc"`) {
		t.Fatalf("status = %d, body = %s", page.Code, body)
	}
	if expired := requestChatGPT(t, &fakeChatGPT{}, ChatGPTPath+"?state=abc", nil); expired.Code != http.StatusNotFound {
		t.Fatalf("expired status = %d", expired.Code)
	}

	form := func() url.Values {
		return url.Values{"action": {"complete"}, "state": {"abc"}, "callback": {"http://localhost:1455/?code=1"}}
	}
	fake := &fakeChatGPT{}
	done := requestChatGPT(t, fake, ChatGPTPath, form())
	if body := done.Body.String(); done.Code != http.StatusOK || !strings.Contains(body, "授权成功") || !strings.Contains(body, "42.0%") || fake.calls[0] != "complete abc http://localhost:1455/?code=1" {
		t.Fatalf("status = %d, calls = %v, body = %s", done.Code, fake.calls, body)
	}
	unverified := requestChatGPT(t, &fakeChatGPT{usageErr: errors.New("HTTP 403")}, ChatGPTPath, form())
	if body := unverified.Body.String(); unverified.Code != http.StatusOK || !strings.Contains(body, "凭证已保存") || !strings.Contains(body, "HTTP 403") {
		t.Fatalf("status = %d, body = %s", unverified.Code, body)
	}
	// 粘贴错误时留在授权页面，换取失败时需要重新开始。
	retry := requestChatGPT(t, &fakeChatGPT{pending: true, problem: errors.New("地址不完整")}, ChatGPTPath, form())
	if body := retry.Body.String(); retry.Code != http.StatusBadRequest || !strings.Contains(body, "地址不完整") || !strings.Contains(body, "<textarea") {
		t.Fatalf("status = %d, body = %s", retry.Code, body)
	}
	failed := requestChatGPT(t, &fakeChatGPT{problem: errors.New("HTTP 401")}, ChatGPTPath, form())
	if body := failed.Body.String(); failed.Code != http.StatusBadRequest || !strings.Contains(body, "HTTP 401") || strings.Contains(body, "<textarea") {
		t.Fatalf("status = %d, body = %s", failed.Code, body)
	}
}
