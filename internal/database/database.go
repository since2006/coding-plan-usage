// Package database keeps the accounts and their usage history in SQLite.
package database

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // 纯 Go 驱动，CGO_ENABLED=0 也能构建
)

// migrations run in order; PRAGMA user_version counts the applied ones. Only
// append to this list: released entries must never change.
var migrations = []string{
	`CREATE TABLE accounts (
		id                  TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(8)))),
		provider            TEXT NOT NULL,    -- volcengine / zhipu / chatgpt
		name                TEXT NOT NULL UNIQUE,
		credentials         BLOB NOT NULL,    -- AES-256-GCM 加密的 JSON
		reauth_reason       TEXT NOT NULL DEFAULT '',        -- 只用于 ChatGPT
		refresh_lease_until INTEGER NOT NULL DEFAULT 0,      -- 只用于 ChatGPT
		created_at          INTEGER NOT NULL DEFAULT (unixepoch())
	) STRICT;

	CREATE TABLE usage_samples (
		sampled_at INTEGER NOT NULL, -- Unix 秒
		account_id TEXT NOT NULL,
		level      TEXT NOT NULL,    -- session / weekly / monthly
		percent    REAL NOT NULL,
		reset_at   INTEGER,          -- Unix 秒
		PRIMARY KEY (account_id, level, sampled_at)
	) STRICT, WITHOUT ROWID;`,
	`ALTER TABLE accounts ADD COLUMN platform_id TEXT NOT NULL DEFAULT ''`, // 平台上的账号 ID，只用于显示
}

type DB struct {
	sql  *sql.DB
	aead cipher.AEAD
}

// Open creates or upgrades the database. encryptionKey protects the account
// credentials and must be 32 bytes long.
func Open(ctx context.Context, path string, encryptionKey []byte) (*DB, error) {
	block, err := aes.NewCipher(encryptionKey)
	if err != nil {
		return nil, fmt.Errorf("初始化凭证加密: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化凭证加密: %w", err)
	}
	database := &DB{aead: aead}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据库目录: %w", err)
	}
	// SQLite 按 umask 建文件，提前创建以限制权限；-wal 和 -shm 会沿用主文件的权限。
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建数据库文件: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("创建数据库文件: %w", err)
	}

	source := url.URL{
		Scheme: "file",
		Opaque: (&url.URL{Path: path}).EscapedPath(),
		RawQuery: url.Values{
			"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)"},
			"_txlock": {"immediate"},
		}.Encode(),
	}
	if database.sql, err = sql.Open("sqlite", source.String()); err != nil {
		return nil, fmt.Errorf("打开数据库: %w", err)
	}
	// 写入量很小，单连接可以避免进程内互相等待写锁。
	database.sql.SetMaxOpenConns(1)
	if err := database.migrate(ctx); err != nil {
		_ = database.sql.Close()
		return nil, err
	}
	return database, nil
}

func (database *DB) Close() error { return database.sql.Close() }

func (database *DB) migrate(ctx context.Context) error {
	return database.transact(ctx, func(transaction *sql.Tx) error {
		var version int
		if err := transaction.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return fmt.Errorf("读取数据库版本: %w", err)
		}
		if version > len(migrations) {
			return fmt.Errorf("数据库版本 %d 高于程序支持的 %d，请使用更新的程序", version, len(migrations))
		}
		for ; version < len(migrations); version++ {
			if _, err := transaction.ExecContext(ctx, migrations[version]); err != nil {
				return fmt.Errorf("升级数据库到版本 %d: %w", version+1, err)
			}
		}
		_, err := transaction.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version))
		return err
	})
}

func (database *DB) transact(ctx context.Context, task func(*sql.Tx) error) error {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("打开数据库事务: %w", err)
	}
	if err := task(transaction); err != nil {
		return errors.Join(err, ignoreDone(transaction.Rollback()))
	}
	return transaction.Commit()
}

func ignoreDone(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}
