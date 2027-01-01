package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/database"
	"coding-plan-usage/internal/model"
)

func TestImportAccounts(t *testing.T) {
	ctx, directory := context.Background(), t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const settings = `version: 1
wecom:
  webhook_url: https://example.com/hook
schedule:
  timezone: Asia/Shanghai
  poll_interval: 10m
  daily_at: ["09:00"]
alert:
  threshold_percent: 90
state:
  file: ./data/state.json
`
	from := write("old.yaml", settings+`accounts:
  - name: 默认火山
    access_key_id: " ak "
    secret_access_key: sk
  - name: zhipu
    provider: Zhipu
    api_key: key
  - name: 缺少密钥
    provider: zhipu
chatgpt:
  encryption_key: ignored
`)
	configPath := write("config.yaml", settings+"database:\n  encryption_key: AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=\n")

	// 再次导入不会产生重复账号。
	for range 2 {
		if err := importAccounts(ctx, configPath, from); err == nil {
			t.Fatal("accounts that were not imported must be reported")
		}
	}
	result, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, result.Config.Database.File, result.Config.Database.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	accounts, err := db.Accounts(ctx)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	if got := accounts[0]; got.Provider != model.ProviderVolcengine || got.Name != "默认火山" || got.AccessKeyID != "ak" || got.SecretAccessKey != "sk" {
		t.Errorf("first = %+v", got)
	}
	if got := accounts[1]; got.Provider != model.ProviderZhipu || got.APIKey != "key" {
		t.Errorf("second = %+v", got)
	}
	if err := importAccounts(ctx, configPath, configPath); err == nil {
		t.Error("a file without accounts must be rejected")
	}
}
