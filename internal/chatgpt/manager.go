package chatgpt

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	authorizationLifetime    = 30 * time.Minute
	maxPendingAuthorizations = 20

	// refreshAhead 与 Codex 一致：access token 剩余不足 5 分钟时提前刷新。
	refreshAhead   = 5 * time.Minute
	refreshTimeout = 15 * time.Second
	saveTimeout    = 10 * time.Second
	// refreshLease 必须长于刷新加保存的时间；进程崩溃后最多等待这么久。
	refreshLease    = time.Minute
	refreshLeaseGap = 250 * time.Millisecond
)

// Store keeps the accounts together with their tokens.
type Store interface {
	Accounts(ctx context.Context) ([]model.Account, error)
	Account(ctx context.Context, id string) (model.Account, error)
	AvailableName(ctx context.Context, name, id string) (string, error)
	AddAccount(ctx context.Context, account model.Account) (model.Account, error)
	SaveCredentials(ctx context.Context, id string, credentials model.Credentials) error
	MarkReauth(ctx context.Context, id, reason string) error
	AcquireRefresh(ctx context.Context, id string, now, until time.Time) (bool, error)
	ReleaseRefresh(ctx context.Context, id string) error
}

// Manager authorizes ChatGPT logins, keeps their tokens fresh and reads usage.
type Manager struct {
	client *Client
	store  Store
	logger *slog.Logger
	now    func() time.Time

	mutex   sync.Mutex
	pending map[string]pendingAuthorization
}

type pendingAuthorization struct {
	model.ChatGPTAuthorization
	verifier  string
	startedAt time.Time
}

func NewManager(client *Client, store Store, logger *slog.Logger) *Manager {
	return &Manager{
		client:  client,
		store:   store,
		logger:  logger,
		now:     time.Now,
		pending: make(map[string]pendingAuthorization),
	}
}

// Authorize starts the login for a new account and returns its state.
func (manager *Manager) Authorize(ctx context.Context, name string) (string, error) {
	name, err := manager.store.AvailableName(ctx, name, "")
	if err != nil {
		return "", err
	}
	return manager.startAuthorization(name, ""), nil
}

// Reauthorize starts a new login for an existing account.
func (manager *Manager) Reauthorize(ctx context.Context, id string) (string, error) {
	account, err := manager.store.Account(ctx, id)
	if err != nil {
		return "", err
	}
	return manager.startAuthorization(account.Name, account.ID), nil
}

func (manager *Manager) startAuthorization(name, accountID string) string {
	state, verifier := rand.Text()+rand.Text(), rand.Text()+rand.Text()
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	manager.prunePending()
	manager.pending[state] = pendingAuthorization{
		ChatGPTAuthorization: model.ChatGPTAuthorization{State: state, Name: name, URL: authorizationURL(state, verifier), AccountID: accountID},
		verifier:             verifier,
		startedAt:            manager.now(),
	}
	return state
}

// Pending returns a login that can still be completed.
func (manager *Manager) Pending(state string) (model.ChatGPTAuthorization, bool) {
	manager.mutex.Lock()
	defer manager.mutex.Unlock()
	authorization, exists := manager.lookupPending(state)
	return authorization.ChatGPTAuthorization, exists
}

// Complete finishes a login with the callback address pasted by the person and
// returns the account. A malformed address keeps the login pending.
func (manager *Manager) Complete(ctx context.Context, state, callback string) (model.Account, error) {
	manager.mutex.Lock()
	authorization, exists := manager.lookupPending(state)
	if !exists {
		manager.mutex.Unlock()
		return model.Account{}, errors.New("这次授权已完成或已过期，请重新开始")
	}
	code, err := parseCallback(callback, state)
	if err == nil {
		// code 只能使用一次，无论换取是否成功都要重新开始。
		delete(manager.pending, state)
	}
	manager.mutex.Unlock()
	if err != nil {
		return model.Account{}, err
	}

	// 浏览器断开后仍要保存已经换到的凭证。
	ctx = context.WithoutCancel(ctx)
	exchangeContext, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	login, err := manager.client.exchange(exchangeContext, code, authorization.verifier)
	if err != nil {
		return model.Account{}, err
	}

	accounts, err := manager.store.Accounts(ctx)
	if err != nil {
		return model.Account{}, err
	}
	account := model.Account{ID: authorization.AccountID, Provider: model.ProviderChatGPT, Name: authorization.Name, Credentials: model.Credentials{ChatGPT: login}}
	for _, existing := range accounts {
		same, target := existing.ChatGPT.Same(login), existing.ID == account.ID
		switch {
		case same && !target:
			return model.Account{}, fmt.Errorf("这个 ChatGPT 登录已经添加为 %q", existing.Name)
		case target && !same:
			return model.Account{}, fmt.Errorf("登录的账号 %s 与 %q 原来的账号 %s 不一致，没有保存", login.Email, existing.Name, existing.ChatGPT.Email)
		}
	}
	if account.ID == "" {
		return manager.store.AddAccount(ctx, account)
	}
	return account, manager.store.SaveCredentials(ctx, account.ID, account.Credentials)
}

