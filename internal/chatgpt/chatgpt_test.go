package chatgpt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"coding-plan-usage/internal/database"
	"coding-plan-usage/internal/model"
)

const usageBody = `{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_at":1800003600},"secondary_window":{"used_percent":84.5,"limit_window_seconds":604800,"reset_at":1800500000}}}`

// fakeOpenAI accepts only the latest access token and, like the real service,
// voids a refresh token once it was used.
type fakeOpenAI struct {
	*httptest.Server
	mutex        sync.Mutex
	generation   int
	refreshes    atomic.Int32
	usageCalls   atomic.Int32
	refreshDelay time.Duration
	refreshFails int
	email        string
	userID       string
	lifetime     time.Duration
	lastForm     url.Values
}

func jwt(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func (fake *fakeOpenAI) accessToken() string {
	return jwt(map[string]any{"exp": time.Now().Add(fake.lifetime).Unix(), "generation": fake.generation})
}

func newFakeOpenAI(t *testing.T) *fakeOpenAI {
	t.Helper()
	fake := &fakeOpenAI{email: "a@example.com", userID: "user-a", lifetime: 24 * time.Hour}
	current := ""
	issue := func(writer http.ResponseWriter) {
		fake.generation++
		current = fake.accessToken()
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"access_token":  current,
			"refresh_token": fmt.Sprintf("refresh-%d", fake.generation),
			"id_token": jwt(map[string]any{"email": fake.email, "https://api.openai.com/auth": map[string]any{
				"chatgpt_account_id": "workspace", "chatgpt_user_id": fake.userID, "chatgpt_plan_type": "plus",
			}}),
		})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasPrefix(request.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			_ = request.ParseForm()
			fake.mutex.Lock()
			defer fake.mutex.Unlock()
			fake.lastForm = request.PostForm
			issue(writer)
			return
		}
		fake.refreshes.Add(1)
		time.Sleep(fake.refreshDelay)
		var body map[string]string
		_ = json.NewDecoder(request.Body).Decode(&body)
		fake.mutex.Lock()
		defer fake.mutex.Unlock()
		if fake.refreshFails != 0 {
			http.Error(writer, "secret upstream detail", fake.refreshFails)
			return
		}
		if body["grant_type"] != "refresh_token" || body["client_id"] != clientID || body["refresh_token"] != fmt.Sprintf("refresh-%d", fake.generation) {
			writer.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(writer, `{"error":{"code":"refresh_token_reused","message":"secret upstream detail"}}`)
			return
		}
		issue(writer)
	})
	mux.HandleFunc("GET /usage", func(writer http.ResponseWriter, request *http.Request) {
		fake.usageCalls.Add(1)
		fake.mutex.Lock()
		defer fake.mutex.Unlock()
		if request.Header.Get("Authorization") != "Bearer "+current || request.Header.Get("ChatGPT-Account-Id") != "workspace" {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(writer, usageBody)
	})
	fake.Server = httptest.NewServer(mux)
	t.Cleanup(fake.Close)
	return fake
}

