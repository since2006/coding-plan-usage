package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"coding-plan-usage/internal/model"
)

const maxNameLength = 60

var ErrAccountNotFound = errors.New("账号不存在，可能已经被删除")

const selectAccounts = "SELECT id, provider, name, credentials, reauth_reason, platform_id FROM accounts"

// Accounts lists the accounts in the order they were added.
func (database *DB) Accounts(ctx context.Context) ([]model.Account, error) {
	rows, err := database.sql.QueryContext(ctx, selectAccounts+" ORDER BY rowid")
	if err != nil {
		return nil, fmt.Errorf("读取账号: %w", err)
	}
	defer rows.Close()
	var accounts []model.Account
	for rows.Next() {
		account, err := database.scanAccount(rows.Scan)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取账号: %w", err)
	}
	return accounts, nil
}

func (database *DB) Account(ctx context.Context, id string) (model.Account, error) {
	return database.scanAccount(database.sql.QueryRowContext(ctx, selectAccounts+" WHERE id = ?", id).Scan)
}

func (database *DB) scanAccount(scan func(...any) error) (model.Account, error) {
	var account model.Account
	var sealed []byte
	err := scan(&account.ID, &account.Provider, &account.Name, &sealed, &account.ReauthReason, &account.PlatformID)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Account{}, ErrAccountNotFound
	}
	if err != nil {
		return model.Account{}, fmt.Errorf("读取账号: %w", err)
	}
	account.Credentials, err = database.decrypt(sealed)
	return account, err
}

// AvailableName cleans a name and checks that no other account uses it. id is
// the account that will get the name, or empty for a new one.
func (database *DB) AvailableName(ctx context.Context, name, id string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("账号名称需要 1 到 %d 个字符，且不能包含换行等控制字符", maxNameLength)
	}
	var taken bool
	if err := database.sql.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts WHERE name = ? AND id <> ?)", name, id).Scan(&taken); err != nil {
		return "", fmt.Errorf("读取账号: %w", err)
	}
	if taken {
		return "", fmt.Errorf("账号名称 %q 已被使用", name)
	}
	return name, nil
}

// AddAccount stores a new account and returns it with its ID.
func (database *DB) AddAccount(ctx context.Context, account model.Account) (model.Account, error) {
	if err := account.Validate(); err != nil {
		return model.Account{}, err
	}
	var err error
	if account.Name, err = database.AvailableName(ctx, account.Name, ""); err != nil {
		return model.Account{}, err
	}
	sealed, err := database.encrypt(account.Credentials)
	if err != nil {
		return model.Account{}, err
	}
	err = database.sql.QueryRowContext(ctx, "INSERT INTO accounts (provider, name, credentials) VALUES (?, ?, ?) RETURNING id",
		account.Provider, account.Name, sealed).Scan(&account.ID)
	if err != nil {
		return model.Account{}, fmt.Errorf("保存账号: %w", err)
	}
	return account, nil
}

func (database *DB) RenameAccount(ctx context.Context, id, name string) error {
	name, err := database.AvailableName(ctx, name, id)
	if err != nil {
		return err
	}
	return database.updateAccount(ctx, "UPDATE accounts SET name = ? WHERE id = ?", name, id)
}

// SaveCredentials replaces the credentials and clears what was learned with the
// old ones.
func (database *DB) SaveCredentials(ctx context.Context, id string, credentials model.Credentials) error {
	sealed, err := database.encrypt(credentials)
	if err != nil {
		return err
	}
	return database.updateAccount(ctx, "UPDATE accounts SET credentials = ?, reauth_reason = '', platform_id = '' WHERE id = ?", sealed, id)
}

// MarkReauth stops further refresh attempts until the account is authorized
// again.
func (database *DB) MarkReauth(ctx context.Context, id, reason string) error {
	return database.updateAccount(ctx, "UPDATE accounts SET reauth_reason = ? WHERE id = ?", reason, id)
}

func (database *DB) SavePlatformID(ctx context.Context, id, platformID string) error {
	return database.updateAccount(ctx, "UPDATE accounts SET platform_id = ? WHERE id = ?", platformID, id)
}

func (database *DB) DeleteAccount(ctx context.Context, id string) error {
	return database.updateAccount(ctx, "DELETE FROM accounts WHERE id = ?", id)
}

// AcquireRefresh makes the caller the only one, across goroutines and
// processes, that may refresh this account until the lease ends.
func (database *DB) AcquireRefresh(ctx context.Context, id string, now, until time.Time) (bool, error) {
	err := database.updateAccount(ctx, "UPDATE accounts SET refresh_lease_until = ? WHERE id = ? AND refresh_lease_until <= ?", until.Unix(), id, now.Unix())
	if errors.Is(err, ErrAccountNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (database *DB) ReleaseRefresh(ctx context.Context, id string) error {
	return database.updateAccount(ctx, "UPDATE accounts SET refresh_lease_until = 0 WHERE id = ?", id)
}

func (database *DB) updateAccount(ctx context.Context, statement string, arguments ...any) error {
	result, err := database.sql.ExecContext(ctx, statement, arguments...)
	if err != nil {
		return fmt.Errorf("更新账号: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新账号: %w", err)
	}
	if affected == 0 {
		return ErrAccountNotFound
	}
	return nil
}

// encrypt returns nonce || ciphertext.
func (database *DB) encrypt(credentials model.Credentials) ([]byte, error) {
	plain, err := json.Marshal(credentials)
	if err != nil {
		return nil, fmt.Errorf("加密账号凭证: %w", err)
	}
	nonce := make([]byte, database.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("加密账号凭证: %w", err)
	}
	return database.aead.Seal(nonce, nonce, plain, nil), nil
}

func (database *DB) decrypt(sealed []byte) (model.Credentials, error) {
	var credentials model.Credentials
	size := database.aead.NonceSize()
	if len(sealed) < size {
		return credentials, errors.New("账号凭证已损坏")
	}
	plain, err := database.aead.Open(nil, sealed[:size], sealed[size:], nil)
	if err != nil {
		return credentials, errors.New("无法解密账号凭证，请检查 database.encryption_key 是否更换过")
	}
	if err := json.Unmarshal(plain, &credentials); err != nil {
		return credentials, errors.New("账号凭证已损坏")
	}
	return credentials, nil
}