// GetCodingPlanUsage reads the quota of one account, refreshing its tokens when
// they are about to expire or are rejected.
func (manager *Manager) GetCodingPlanUsage(ctx context.Context, id string) (model.Usage, error) {
	login, err := manager.login(ctx, id, "")
	if err != nil {
		return model.Usage{}, err
	}
	usage, err := manager.client.Usage(ctx, login.AccessToken, login.AccountID)
	if errors.Is(err, errUnauthorized) {
		if login, err = manager.login(ctx, id, login.AccessToken); err != nil {
			return model.Usage{}, err
		}
		usage, err = manager.client.Usage(ctx, login.AccessToken, login.AccountID)
	}
	return usage, err
}

// login returns usable tokens. rejected is an access token that the server
// refused although it has not expired.
func (manager *Manager) login(ctx context.Context, id, rejected string) (model.ChatGPTLogin, error) {
	leased := false
	for {
		// 拿到租约后必须重新读取：等待期间其他进程可能已经刷新过。
		account, err := manager.store.Account(ctx, id)
		if err == nil && account.ReauthReason != "" {
			err = reauthRequired(account.ReauthReason)
		}
		login := account.ChatGPT
		usable := login.AccessToken != rejected && login.ExpiresAt.After(manager.now().Add(refreshAhead))
		if err == nil && !usable && leased {
			login, err = manager.refresh(ctx, account)
			usable = true
		}
		if err != nil || usable {
			if leased {
				manager.release(ctx, account)
			}
			return login, err
		}

		now := manager.now()
		if leased, err = manager.store.AcquireRefresh(ctx, id, now, now.Add(refreshLease)); err != nil {
			return model.ChatGPTLogin{}, err
		}
		if !leased {
			select {
			case <-ctx.Done():
				return model.ChatGPTLogin{}, ctx.Err()
			case <-time.After(refreshLeaseGap):
			}
		}
	}
}

// refresh must run while holding the lease. Once the request is sent the old
// refresh token may be void, so neither step is abandoned when ctx ends.
func (manager *Manager) refresh(ctx context.Context, account model.Account) (model.ChatGPTLogin, error) {
	ctx = context.WithoutCancel(ctx)
	refreshContext, cancelRefresh := context.WithTimeout(ctx, refreshTimeout)
	defer cancelRefresh()
	login, err := manager.client.refresh(refreshContext, account.ChatGPT)

	saveContext, cancelSave := context.WithTimeout(ctx, saveTimeout)
	defer cancelSave()
	var permanent *reauthError
	if errors.As(err, &permanent) {
		if markErr := manager.store.MarkReauth(saveContext, account.ID, permanent.reason); markErr != nil {
			manager.logger.Error("记录 ChatGPT 授权失效失败", "account", account.Name, "error", markErr)
		}
		return model.ChatGPTLogin{}, reauthRequired(permanent.reason)
	}
	if err != nil {
		return model.ChatGPTLogin{}, fmt.Errorf("刷新 ChatGPT 凭证失败: %w", err)
	}
	if err := manager.store.SaveCredentials(saveContext, account.ID, model.Credentials{ChatGPT: login}); err != nil {
		return model.ChatGPTLogin{}, fmt.Errorf("保存刷新后的 ChatGPT 凭证失败: %w", err)
	}
	manager.logger.Info("ChatGPT 凭证已刷新", "account", account.Name, "expires_at", login.ExpiresAt)
	return login, nil
}

func (manager *Manager) release(ctx context.Context, account model.Account) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := manager.store.ReleaseRefresh(ctx, account.ID); err != nil {
		manager.logger.Warn("释放 ChatGPT 刷新租约失败", "account", account.Name, "error", err)
	}
}

func reauthRequired(reason string) error {
	return fmt.Errorf("ChatGPT 授权已失效，需要重新授权：%s", reason)
}

func (manager *Manager) lookupPending(state string) (pendingAuthorization, bool) {
	authorization, exists := manager.pending[state]
	if exists && manager.now().Sub(authorization.startedAt) > authorizationLifetime {
		delete(manager.pending, state)
		return pendingAuthorization{}, false
	}
	return authorization, exists
}

// prunePending drops expired logins and keeps room for one more.
func (manager *Manager) prunePending() {
	oldest := ""
	for state, authorization := range manager.pending {
		if manager.now().Sub(authorization.startedAt) > authorizationLifetime {
			delete(manager.pending, state)
			continue
		}
		if oldest == "" || authorization.startedAt.Before(manager.pending[oldest].startedAt) {
			oldest = state
		}
	}
	if len(manager.pending) >= maxPendingAuthorizations {
		delete(manager.pending, oldest)
	}
}
