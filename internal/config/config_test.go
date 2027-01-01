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
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "wecom.bot") {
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
	if got, want := result.Config.Database.File, filepath.Join(directory, "data/usage.db"); got != want || len(result.Config.Database.Key) != 32 {
		t.Fatalf("Database = %+v, want file %q", result.Config.Database, want)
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

func TestLoadRejectsUnknownAndMovedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, field := range []string{"unknown: true", "accounts: []", "chatgpt:\n  encryption_key: x"} {
		writeConfig(t, path, validConfig+field+"\n")
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("%s: Load() error = %v", field, err)
		}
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
	if !strings.Contains(strings.Join(result.Warnings, "\n"), "chmod 600") {
		t.Fatalf("warnings = %v", result.Warnings)
	}
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDatabaseAndChatGPT(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.yaml")
	load := func(old, new string) (LoadResult, error) {
		t.Helper()
		writeConfig(t, path, strings.Replace(validConfig, old, new, 1))
		return Load(path)
	}
	const key = "  encryption_key: AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=\n"

	result, err := load(key, key+"  file: history/a.db\nchatgpt:\n  proxy_url: socks5h://user:p%40ss@127.0.0.1:1080\n")
	if err != nil {
		t.Fatal(err)
	}
	proxy := result.Config.ChatGPT.Proxy
	password, _ := proxy.User.Password()
	if got, want := result.Config.Database.File, filepath.Join(directory, "history/a.db"); got != want || proxy.Scheme != "socks5h" || password != "p@ss" {
		t.Fatalf("Database.File = %q, proxy = %v", got, proxy)
	}
	for _, scheme := range []string{"http", "https", "socks5"} {
		if _, err := load(key, key+"chatgpt:\n  proxy_url: "+scheme+"://127.0.0.1:1080\n"); err != nil {
			t.Errorf("%s proxy: %v", scheme, err)
		}
	}
	for name, test := range map[string]struct{ database, want string }{
		"missing key":    {"  file: a.db\n", "encryption_key"},
		"short key":      {"  encryption_key: c2hvcnQ=\n", "encryption_key"},
		"unknown scheme": {key + "chatgpt:\n  proxy_url: socket5m://u:hidden@127.0.0.1:1080\n", "socks5h"},
		"missing port":   {key + "chatgpt:\n  proxy_url: socks5://u:hidden@127.0.0.1\n", "端口"},
		"unescaped":      {key + "chatgpt:\n  proxy_url: socks5://u:hidden%zz@127.0.0.1:1080\n", "URL 编码"},
		"same file":      {key + "  file: data/state.json\n", "同一个文件"},
	} {
		if _, err := load(key, test.database); err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s: error = %v, want %q", name, err, test.want)
		}
	}
}

const validConfig = `version: 1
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
database:
  encryption_key: AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=
`
