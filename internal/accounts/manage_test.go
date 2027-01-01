package accounts

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"coding-plan-usage/internal/model"
)

type fakeStore struct {
	problem error
	calls   []string
}

var storedAccounts = []model.Account{
	{ID: "id-1", Provider: model.ProviderVolcengine, Name: "<main>", PlatformID: "2100000001", Credentials: model.Credentials{AccessKeyID: "stored-ak", SecretAccessKey: "stored-sk"}},
	{ID: "id-2", Provider: model.ProviderZhipu, Name: "zhipu", Credentials: model.Credentials{APIKey: "stored-key"}},
	{ID: "id-3", Provider: model.ProviderChatGPT, Name: "gpt", ReauthReason: "refresh_token_expired", Credentials: model.Credentials{ChatGPT: model.ChatGPTLogin{Email: "a@example.com", AccessToken: "stored-access", RefreshToken: "stored-refresh"}}},
}

func (fake *fakeStore) record(parts ...string) error {
	fake.calls = append(fake.calls, strings.Join(parts, " "))
	return fake.problem
}

func (fake *fakeStore) Accounts(context.Context) ([]model.Account, error) {
	return storedAccounts, fake.problem
}

func (fake *fakeStore) Account(_ context.Context, id string) (model.Account, error) {
	for _, account := range storedAccounts {
		if account.ID == id {
			return account, nil
		}
	}
	return model.Account{}, errors.New("账号不存在")
}

func (fake *fakeStore) AddAccount(_ context.Context, account model.Account) (model.Account, error) {
	account.ID = "id-new"
	return account, fake.record("add", account.Provider, account.Name, account.AccessKeyID, account.SecretAccessKey, account.APIKey)
}

func (fake *fakeStore) RenameAccount(_ context.Context, id, name string) error {
	return fake.record("rename", id, name)
}

func (fake *fakeStore) SaveCredentials(_ context.Context, id string, credentials model.Credentials) error {
	return fake.record("save", id, credentials.AccessKeyID, credentials.SecretAccessKey, credentials.APIKey)
}

func (fake *fakeStore) SavePlatformID(_ context.Context, id, platformID string) error {
	return fake.record("platform", id, platformID)
}

func (fake *fakeStore) DeleteAccount(_ context.Context, id string) error {
	return fake.record("delete", id)
}

// fakeAuthorizer records its calls in the same list as the store.
type fakeAuthorizer struct {
	*fakeStore
	pending bool
}

func (fake fakeAuthorizer) Authorize(_ context.Context, name string) (string, error) {
	return "state&1", fake.record("authorize", name)
}

func (fake fakeAuthorizer) Reauthorize(_ context.Context, id string) (string, error) {
	return "state&1", fake.record("reauthorize", id)
}

func (fake fakeAuthorizer) Pending(state string) (model.ChatGPTAuthorization, bool) {
	return model.ChatGPTAuthorization{State: state, Name: "gpt", URL: "https://auth.openai.com/oauth/authorize?a=1&b=2"}, fake.pending
}

func (fake fakeAuthorizer) Complete(_ context.Context, state, callback string) (model.Account, error) {
	return storedAccounts[2], fake.record("complete", state, callback)
}