func newTestManager(t *testing.T, fake *fakeOpenAI, path string) (*Manager, *database.DB) {
	t.Helper()
	store, err := database.Open(context.Background(), path, bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	client := NewClient(nil)
	client.usageURL, client.tokenURL, client.retryDelay = fake.URL+"/usage", fake.URL+"/token", time.Millisecond
	return NewManager(client, store, []string{"volc"}, slog.New(slog.NewTextHandler(io.Discard, nil))), store
}

func authorize(t *testing.T, manager *Manager, name string) (string, error) {
	t.Helper()
	state, err := manager.Authorize(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return complete(manager, state)
}

func reauthorize(t *testing.T, manager *Manager, id string) error {
	t.Helper()
	state, err := manager.Reauthorize(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = complete(manager, state)
	return err
}

func complete(manager *Manager, state string) (string, error) {
	account, err := manager.Complete(context.Background(), state, redirectURI+"?code=the-code&scope=openid&state="+state)
	return account.ID, err
}

func TestAuthorizeAddsAccountAndReadsUsage(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, _ := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	ctx := context.Background()

	state, err := manager.Authorize(ctx, " main ")
	if err != nil {
		t.Fatal(err)
	}
	pending, exists := manager.Pending(state)
	if !exists || pending.Name != "main" {
		t.Fatalf("pending = %+v, %t", pending, exists)
	}
	link, err := url.Parse(pending.URL)
	if err != nil {
		t.Fatal(err)
	}
	query := link.Query()
	if link.Host != "auth.openai.com" || query.Get("redirect_uri") != redirectURI || query.Get("state") != state || query.Get("code_challenge_method") != "S256" {
		t.Fatalf("authorization URL = %s", pending.URL)
	}

	for _, wrong := range []string{"", "the-code", redirectURI + "?code=x&state=other", redirectURI + "?state=" + state, redirectURI + "?error=access_denied&state=" + state} {
		if _, err := manager.Complete(ctx, state, wrong); err == nil {
			t.Errorf("Complete(%q) succeeded", wrong)
		}
		if _, exists := manager.Pending(state); !exists {
			t.Fatalf("a malformed address %q must keep the login pending", wrong)
		}
	}
	// 换成别的域名、带上引导后缀的地址也能识别。
	account, err := manager.Complete(ctx, state, "\n https://monitor.example.com/auth/callback?code=the-code&state="+state+stateSuffix+" \n")
	if err != nil || account.Name != "main" || account.ID == "" {
		t.Fatalf("Complete() = %+v, %v", account, err)
	}
	if got := fake.lastForm; got.Get("code") != "the-code" || got.Get("redirect_uri") != redirectURI || authorizationURL(state, got.Get("code_verifier")) != pending.URL {
		t.Fatalf("exchange form = %v", got)
	}
	if _, err := manager.Complete(ctx, state, redirectURI+"?code=the-code&state="+state); err == nil {
		t.Fatal("a completed login must not be reusable")
	}

	usage, err := manager.GetCodingPlanUsage(ctx, account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(usage.Periods) != 2 || usage.Periods[0].Level != model.LevelSession || usage.Periods[0].Percent != 42 || usage.Periods[1].Level != model.LevelWeekly || usage.Periods[1].Percent != 84.5 || usage.Periods[1].ResetAt.Unix() != 1800500000 {
		t.Fatalf("usage = %+v", usage)
	}
	if fake.refreshes.Load() != 0 {
		t.Fatal("fresh tokens must not be refreshed")
	}
}

func TestAuthorizeRejectsConflicts(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, _ := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	ctx := context.Background()
	id, err := authorize(t, manager, "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "main", "volc", "a\nb", strings.Repeat("长", maxNameLength+1)} {
		if _, err := manager.Authorize(ctx, name); err == nil {
			t.Errorf("Authorize(%q) succeeded", name)
		}
	}
	if _, err := manager.Reauthorize(ctx, "missing"); err == nil {
		t.Error("an unknown account cannot be reauthorized")
	}
	if _, err := authorize(t, manager, "copy"); err == nil || !strings.Contains(err.Error(), "main") {
		t.Errorf("duplicate login error = %v", err)
	}
	fake.userID = "user-b"
	if err := reauthorize(t, manager, id); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Errorf("different login error = %v", err)
	}
}

func TestRename(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, _ := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	ctx := context.Background()
	id, err := authorize(t, manager, "main")
	if err != nil {
		t.Fatal(err)
	}
	fake.userID = "user-b"
	if _, err := authorize(t, manager, "other"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{" ", "other", "volc", "a\nb"} {
		if err := manager.Rename(ctx, id, name); err == nil {
			t.Errorf("Rename(%q) succeeded", name)
		}
	}
	if err := manager.Rename(ctx, "missing", "free"); err == nil {
		t.Error("an unknown account cannot be renamed")
	}
	for _, name := range []string{"main", " renamed "} { // 保存原名称不算冲突
		if err := manager.Rename(ctx, id, name); err != nil {
			t.Fatalf("Rename(%q) = %v", name, err)
		}
	}
	if account, err := manager.Account(ctx, id); err != nil || account.Name != "renamed" {
		t.Errorf("account = %+v, %v", account, err)
	}
}

func TestPendingAuthorizationsExpireAndAreBounded(t *testing.T) {
	manager, _ := newTestManager(t, newFakeOpenAI(t), filepath.Join(t.TempDir(), "usage.db"))
	now := time.Unix(1_800_000_000, 0)
	manager.now = func() time.Time { return now }
	first, _ := manager.Authorize(context.Background(), "first")
	for range maxPendingAuthorizations {
		now = now.Add(time.Second)
		if _, err := manager.Authorize(context.Background(), "next"); err != nil {
			t.Fatal(err)
		}
	}
	if _, exists := manager.Pending(first); exists || len(manager.pending) != maxPendingAuthorizations {
		t.Fatalf("pending = %d, oldest kept = %t", len(manager.pending), exists)
	}
	last, _ := manager.Authorize(context.Background(), "last")
	now = now.Add(authorizationLifetime + time.Second)
	if _, exists := manager.Pending(last); exists {
		t.Fatal("an old login must expire")
	}
}

func TestConcurrentQueriesRefreshOnlyOnce(t *testing.T) {
	fake := newFakeOpenAI(t)
	path := filepath.Join(t.TempDir(), "usage.db")
	first, _ := newTestManager(t, fake, path)
	// 第二个实例使用独立连接，相当于服务运行时又执行了 once。
	second, _ := newTestManager(t, fake, path)
	fake.lifetime = time.Minute // 短于 refreshAhead，下次查询必须刷新
	id, err := authorize(t, first, "main")
	if err != nil {
		t.Fatal(err)
	}
	fake.lifetime, fake.refreshDelay = 24*time.Hour, 50*time.Millisecond

	var group sync.WaitGroup
	for index := range 6 {
		group.Go(func() {
			manager := []*Manager{first, second}[index%2]
			if _, err := manager.GetCodingPlanUsage(context.Background(), id); err != nil {
				t.Errorf("query %d: %v", index, err)
			}
		})
	}
	group.Wait()
	if got := fake.refreshes.Load(); got != 1 {
		t.Fatalf("refreshes = %d, want 1", got)
	}
}

func TestRejectedTokenIsRefreshedAndRetried(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, store := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	ctx := context.Background()
	id, err := authorize(t, manager, "main")
	if err != nil {
		t.Fatal(err)
	}
	account, tokens, err := store.ChatGPTCredentials(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	tokens.AccessToken = jwt(map[string]any{"revoked": true})
	if err := store.SaveChatGPTTokens(ctx, id, account.Identity, tokens, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.GetCodingPlanUsage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if fake.refreshes.Load() != 1 || fake.usageCalls.Load() != 2 {
		t.Fatalf("refreshes = %d, usage calls = %d", fake.refreshes.Load(), fake.usageCalls.Load())
	}
}

func TestRefreshSurvivesCancelledRequest(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, store := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	fake.lifetime = time.Minute
	id, err := authorize(t, manager, "main")
	if err != nil {
		t.Fatal(err)
	}
	fake.lifetime, fake.refreshDelay = 24*time.Hour, 100*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	_, _ = manager.GetCodingPlanUsage(ctx, id)
	if ctx.Err() == nil || fake.refreshes.Load() != 1 {
		t.Fatal("the request must be cancelled while refreshing")
	}
	if _, tokens, err := store.ChatGPTCredentials(context.Background(), id); err != nil || tokens.RefreshToken != "refresh-2" {
		t.Fatalf("rotated token was lost: %q, %v", tokens.RefreshToken, err)
	}
	if _, err := manager.GetCodingPlanUsage(context.Background(), id); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshFailures(t *testing.T) {
	fake := newFakeOpenAI(t)
	manager, store := newTestManager(t, fake, filepath.Join(t.TempDir(), "usage.db"))
	ctx := context.Background()
	fake.lifetime = time.Minute
	id, err := authorize(t, manager, "main")
	if err != nil {
		t.Fatal(err)
	}

	// 服务端临时故障：保留凭证，下次继续尝试。
	fake.refreshFails = http.StatusBadGateway
	for range 2 {
		if _, err := manager.GetCodingPlanUsage(ctx, id); err == nil || !strings.Contains(err.Error(), "502") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("temporary failure = %v", err)
		}
	}
	if fake.refreshes.Load() != 2 {
		t.Fatalf("refreshes = %d, want a new attempt per query", fake.refreshes.Load())
	}

	// refresh token 已作废：标记后不再请求，重新授权后恢复。
	fake.refreshFails = 0
	account, tokens, _ := store.ChatGPTCredentials(ctx, id)
	tokens.RefreshToken = "refresh-used"
	if err := store.SaveChatGPTTokens(ctx, id, account.Identity, tokens, time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, err := manager.GetCodingPlanUsage(ctx, id)
		if err == nil || !strings.Contains(err.Error(), "重新授权") || !strings.Contains(err.Error(), "refresh_token_reused") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("permanent failure = %v", err)
		}
	}
	if fake.refreshes.Load() != 3 {
		t.Fatalf("refreshes = %d, want no attempts after the failure", fake.refreshes.Load())
	}
	fake.lifetime = 24 * time.Hour
	if err := reauthorize(t, manager, id); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.GetCodingPlanUsage(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestUsageWindows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tests := []struct {
		name, body, want string
		status           int
	}{
		{name: "swapped slots", body: `{"rate_limit":{"primary_window":{"used_percent":1,"limit_window_seconds":604800,"reset_at":5},"secondary_window":{"used_percent":2,"limit_window_seconds":18060,"reset_after_seconds":60}}}`, want: "weekly 1 5,session 2 1800000060"},
		{name: "only weekly", body: `{"rate_limit":{"primary_window":{"used_percent":3,"limit_window_seconds":604800},"secondary_window":null}}`, want: "weekly 3 0"},
		{name: "monthly", body: `{"rate_limit":{"primary_window":{"used_percent":4,"limit_window_seconds":2592000,"reset_at":9}}}`, want: "monthly 4 9"},
		{name: "unknown window", body: `{"rate_limit":{"primary_window":{"used_percent":4,"limit_window_seconds":86400}}}`, want: "24h0m0s"},
		{name: "missing percent", body: `{"rate_limit":{"primary_window":{"limit_window_seconds":18000}}}`, want: "无法识别"},
		{name: "no quota", body: `{"plan_type":"free","rate_limit":null}`, want: "没有返回套餐额度"},
		{name: "html", body: `<html>`, want: "无法解析"},
		{name: "blocked", status: http.StatusForbidden, body: "secret", want: "HTTP 403"},
		{name: "redirect", status: http.StatusFound, want: "HTTP 302"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				if test.status != 0 {
					writer.Header().Set("Location", "/elsewhere")
					writer.WriteHeader(test.status)
				}
				_, _ = io.WriteString(writer, test.body)
			}))
			defer server.Close()
			client := NewClient(nil)
			client.usageURL, client.now = server.URL, func() time.Time { return now }
			usage, err := client.Usage(context.Background(), "token", "workspace")
			got := make([]string, 0, 2)
			for _, period := range usage.Periods {
				got = append(got, fmt.Sprintf("%s %v %d", period.Level, period.Percent, period.ResetTimestamp))
			}
			if err != nil {
				got = append(got, err.Error())
			}
			if joined := strings.Join(got, ","); !strings.Contains(joined, test.want) || strings.Contains(joined, "secret") {
				t.Fatalf("got %q, want %q", joined, test.want)
			}
		})
	}
}

func TestUsageRetriesServerErrors(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(writer, usageBody)
	}))
	defer server.Close()
	client := NewClient(nil)
	client.usageURL, client.retryDelay = server.URL, time.Millisecond
	if _, err := client.Usage(context.Background(), "token", "workspace"); err != nil || calls.Load() != 2 {
		t.Fatalf("calls = %d, err = %v", calls.Load(), err)
	}
}

