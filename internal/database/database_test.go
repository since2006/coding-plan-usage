package database

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

var testKey = bytes.Repeat([]byte{7}, 32)

func open(t *testing.T, path string, key []byte) *DB {
	t.Helper()
	database, err := Open(context.Background(), path, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func TestOpenCreatesPrivateFileAndReopens(t *testing.T) {
	// 路径里的空格、问号和百分号不能被当成连接参数。
	path := filepath.Join(t.TempDir(), "a b?c%20d", "usage.db")
	first := open(t, path, testKey)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("permissions = %o, want 600", got)
	}
	var mode string
	if err := first.sql.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	open(t, path, testKey)
}

func TestOpenRejectsNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	database := open(t, path, testKey)
	if _, err := database.sql.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	_ = database.Close()
	if _, err := Open(context.Background(), path, testKey); err == nil || !strings.Contains(err.Error(), "99") {
		t.Fatalf("Open() error = %v, want version error", err)
	}
}

func TestRecordUsageSkipsFailedAccounts(t *testing.T) {
	database := open(t, filepath.Join(t.TempDir(), "usage.db"), testKey)
	sampledAt := time.Unix(1_800_000_000, 0)
	resetAt := sampledAt.Add(time.Hour)
	err := database.RecordUsage(context.Background(), sampledAt, []model.AccountUsage{
		{ID: "id-1", Account: "a", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 12.5, ResetAt: &resetAt},
			{Level: model.LevelWeekly, Percent: 40},
		}},
		{ID: "id-2", Account: "b", Error: "timeout"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := database.sql.QueryRow(`SELECT group_concat(sampled_at || '|' || account_id || '|' || level || '|' || percent || '|' || ifnull(reset_at, 'null'), ' ' ORDER BY level)
		FROM usage_samples`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "1800000000|id-1|session|12.5|1800003600 1800000000|id-1|weekly|40.0|null"; got != want {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

func TestUsageHistoryGroupsSamplesByAccount(t *testing.T) {
	ctx := context.Background()
	database := open(t, filepath.Join(t.TempDir(), "usage.db"), testKey)
	first := add(t, database, volcAccount)
	second := add(t, database, model.Account{Provider: model.ProviderZhipu, Name: "zhipu", Credentials: model.Credentials{APIKey: "key"}})
	deleted := add(t, database, model.Account{Provider: model.ProviderZhipu, Name: "deleted", Credentials: model.Credentials{APIKey: "key"}})
	start := time.Unix(1_800_000_000, 0)
	reset := start.Add(time.Hour)
	for index := range 3 {
		period := func(level string, percent float64) []model.Period {
			return []model.Period{{Level: level, Percent: percent, ResetAt: &reset}}
		}
		err := database.RecordUsage(ctx, start.Add(time.Duration(index)*time.Minute), []model.AccountUsage{
			{ID: deleted.ID, Periods: period(model.LevelWeekly, 1)},
			{ID: second.ID, Periods: []model.Period{{Level: model.LevelWeekly, Percent: 7}}},
			{ID: first.ID, Periods: append(period(model.LevelWeekly, float64(index)), period(model.LevelSession, 99)...)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := database.DeleteAccount(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.RenameAccount(ctx, second.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	got, err := database.UsageHistory(ctx, model.LevelWeekly, start.Add(time.Minute))
	want := []model.UsageSeries{
		{Account: "volc", Provider: model.ProviderVolcengine, Samples: []model.UsageSample{{At: start.Add(time.Minute), Percent: 1, ResetAt: reset}, {At: start.Add(2 * time.Minute), Percent: 2, ResetAt: reset}}},
		{Account: "renamed", Provider: model.ProviderZhipu, Samples: []model.UsageSample{{At: start.Add(time.Minute), Percent: 7}, {At: start.Add(2 * time.Minute), Percent: 7}}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("history = %+v, %v, want %+v", got, err, want)
	}
}

var volcAccount = model.Account{Provider: model.ProviderVolcengine, Name: "volc", Credentials: model.Credentials{AccessKeyID: "plain-ak", SecretAccessKey: "plain-sk"}}

func add(t *testing.T, database *DB, account model.Account) model.Account {
	t.Helper()
	added, err := database.AddAccount(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	return added
}

func TestAccountsAreStoredEncryptedInOrder(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "usage.db")
	database := open(t, path, testKey)
	login := model.ChatGPTLogin{AccountID: "workspace", UserID: "user", Email: "plain@example.com", AccessToken: "plain-access", RefreshToken: "plain-refresh", ExpiresAt: time.Unix(1_800_000_000, 0).UTC()}
	want := []model.Account{
		add(t, database, volcAccount),
		add(t, database, model.Account{Provider: model.ProviderZhipu, Name: " a ", Credentials: model.Credentials{APIKey: "plain-key"}}),
		add(t, database, model.Account{Provider: model.ProviderChatGPT, Name: "gpt", Credentials: model.Credentials{ChatGPT: login}}),
	}
	if want[1].Name != "a" || len(want[0].ID) != 16 || want[0].ID == want[1].ID {
		t.Fatalf("added = %+v", want)
	}
	if got, err := database.Accounts(ctx); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("accounts = %+v, %v, want %+v", got, err, want)
	}

	if err := database.MarkReauth(ctx, want[2].ID, "expired"); err != nil {
		t.Fatal(err)
	}
	if got, err := database.Account(ctx, want[2].ID); err != nil || got.ReauthReason != "expired" {
		t.Fatalf("account = %+v, %v", got, err)
	}
	if err := database.SavePlatformID(ctx, want[0].ID, "2100000001"); err != nil {
		t.Fatal(err)
	}
	if got, err := database.Account(ctx, want[0].ID); err != nil || got.PlatformID != "2100000001" {
		t.Fatalf("account = %+v, %v", got, err)
	}
	// 换了密钥就可能是另一个账号，旧的 ID 不能留着。
	if err := database.SaveCredentials(ctx, want[0].ID, want[0].Credentials); err != nil {
		t.Fatal(err)
	}
	if got, err := database.Account(ctx, want[0].ID); err != nil || got != want[0] {
		t.Fatalf("account = %+v, %v, want %+v", got, err, want[0])
	}
	want[2].ChatGPT.RefreshToken = "plain-rotated"
	if err := database.SaveCredentials(ctx, want[2].ID, want[2].Credentials); err != nil {
		t.Fatal(err)
	}
	if got, err := database.Account(ctx, want[2].ID); err != nil || got != want[2] {
		t.Fatalf("account = %+v, %v, want %+v", got, err, want[2])
	}
	_ = database.Close()

	files, err := filepath.Glob(path + "*")
	if err != nil || len(files) == 0 {
		t.Fatalf("files = %v, %v", files, err)
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(content, []byte("plain")) {
			t.Fatalf("%s contains a plaintext credential", file)
		}
	}
	other := open(t, path, bytes.Repeat([]byte{8}, 32))
	if _, err := other.Accounts(ctx); err == nil || !strings.Contains(err.Error(), "encryption_key") {
		t.Fatalf("wrong key error = %v", err)
	}
}

func TestUpgradeKeepsAccountsAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "usage.db")
	current := migrations
	t.Cleanup(func() { migrations = current })
	migrations = current[:1]
	old := open(t, path, testKey)
	account := add(t, old, volcAccount)
	sampledAt := time.Unix(1_800_000_000, 0)
	if err := old.RecordUsage(ctx, sampledAt, []model.AccountUsage{{ID: account.ID, Periods: []model.Period{{Level: model.LevelWeekly, Percent: 40}}}}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	migrations = current
	upgraded := open(t, path, testKey)
	if got, err := upgraded.Accounts(ctx); err != nil || !reflect.DeepEqual(got, []model.Account{account}) {
		t.Fatalf("accounts = %+v, %v, want %+v", got, err, account)
	}
	if got, err := upgraded.UsageHistory(ctx, model.LevelWeekly, sampledAt); err != nil || len(got) != 1 || got[0].Samples[0].Percent != 40 {
		t.Fatalf("history = %+v, %v", got, err)
	}
}

func TestAccountsAreValidated(t *testing.T) {
	ctx := context.Background()
	database := open(t, filepath.Join(t.TempDir(), "usage.db"), testKey)
	first := add(t, database, volcAccount)
	second := add(t, database, model.Account{Provider: model.ProviderZhipu, Name: "zhipu", Credentials: model.Credentials{APIKey: "key"}})

	for _, name := range []string{" ", " volc ", "a\nb", strings.Repeat("长", maxNameLength+1)} {
		account := volcAccount
		account.Name = name
		if _, err := database.AddAccount(ctx, account); err == nil {
			t.Errorf("AddAccount(%q) succeeded", name)
		}
		if err := database.RenameAccount(ctx, second.ID, name); err == nil {
			t.Errorf("RenameAccount(%q) succeeded", name)
		}
	}
	for _, account := range []model.Account{
		{Provider: model.ProviderVolcengine, Name: "x", Credentials: model.Credentials{AccessKeyID: "ak"}},
		{Provider: model.ProviderZhipu, Name: "x", Credentials: model.Credentials{AccessKeyID: "ak", SecretAccessKey: "sk"}},
		{Provider: model.ProviderChatGPT, Name: "x"},
		{Provider: "other", Name: "x", Credentials: model.Credentials{APIKey: "key"}},
	} {
		if _, err := database.AddAccount(ctx, account); err == nil {
			t.Errorf("AddAccount(%+v) succeeded", account)
		}
	}

	for _, name := range []string{"volc", "renamed"} { // 保存原名称不算冲突
		if err := database.RenameAccount(ctx, first.ID, name); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.DeleteAccount(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if accounts, err := database.Accounts(ctx); err != nil || len(accounts) != 1 || accounts[0].ID != first.ID || accounts[0].Name != "renamed" {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	_, missing := database.Account(ctx, second.ID)
	for _, err := range []error{missing, database.DeleteAccount(ctx, second.ID), database.RenameAccount(ctx, second.ID, "free"), database.SaveCredentials(ctx, second.ID, model.Credentials{})} {
		if !errors.Is(err, ErrAccountNotFound) {
			t.Errorf("missing account error = %v", err)
		}
	}
}

func TestRefreshLeaseIsExclusiveAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "usage.db")
	first, second := open(t, path, testKey), open(t, path, testKey)
	now := time.Unix(1_800_000_000, 0)
	id := add(t, first, volcAccount).ID
	acquire := func(database *DB, at time.Time) bool {
		t.Helper()
		acquired, err := database.AcquireRefresh(ctx, id, at, at.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return acquired
	}
	if !acquire(first, now) || acquire(second, now.Add(30*time.Second)) {
		t.Fatal("only the first caller may hold the lease")
	}
	if !acquire(second, now.Add(time.Minute)) {
		t.Fatal("an expired lease must be available again")
	}
	if err := second.ReleaseRefresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !acquire(first, now.Add(time.Minute)) {
		t.Fatal("a released lease must be available again")
	}
}