// manage sends a GET for query, or a POST when form is set. The valid form
// token is filled in unless the form brings its own.
func manage(t *testing.T, store *fakeStore, pending bool, query string, form url.Values) (*httptest.ResponseRecorder, string) {
	t.Helper()
	handler, err := NewHandler(Options{
		Query:   func(context.Context) ([]model.AccountDetail, error) { return nil, nil },
		Store:   store,
		ChatGPT: fakeAuthorizer{store, pending},
		CheckUsage: func(_ context.Context, account model.Account) model.AccountUsage {
			if account.SecretAccessKey == "wrong" {
				return model.AccountUsage{Account: account.Name, Error: "SignatureDoesNotMatch"}
			}
			return model.AccountUsage{Account: account.Name, PlatformID: account.APIKey, Periods: []model.Period{{Level: model.LevelWeekly, Percent: 42}}}
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler.passwordHash = testPasswordHash
	request := httptest.NewRequest(http.MethodGet, ManagePath+query, nil)
	if form != nil {
		form = maps.Clone(form)
		if !form.Has("token") {
			form.Set("token", handler.formToken)
		}
		request = httptest.NewRequest(http.MethodPost, ManagePath, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	request.SetBasicAuth("admin", "test-password")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	body := response.Body.String()
	if strings.Contains(body, "stored-") {
		t.Errorf("the page shows a stored credential:\n%s", body)
	}
	return response, body
}

func TestManagePages(t *testing.T) {
	for query, want := range map[string][]string{
		"":                {"&lt;main&gt;", "火山", "智谱", "ChatGPT", "账号 ID 2100000001", "a@example.com", "需要重新授权", "refresh_token_expired", "?edit=id-1", "?delete=id-2", "?add=chatgpt"},
		"?add=volcengine": {`name="access_key_id" required`, `name="secret_access_key" required`, `value="add"`},
		"?add=zhipu":      {`name="api_key" required`, `value="add"`},
		"?add=chatgpt":    {`value="authorize"`},
		"?edit=id-1":      {`value="&lt;main&gt;"`, "留空表示不修改", `name="secret_access_key" autocomplete`, `value="edit"`},
		"?edit=id-3":      {`value="gpt"`, `value="edit"`},
		"?delete=id-1":    {"删除 &lt;main&gt;", "确认删除", `name="id" value="id-1"`},
	} {
		response, body := manage(t, &fakeStore{}, false, query, nil)
		for _, text := range want {
			if response.Code != http.StatusOK || !strings.Contains(body, text) {
				t.Errorf("%q: status = %d, body does not contain %q", query, response.Code, text)
			}
		}
	}
	if _, body := manage(t, &fakeStore{}, false, "", nil); strings.Count(body, `value="reauthorize"`) != 1 || strings.Count(body, "账号 ID") != 1 {
		t.Error("only ChatGPT accounts can be authorized again and only known IDs are shown")
	}
	for _, query := range []string{"?edit=gone", "?delete=gone", "?state=expired"} {
		if response, _ := manage(t, &fakeStore{}, false, query, nil); response.Code != http.StatusBadRequest {
			t.Errorf("%q: status = %d", query, response.Code)
		}
	}
}

func TestManageRejectsForgedForms(t *testing.T) {
	for _, token := range []string{"", "forged"} {
		store := &fakeStore{}
		response, _ := manage(t, store, false, "", url.Values{"action": {"delete"}, "id": {"id-1"}, "token": {token}})
		if response.Code != http.StatusForbidden || len(store.calls) != 0 {
			t.Errorf("token %q: status = %d, calls = %v", token, response.Code, store.calls)
		}
	}
}

func TestManageActions(t *testing.T) {
	const authorizing = ManagePath + "?state=state%261"
	for name, test := range map[string]struct {
		form     url.Values
		calls    []string
		location string // 为空时应显示保存结果
	}{
		"add volc":      {url.Values{"action": {"add"}, "provider": {"volcengine"}, "name": {"new"}, "access_key_id": {" ak "}, "secret_access_key": {"sk\n"}}, []string{"add volcengine new ak sk "}, ""},
		"add zhipu":     {url.Values{"action": {"add"}, "provider": {"zhipu"}, "name": {"new"}, "api_key": {" key "}}, []string{"add zhipu new   key", "platform id-new key"}, ""},
		"rename":        {url.Values{"action": {"edit"}, "id": {"id-1"}, "name": {"new"}}, []string{"rename id-1 new"}, ManagePath},
		"change key":    {url.Values{"action": {"edit"}, "id": {"id-2"}, "name": {"zhipu"}, "api_key": {"key"}}, []string{"rename id-2 zhipu", "save id-2   key", "platform id-2 key"}, ""},
		"rename gpt":    {url.Values{"action": {"edit"}, "id": {"id-3"}, "name": {"new"}, "api_key": {"ignored"}}, []string{"rename id-3 new"}, ManagePath},
		"delete":        {url.Values{"action": {"delete"}, "id": {"id-1"}}, []string{"delete id-1"}, ManagePath},
		"authorize":     {url.Values{"action": {"authorize"}, "name": {"new"}}, []string{"authorize new"}, authorizing},
		"authorize gpt": {url.Values{"action": {"reauthorize"}, "id": {"id-3"}}, []string{"reauthorize id-3"}, authorizing},
	} {
		store := &fakeStore{}
		response, body := manage(t, store, false, "", test.form)
		if !slices.Equal(store.calls, test.calls) || response.Header().Get("Location") != test.location {
			t.Errorf("%s: calls = %q, location = %q", name, store.calls, response.Header().Get("Location"))
		}
		if test.location == "" && (response.Code != http.StatusOK || !strings.Contains(body, "42.0%")) {
			t.Errorf("%s: status = %d, body = %s", name, response.Code, body)
		}
		if response, body := manage(t, &fakeStore{problem: errors.New("名称冲突")}, false, "", test.form); response.Code != http.StatusBadRequest || !strings.Contains(body, "名称冲突") {
			t.Errorf("%s failure: status = %d, body = %s", name, response.Code, body)
		}
	}
}

func TestManageKeepsFormAfterProblems(t *testing.T) {
	// 只填了一半密钥：不保存任何修改，保留名称，但不回显密钥。
	store := &fakeStore{}
	response, body := manage(t, store, false, "", url.Values{"action": {"edit"}, "id": {"id-1"}, "name": {"new"}, "access_key_id": {"half-key"}})
	if response.Code != http.StatusBadRequest || len(store.calls) != 0 || !strings.Contains(body, `value="new"`) || strings.Contains(body, "half-key") {
		t.Errorf("status = %d, calls = %q, body = %s", response.Code, store.calls, body)
	}
	_, body = manage(t, &fakeStore{}, false, "", url.Values{"action": {"add"}, "provider": {"volcengine"}, "name": {"new"}, "access_key_id": {"ak"}, "secret_access_key": {"wrong"}})
	if !strings.Contains(body, "账号已保存，但查询用量失败：SignatureDoesNotMatch") {
		t.Errorf("body = %s", body)
	}
}

func TestManageCompletesAuthorization(t *testing.T) {
	_, body := manage(t, &fakeStore{}, true, "?state=abc", nil)
	if !strings.Contains(body, "https://auth.openai.com/oauth/authorize?a=1&amp;b=2") || !strings.Contains(body, `name="state" value="abc"`) {
		t.Fatalf("body = %s", body)
	}
	form := func() url.Values {
		return url.Values{"action": {"complete"}, "state": {"abc"}, "callback": {"http://localhost:1455/?code=1"}}
	}
	store := &fakeStore{}
	response, body := manage(t, store, false, "", form())
	if response.Code != http.StatusOK || !strings.Contains(body, "42.0%") || !slices.Equal(store.calls, []string{"complete abc http://localhost:1455/?code=1"}) {
		t.Fatalf("status = %d, calls = %q, body = %s", response.Code, store.calls, body)
	}
	// 粘贴错误时留在授权页面，换取失败时需要重新开始。
	for _, pending := range []bool{true, false} {
		response, body := manage(t, &fakeStore{problem: errors.New("HTTP 401")}, pending, "", form())
		if response.Code != http.StatusBadRequest || !strings.Contains(body, "HTTP 401") || strings.Contains(body, "<textarea") != pending {
			t.Fatalf("pending = %t, status = %d, body = %s", pending, response.Code, body)
		}
	}
}
