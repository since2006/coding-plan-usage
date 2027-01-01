package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadValidConfigAndResolveStatePath(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.yaml")
	writeConfig(t, path, validConfig)
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("warnings = %v", result.Warnings)
	}
	if got, want := result.Config.PollInterval, 10*time.Minute; got != want {
		t.Fatalf("PollInterval = %v, want %v", got, want)
	}
	if got, want := result.Config.State.File, filepath.Join(directory, "data/state.json"); got != want {
		t.Fatalf("State.File = %q, want %q", got, want)
	}
	if got, want := result.Config.DailyTimes, []DailyTime{{Hour: 9, Minute: 0}}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("DailyTimes = %+v, want %+v", got, want)
	}
	if got := result.Config.Accounts[0].Provider; got != ProviderVolcengine {
		t.Fatalf("default provider = %q, want %q", got, ProviderVolcengine)
	}
}

func TestLoadSupportsMultipleSortedDailyTimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.Replace(validConfig, "  daily_at:\n    - \"09:00\"", "  daily_at:\n    - \"18:00\"\n    - \"09:00\"", 1)
	writeConfig(t, path, content)

	result, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []DailyTime{{Hour: 9, Minute: 0}, {Hour: 18, Minute: 0}}
	if len(result.Config.DailyTimes) != len(want) {
		t.Fatalf("DailyTimes = %+v, want %+v", result.Config.DailyTimes, want)
	}
	for index := range want {
		if result.Config.DailyTimes[index] != want[index] {
			t.Fatalf("DailyTimes = %+v, want %+v", result.Config.DailyTimes, want)
		}
	}
	if got, want := strings.Join(result.Config.Schedule.DailyAt, ","), "09:00,18:00"; got != want {
		t.Fatalf("Schedule.DailyAt = %q, want %q", got, want)
	}
}

func TestLoadRejectsDuplicateDailyTimes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.Replace(validConfig, "  daily_at:\n    - \"09:00\"", "  daily_at:\n    - \"09:00\"\n    - \"09:00\"", 1)
	writeConfig(t, path, content)

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("Load() error = %v, want duplicate error", err)
	}
}

func TestLoadRejectsScalarDailyTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.Replace(validConfig, "  daily_at:\n    - \"09:00\"", `  daily_at: "09:00"`, 1)
	writeConfig(t, path, content)

	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), "cannot unmarshal") {
		t.Fatalf("Load() error = %v, want list type error", err)
	}
}

func TestLoadSupportsMixedVolcengineAndZhipuAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig(t, path, mixedProviderConfig)
	result, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got, want := result.Config.Accounts[0].Provider, ProviderVolcengine; got != want {
		t.Fatalf("first provider = %q, want %q", got, want)
	}
	if got, want := result.Config.Accounts[1].Provider, ProviderZhipu; got != want {
		t.Fatalf("second provider = %q, want %q", got, want)
	}
	if got := result.Config.Accounts[1].APIKey; got != "zhipu-key" {
		t.Fatalf("zhipu api key = %q", got)
	}
}

func TestLoadSupportsFeishuAsOnlyNotificationChannel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.Replace(
		validConfig,
		"wecom:\n  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test",
		"feishu:\n  webhook_url: https://open.feishu.cn/open-apis/bot/v2/hook/test\n  secret: sign-secret",
		1,
	)
	writeConfig(t, path, content)

	result, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if result.Config.WeCom.WebhookURL != "" {
		t.Fatalf("WeCom.WebhookURL = %q", result.Config.WeCom.WebhookURL)
	}
	if got := result.Config.Feishu.Secret; got != "sign-secret" {
		t.Fatalf("Feishu.Secret = %q", got)
	}
}

