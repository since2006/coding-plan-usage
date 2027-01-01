package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/database"
	"coding-plan-usage/internal/model"
)

// runImport 是一次性命令，把旧 config.yaml 里的火山和智谱账号导入数据库。导入完成后
// 删除 import.go、import_test.go，以及 main.go 里的 import 分支和用法说明。
func runImport(arguments []string) int {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "config.yaml", "新的 YAML 配置文件路径")
	from := flags.String("from", "", "包含 accounts 的旧配置文件路径")
	if err := flags.Parse(arguments); err != nil {
		return 2
	}
	if *from == "" || flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "import 需要用 --from 指定旧配置文件，且不接受位置参数")
		return 2
	}
	if err := importAccounts(context.Background(), *configPath, *from); err != nil {
		fmt.Fprintf(os.Stderr, "导入失败：%v\n", err)
		return 1
	}
	return 0
}

func importAccounts(ctx context.Context, configPath, from string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	var old struct {
		Accounts []struct {
			Provider        string `yaml:"provider"`
			Name            string `yaml:"name"`
			AccessKeyID     string `yaml:"access_key_id"`
			SecretAccessKey string `yaml:"secret_access_key"`
			APIKey          string `yaml:"api_key"`
		} `yaml:"accounts"`
	}
	if err := yaml.Unmarshal(data, &old); err != nil {
		return fmt.Errorf("解析旧配置: %w", err)
	}
	if len(old.Accounts) == 0 {
		return errors.New("旧配置里没有 accounts")
	}
	result, err := config.Load(configPath)
	if err != nil {
		return err
	}
	db, err := database.Open(ctx, result.Config.Database.File, result.Config.Database.Key)
	if err != nil {
		return err
	}
	defer db.Close()

	failed := 0
	for _, entry := range old.Accounts {
		provider := strings.ToLower(strings.TrimSpace(entry.Provider))
		if provider == "" {
			provider = model.ProviderVolcengine
		}
		account, err := db.AddAccount(ctx, model.Account{Provider: provider, Name: entry.Name, Credentials: model.Credentials{
			AccessKeyID:     strings.TrimSpace(entry.AccessKeyID),
			SecretAccessKey: strings.TrimSpace(entry.SecretAccessKey),
			APIKey:          strings.TrimSpace(entry.APIKey),
		}})
		if err != nil {
			failed++
			fmt.Printf("未导入 %s：%v\n", entry.Name, err)
			continue
		}
		fmt.Printf("已导入 %s（%s）\n", account.Name, model.ProviderLabel(provider))
	}
	fmt.Printf("共 %d 个账号，导入 %d 个\n", len(old.Accounts), len(old.Accounts)-failed)
	if failed > 0 {
		return fmt.Errorf("%d 个账号没有导入", failed)
	}
	return nil
}
