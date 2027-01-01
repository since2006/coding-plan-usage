package database

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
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
	first := open(t, path, nil)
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
	open(t, path, nil)
}

func TestOpenRejectsNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.db")
	database := open(t, path, nil)
	if _, err := database.sql.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	_ = database.Close()
	if _, err := Open(context.Background(), path, nil); err == nil || !strings.Contains(err.Error(), "99") {
		t.Fatalf("Open() error = %v, want version error", err)
	}
}

func TestRecordUsageSkipsFailedAccounts(t *testing.T) {
	database := open(t, filepath.Join(t.TempDir(), "usage.db"), nil)
	sampledAt := time.Unix(1_800_000_000, 0)
	resetAt := sampledAt.Add(time.Hour)
	err := database.RecordUsage(context.Background(), sampledAt, []model.AccountUsage{
		{Account: "a", Provider: "zhipu", Periods: []model.Period{
			{Level: model.LevelSession, Percent: 12.5, ResetAt: &resetAt},
			{Level: model.LevelWeekly, Percent: 40},
		}},
		{Account: "b", Provider: "chatgpt", Error: "timeout"},
		{ID: "id-1", Account: "c", Provider: "chatgpt", Periods: []model.Period{{Level: model.LevelWeekly, Percent: 50}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.sql.Query(`SELECT sampled_at || '|' || provider || '|' || account || '|' || level || '|' || percent || '|' || ifnull(reset_at, 'null')
		FROM usage_samples ORDER BY provider DESC, level`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	want := "1800000000|zhipu|a|session|12.5|1800003600\n1800000000|zhipu|a|weekly|40.0|null\n1800000000|chatgpt|id-1|weekly|50.0|null"
	if strings.Join(got, "\n") != want {
		t.Fatalf("rows = %q, want %q", got, want)
	}
}

func TestChatGPTTokensAreEncryptedAndKeyed(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "usage.db")
	database := open(t, path, testKey)
	now := time.Unix(1_800_000_000, 0)
	identity := model.ChatGPTIdentity{AccountID: "acc", UserID: "user", Email: "a@example.com", PlanType: "plus"}
	tokens := model.ChatGPTTokens{AccessToken: "plain-access", RefreshToken: "plain-refresh", ExpiresAt: now.Add(time.Hour)}
	id, err := database.AddChatGPTAccount(ctx, "main", identity, tokens, now)
	if err != nil {
		t.Fatal(err)
	}
	account, loaded, err := database.ChatGPTCredentials(ctx, id)
	if err != nil || loaded != tokens || account.Identity != identity || account.Name != "main" {
		t.Fatalf("credentials = %+v %+v, %v", account, loaded, err)
	}
	if _, err := database.AddChatGPTAccount(ctx, "other", identity, tokens, now); err == nil {
		t.Fatal("the same login must not be added twice")
	}

	if err := database.MarkChatGPTReauth(ctx, id, "expired", now); err != nil {
		t.Fatal(err)
	}
	tokens.RefreshToken = "plain-rotated"
	if err := database.SaveChatGPTTokens(ctx, id, identity, tokens, now); err != nil {
		t.Fatal(err)
	}
	if account, loaded, err = database.ChatGPTCredentials(ctx, id); err != nil || loaded != tokens || account.ReauthReason != "" {
		t.Fatalf("after save = %+v %+v, %v", account, loaded, err)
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
		if bytes.Contains(content, []byte("plain-")) {
			t.Fatalf("%s contains a plaintext token", file)
		}
	}
	other := open(t, path, bytes.Repeat([]byte{8}, 32))
	if _, _, err := other.ChatGPTCredentials(ctx, id); err == nil || !strings.Contains(err.Error(), "encryption_key") {
		t.Fatalf("wrong key error = %v", err)
	}
}

func TestChatGPTRefreshLeaseIsExclusiveAcrossConnections(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "usage.db")
	first, second := open(t, path, testKey), open(t, path, testKey)
	now := time.Unix(1_800_000_000, 0)
	id, err := first.AddChatGPTAccount(ctx, "main", model.ChatGPTIdentity{AccountID: "acc", UserID: "user"}, model.ChatGPTTokens{}, now)
	if err != nil {
		t.Fatal(err)
	}
	acquire := func(database *DB, at time.Time) bool {
		t.Helper()
		acquired, err := database.AcquireChatGPTRefresh(ctx, id, at, at.Add(time.Minute))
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
	if err := second.ReleaseChatGPTRefresh(ctx, id); err != nil {
		t.Fatal(err)
	}
	if !acquire(first, now.Add(time.Minute)) {
		t.Fatal("a released lease must be available again")
	}
	if err := first.DeleteChatGPTAccount(ctx, "missing"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("delete missing = %v", err)
	}
}

func TestHistorySurvivesRename(t *testing.T) {
	ctx := context.Background()
	database := open(t, filepath.Join(t.TempDir(), "usage.db"), testKey)
	now := time.Unix(1_800_000_000, 0)
	identity := model.ChatGPTIdentity{AccountID: "acc", UserID: "user"}
	id, err := database.AddChatGPTAccount(ctx, "old", identity, model.ChatGPTTokens{}, now)
	if err != nil {
		t.Fatal(err)
	}
	usage := []model.AccountUsage{{ID: id, Account: "old", Provider: "chatgpt", Periods: []model.Period{{Level: model.LevelWeekly, Percent: 50}}}}
	if err := database.RecordUsage(ctx, now, usage); err != nil {
		t.Fatal(err)
	}
	if err := database.RenameChatGPTAccount(ctx, id, "new", now); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := database.sql.QueryRow("SELECT name FROM usage_samples JOIN chatgpt_accounts ON id = account").Scan(&name); err != nil || name != "new" {
		t.Fatalf("name = %q, %v", name, err)
	}

	// 删除后重新添加同一个登录，当成新账号。
	if err := database.DeleteChatGPTAccount(ctx, id); err != nil {
		t.Fatal(err)
	}
	if again, err := database.AddChatGPTAccount(ctx, "new", identity, model.ChatGPTTokens{}, now); err != nil || again == id {
		t.Fatalf("ID = %q, %v", again, err)
	}
}