func TestLoadSupportsWeComSmartBot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := strings.Replace(
		validConfig,
		"  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test",
		"  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test\n  bot:\n    listen_address: :8080\n    token: BotToken123\n    encoding_aes_key: abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG",
		1,
	)
	writeConfig(t, path, content)

	result, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !result.Config.WeCom.Bot.Enabled() {
		t.Fatal("WeCom.Bot.Enabled() = false, want true")
	}
	if got, want := result.Config.WeCom.Bot.ListenAddress, ":8080"; got != want {
		t.Fatalf("WeCom.Bot.ListenAddress = %q, want %q", got, want)
	}
}

func TestLoadRejectsInvalidWeComSmartBot(t *testing.T) {
	tests := []struct {
		name string
		bot  string
		want string
	}{
		{name: "partial", bot: "    token: BotToken123\n", want: "必须同时配置"},
		{name: "invalid address", bot: "    listen_address: 8080\n    token: BotToken123\n    encoding_aes_key: abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG\n", want: "listen_address"},
		{name: "invalid token", bot: "    listen_address: :8080\n    token: bot-token\n    encoding_aes_key: abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG\n", want: "token"},
		{name: "invalid aes key", bot: "    listen_address: :8080\n    token: BotToken123\n    encoding_aes_key: invalid\n", want: "encoding_aes_key"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := strings.Replace(
				validConfig,
				"  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test",
				"  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test\n  bot:\n"+test.bot,
				1,
			)
			path := filepath.Join(t.TempDir(), "config.yaml")
			writeConfig(t, path, content)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsInvalidNotificationConfig(t *testing.T) {
	tests := []struct {
		name        string
		replacement string
		want        string
	}{
		{name: "no channel", replacement: "", want: "至少需要配置一个"},
		{name: "secret without webhook", replacement: "feishu:\n  secret: sign-secret", want: "必须同时配置"},
		{name: "invalid feishu webhook", replacement: "feishu:\n  webhook_url: not-a-url", want: "feishu.webhook_url"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := strings.Replace(
				validConfig,
				"wecom:\n  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test",
				test.replacement,
				1,
			)
			path := filepath.Join(t.TempDir(), "config.yaml")
			writeConfig(t, path, content)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsInvalidProviderCredentials(t *testing.T) {
	tests := []struct {
		name    string
		account string
		want    string
	}{
		{
			name:    "unknown provider",
			account: "  - name: bad\n    provider: unknown\n    api_key: key\n",
			want:    "provider 必须为",
		},
		{
			name:    "zhipu missing api key",
			account: "  - name: bad\n    provider: zhipu\n",
			want:    "api_key 不能为空",
		},
		{
			name:    "zhipu mixed credentials",
			account: "  - name: bad\n    provider: zhipu\n    api_key: key\n    access_key_id: AK\n",
			want:    "不能配置 access_key_id",
		},
		{
			name:    "volcengine api key",
			account: "  - name: bad\n    provider: volcengine\n    access_key_id: AK\n    secret_access_key: SK\n    api_key: key\n",
			want:    "火山账号不能配置 api_key",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content := "version: 1\naccounts:\n" + test.account + configTail
			path := filepath.Join(t.TempDir(), "config.yaml")
			writeConfig(t, path, content)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadRejectsDuplicateAccountAndUnknownField(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "duplicate account",
			content: strings.Replace(validConfig, "accounts:\n", "accounts:\n  - name: account-a\n    access_key_id: AK2\n    secret_access_key: SK2\n", 1),
			want:    "重复",
		},
		{
			name:    "unknown field",
			content: validConfig + "unknown: true\n",
			want:    "field unknown not found",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			writeConfig(t, path, test.content)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Load() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestLoadWarnsOnBroadPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeConfig(t, path, validConfig)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "chmod 600") {
		t.Fatalf("warnings = %v", result.Warnings)
	}
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

const testEncryptionKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

func TestLoadDatabaseAndChatGPT(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.yaml")
	load := func(extra string) (LoadResult, error) {
		t.Helper()
		writeConfig(t, path, validConfig+extra)
		return Load(path)
	}

	// 旧配置不需要修改：数据库默认放在状态文件旁边，ChatGPT 保持关闭。
	result, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := result.Config.Database.File, filepath.Join(directory, "data/usage.db"); got != want || result.Config.ChatGPT.Enabled() {
		t.Fatalf("Database.File = %q, want %q, chatgpt = %t", got, want, result.Config.ChatGPT.Enabled())
	}

	result, err = load("database:\n  file: history/a.db\nchatgpt:\n  encryption_key: " + testEncryptionKey + "\n  proxy_url: socks5h://user:p%40ss@127.0.0.1:1080\n")
	if err != nil {
		t.Fatal(err)
	}
	chatGPT := result.Config.ChatGPT
	password, _ := chatGPT.Proxy.User.Password()
	if got, want := result.Config.Database.File, filepath.Join(directory, "history/a.db"); got != want || !chatGPT.Enabled() || chatGPT.Proxy.Scheme != "socks5h" || password != "p@ss" {
		t.Fatalf("Database.File = %q, chatgpt = %+v", got, chatGPT)
	}
	if warnings := strings.Join(result.Warnings, "\n"); !strings.Contains(warnings, "wecom.bot") {
		t.Fatalf("warnings = %q", warnings)
	}

	for _, scheme := range []string{"http", "https", "socks5"} {
		if _, err := load("chatgpt:\n  encryption_key: " + testEncryptionKey + "\n  proxy_url: " + scheme + "://127.0.0.1:1080\n"); err != nil {
			t.Errorf("%s proxy: %v", scheme, err)
		}
	}
	for name, test := range map[string]struct{ extra, want string }{
		"short key":         {"chatgpt:\n  encryption_key: c2hvcnQ=\n", "encryption_key"},
		"proxy without key": {"chatgpt:\n  proxy_url: socks5://127.0.0.1:1080\n", "encryption_key"},
		"unknown scheme":    {"chatgpt:\n  encryption_key: " + testEncryptionKey + "\n  proxy_url: socket5m://u:hidden@127.0.0.1:1080\n", "socks5h"},
		"missing port":      {"chatgpt:\n  encryption_key: " + testEncryptionKey + "\n  proxy_url: socks5://u:hidden@127.0.0.1\n", "端口"},
		"unescaped":         {"chatgpt:\n  encryption_key: " + testEncryptionKey + "\n  proxy_url: socks5://u:hidden%zz@127.0.0.1:1080\n", "URL 编码"},
		"same file":         {"database:\n  file: data/state.json\n", "同一个文件"},
	} {
		if _, err := load(test.extra); err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s: error = %v, want %q", name, err, test.want)
		}
	}
}

func TestLoadAllowsOnlyChatGPTAccountsButNotInYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	chatGPT := "chatgpt:\n  encryption_key: " + testEncryptionKey + "\n"
	writeConfig(t, path, "version: 1\n"+configTail+chatGPT)
	if _, err := Load(path); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	writeConfig(t, path, "version: 1\naccounts:\n  - name: gpt\n    provider: chatgpt\n"+configTail+chatGPT)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "/accounts/chatgpt") {
		t.Fatalf("Load() error = %v", err)
	}
}

const validConfig = `version: 1
accounts:
  - name: account-a
    access_key_id: AK
    secret_access_key: SK
wecom:
  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test
schedule:
  timezone: Asia/Shanghai
  poll_interval: 10m
  daily_at:
    - "09:00"
alert:
  threshold_percent: 90
state:
  file: ./data/state.json
`

const mixedProviderConfig = `version: 1
accounts:
  - name: volc
    provider: volcengine
    access_key_id: AK
    secret_access_key: SK
  - name: zhipu
    provider: zhipu
    api_key: zhipu-key
` + configTail

const configTail = `wecom:
  webhook_url: https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test
schedule:
  timezone: Asia/Shanghai
  poll_interval: 10m
  daily_at:
    - "09:00"
alert:
  threshold_percent: 90
state:
  file: ./data/state.json
`
