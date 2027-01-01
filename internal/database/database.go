// Package database keeps usage history and ChatGPT logins in SQLite.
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
	`CREATE TABLE usage_samples (
		sampled_at INTEGER NOT NULL, -- Unix 秒
		provider   TEXT NOT NULL,
		account    TEXT NOT NULL,    -- ChatGPT 账号的 id，或配置文件里的账号名称
		level      TEXT NOT NULL,    -- session / weekly / monthly
		percent    REAL NOT NULL,
		reset_at   INTEGER,          -- Unix 秒
		PRIMARY KEY (provider, account, level, sampled_at)
	) STRICT, WITHOUT ROWID;

	CREATE TABLE chatgpt_accounts (
		id                  TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(8)))),
		name                TEXT NOT NULL UNIQUE,
		account_id          TEXT NOT NULL,
		user_id             TEXT NOT NULL,
		email               TEXT NOT NULL,
		plan_type           TEXT NOT NULL,
		access_token        BLOB NOT NULL, -- AES-256-GCM
		refresh_token       BLOB NOT NULL, -- AES-256-GCM
		expires_at          INTEGER NOT NULL,
		reauth_reason       TEXT NOT NULL DEFAULT '',
		refresh_lease_until INTEGER NOT NULL DEFAULT 0,
		created_at          INTEGER NOT NULL,
		updated_at          INTEGER NOT NULL,
		UNIQUE (account_id, user_id)
	) STRICT;`,
}

type DB struct {
	sql *sql.DB
	// aead 为空时不能读写 ChatGPT 凭证，其余功能不受影响。
	aead cipher.AEAD
}

// Open creates or upgrades the database. encryptionKey protects the ChatGPT
// tokens and may be empty when ChatGPT is not configured.
func Open(ctx context.Context, path string, encryptionKey []byte) (*DB, error) {
	database := &DB{}
	if len(encryptionKey) > 0 {
		block, err := aes.NewCipher(encryptionKey)
		if err != nil {
			return nil, fmt.Errorf("初始化凭证加密: %w", err)
		}
		if database.aead, err = cipher.NewGCM(block); err != nil {
			return nil, fmt.Errorf("初始化凭证加密: %w", err)
		}
	}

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
