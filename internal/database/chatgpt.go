package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"coding-plan-usage/internal/model"
)

var (
	ErrAccountNotFound = errors.New("ChatGPT 账号不存在")
	errNoEncryptionKey = errors.New("未配置 chatgpt.encryption_key")
)

// ChatGPTAccounts lists the authorized logins in the order they were added.
func (database *DB) ChatGPTAccounts(ctx context.Context) ([]model.ChatGPTAccount, error) {
	rows, err := database.sql.QueryContext(ctx, `SELECT id, name, account_id, user_id, email, plan_type, reauth_reason
		FROM chatgpt_accounts ORDER BY created_at, name`)
	if err != nil {
		return nil, fmt.Errorf("读取 ChatGPT 账号: %w", err)
	}
	defer rows.Close()
	var accounts []model.ChatGPTAccount
	for rows.Next() {
		var account model.ChatGPTAccount
		identity := &account.Identity
		if err := rows.Scan(&account.ID, &account.Name, &identity.AccountID, &identity.UserID, &identity.Email, &identity.PlanType, &account.ReauthReason); err != nil {
			return nil, fmt.Errorf("读取 ChatGPT 账号: %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 ChatGPT 账号: %w", err)
	}
	return accounts, nil
}

// ChatGPTCredentials returns one login together with its decrypted tokens.
func (database *DB) ChatGPTCredentials(ctx context.Context, id string) (model.ChatGPTAccount, model.ChatGPTTokens, error) {
	account := model.ChatGPTAccount{ID: id}
	identity := &account.Identity
	var accessToken, refreshToken []byte
	var expiresAt int64
	err := database.sql.QueryRowContext(ctx, `SELECT name, account_id, user_id, email, plan_type, reauth_reason, access_token, refresh_token, expires_at
		FROM chatgpt_accounts WHERE id = ?`, id).
		Scan(&account.Name, &identity.AccountID, &identity.UserID, &identity.Email, &identity.PlanType, &account.ReauthReason, &accessToken, &refreshToken, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return account, model.ChatGPTTokens{}, ErrAccountNotFound
	}
	if err != nil {
		return account, model.ChatGPTTokens{}, fmt.Errorf("读取 ChatGPT 凭证: %w", err)
	}
	tokens := model.ChatGPTTokens{ExpiresAt: time.Unix(expiresAt, 0)}
	if tokens.AccessToken, err = database.decrypt("access_token", accessToken); err != nil {
		return account, model.ChatGPTTokens{}, err
	}
	if tokens.RefreshToken, err = database.decrypt("refresh_token", refreshToken); err != nil {
		return account, model.ChatGPTTokens{}, err
	}
	return account, tokens, nil
}

// AddChatGPTAccount stores a new login and returns its ID. Names and logins are
// both unique.
func (database *DB) AddChatGPTAccount(ctx context.Context, name string, identity model.ChatGPTIdentity, tokens model.ChatGPTTokens, now time.Time) (string, error) {
	accessToken, refreshToken, err := database.encryptTokens(tokens)
	if err != nil {
		return "", err
	}
	var id string
	err = database.sql.QueryRowContext(ctx, `INSERT INTO chatgpt_accounts
		(name, account_id, user_id, email, plan_type, access_token, refresh_token, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		name, identity.AccountID, identity.UserID, identity.Email, identity.PlanType, accessToken, refreshToken, tokens.ExpiresAt.Unix(), now.Unix(), now.Unix()).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("保存 ChatGPT 账号: %w", err)
	}
	return id, nil
}

// SaveChatGPTTokens replaces the tokens of an existing login and clears its
// reauthorization mark. The login itself never changes.
func (database *DB) SaveChatGPTTokens(ctx context.Context, id string, identity model.ChatGPTIdentity, tokens model.ChatGPTTokens, now time.Time) error {
	accessToken, refreshToken, err := database.encryptTokens(tokens)
	if err != nil {
		return err
	}
	return database.updateAccount(ctx, `UPDATE chatgpt_accounts
		SET email = ?, plan_type = ?, access_token = ?, refresh_token = ?, expires_at = ?, reauth_reason = '', updated_at = ?
		WHERE id = ?`,
		identity.Email, identity.PlanType, accessToken, refreshToken, tokens.ExpiresAt.Unix(), now.Unix(), id)
}

// SaveChatGPTPlan records the plan reported along with the usage.
func (database *DB) SaveChatGPTPlan(ctx context.Context, id, planType string) error {
	return database.updateAccount(ctx, "UPDATE chatgpt_accounts SET plan_type = ? WHERE id = ?", planType, id)
}

// MarkChatGPTReauth stops further refresh attempts until the login is
// authorized again.
func (database *DB) MarkChatGPTReauth(ctx context.Context, id, reason string, now time.Time) error {
	return database.updateAccount(ctx, "UPDATE chatgpt_accounts SET reauth_reason = ?, updated_at = ? WHERE id = ?", reason, now.Unix(), id)
}

func (database *DB) RenameChatGPTAccount(ctx context.Context, id, name string, now time.Time) error {
	return database.updateAccount(ctx, "UPDATE chatgpt_accounts SET name = ?, updated_at = ? WHERE id = ?", name, now.Unix(), id)
}

func (database *DB) DeleteChatGPTAccount(ctx context.Context, id string) error {
	return database.updateAccount(ctx, "DELETE FROM chatgpt_accounts WHERE id = ?", id)
}

// AcquireChatGPTRefresh makes the caller the only one, across goroutines and
// processes, that may refresh this login until the lease ends.
func (database *DB) AcquireChatGPTRefresh(ctx context.Context, id string, now, until time.Time) (bool, error) {
	err := database.updateAccount(ctx, "UPDATE chatgpt_accounts SET refresh_lease_until = ? WHERE id = ? AND refresh_lease_until <= ?", until.Unix(), id, now.Unix())
	if errors.Is(err, ErrAccountNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (database *DB) ReleaseChatGPTRefresh(ctx context.Context, id string) error {
	return database.updateAccount(ctx, "UPDATE chatgpt_accounts SET refresh_lease_until = 0 WHERE id = ?", id)
}

func (database *DB) updateAccount(ctx context.Context, statement string, arguments ...any) error {
	result, err := database.sql.ExecContext(ctx, statement, arguments...)
	if err != nil {
		return fmt.Errorf("更新 ChatGPT 账号: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新 ChatGPT 账号: %w", err)
	}
	if affected == 0 {
		return ErrAccountNotFound
	}
	return nil
}

func (database *DB) encryptTokens(tokens model.ChatGPTTokens) (accessToken, refreshToken []byte, err error) {
	if accessToken, err = database.encrypt("access_token", tokens.AccessToken); err != nil {
		return nil, nil, err
	}
	refreshToken, err = database.encrypt("refresh_token", tokens.RefreshToken)
	return accessToken, refreshToken, err
}

// encrypt returns nonce || ciphertext, bound to the column it is stored in.
func (database *DB) encrypt(column, value string) ([]byte, error) {
	if database.aead == nil {
		return nil, errNoEncryptionKey
	}
	nonce := make([]byte, database.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("加密 ChatGPT 凭证: %w", err)
	}
	return database.aead.Seal(nonce, nonce, []byte(value), []byte(column)), nil
}

func (database *DB) decrypt(column string, sealed []byte) (string, error) {
	if database.aead == nil {
		return "", errNoEncryptionKey
	}
	size := database.aead.NonceSize()
	if len(sealed) < size {
		return "", errors.New("ChatGPT 凭证已损坏，请重新授权")
	}
	value, err := database.aead.Open(nil, sealed[:size], sealed[size:], []byte(column))
	if err != nil {
		return "", errors.New("无法解密 ChatGPT 凭证，请检查 chatgpt.encryption_key 是否更换过，或重新授权")
	}
	return string(value), nil
}