// TestSOCKSProxyResolvesNames proves that both schemes authenticate and hand
// the host name to the proxy: the .invalid name cannot be resolved locally.
func TestSOCKSProxyResolvesNames(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, usageBody)
	}))
	defer server.Close()
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			address, requested := startSOCKS5(t, "user", "p@ss", server.Listener.Addr().String())
			client := NewClient(&url.URL{Scheme: scheme, User: url.UserPassword("user", "p@ss"), Host: address})
			client.usageURL = "http://chatgpt.invalid/usage"
			if _, err := client.Usage(context.Background(), "token", "workspace"); err != nil {
				t.Fatal(err)
			}
			if got := <-requested; got != "chatgpt.invalid:80" {
				t.Fatalf("proxy target = %q", got)
			}
		})
	}
}

func TestUnavailableProxyIsNotBypassed(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	client := NewClient(&url.URL{Scheme: "socks5h", User: url.UserPassword("user", "proxy-secret"), Host: address})
	client.usageURL, client.retryDelay = server.URL, time.Millisecond
	_, err = client.Usage(context.Background(), "token", "workspace")
	if err == nil || calls.Load() != 0 || strings.Contains(err.Error(), "proxy-secret") {
		t.Fatalf("calls = %d, err = %v", calls.Load(), err)
	}
}

// startSOCKS5 serves one authenticated CONNECT and forwards it to upstream.
func startSOCKS5(t *testing.T, username, password, upstream string) (string, <-chan string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	requested := make(chan string, 1)
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		read := func(size int) []byte {
			buffer := make([]byte, size)
			_, _ = io.ReadFull(reader, buffer)
			return buffer
		}
		read(int(read(2)[1])) // 支持的认证方式
		_, _ = connection.Write([]byte{5, 2})
		gotUser := string(read(int(read(2)[1])))
		gotPassword := string(read(int(read(1)[0])))
		if gotUser != username || gotPassword != password {
			_, _ = connection.Write([]byte{1, 1})
			requested <- "authentication failed"
			return
		}
		_, _ = connection.Write([]byte{1, 0})
		if header := read(4); header[3] != 3 { // 3 表示目标是域名
			requested <- fmt.Sprintf("address type %d", header[3])
			return
		}
		host := string(read(int(read(1)[0])))
		requested <- fmt.Sprintf("%s:%d", host, binary.BigEndian.Uint16(read(2)))
		target, err := net.Dial("tcp", upstream)
		if err != nil {
			return
		}
		defer target.Close()
		_, _ = connection.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		go func() { _, _ = io.Copy(target, reader) }()
		_, _ = io.Copy(connection, target)
	}()
	return listener.Addr().String(), requested
}
