package chatgpt

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"coding-plan-usage/internal/model"
)

const (
	authorizationLifetime    = 30 * time.Minute
	maxPendingAuthorizations = 20
	maxNameLength            = 60

	// refreshAhead 与 Codex 一致：access token 剩余不足 5 分钟时提前刷新。
	refreshAhead   = 5 * time.Minute
	refreshTimeout = 15 * time.Second
	saveTimeout    = 10 * time.Second
	// refreshLease 必须长于刷新加保存的时间；进程崩溃后最多等待这么久。
	refreshLease    = time.Minute
	refreshLeaseGap = 250 * time.Millisecond
)

// Store persists the authorized logins.
type Store interface {
	ChatGPTAccounts(ctx context.Context) ([]model.ChatGPTAccount, error)
	ChatGPTCredentials(ctx context.Context, id string) (model.ChatGPTAccount, model.ChatGPTTokens, error)
	AddChatGPTAccount(ctx context.Context, name string, identity model.ChatGPTIdentity, tokens model.ChatGPTTokens, now time.Time) (id string, err error)
	SaveChatGPTTokens(ctx context.Context, id string, identity model.ChatGPTIdentity, tokens model.ChatGPTTokens, now time.Time) error
	SaveChatGPTPlan(ctx context.Context, id, planType string) error
	MarkChatGPTReauth(ctx context.Context, id, reason string, now time.Time) error
	RenameChatGPTAccount(ctx context.Context, id, name string, now time.Time) error
	DeleteChatGPTAccount(ctx context.Context, id string) error
	AcquireChatGPTRefresh(ctx context.Context, id string, now, until time.Time) (bool, error)
	ReleaseChatGPTRefresh(ctx context.Context, id string) error
}

// Manager authorizes ChatGPT logins, keeps their tokens fresh and reads usage.
type Manager struct {
	client *Client
	store  Store
	// reserved 是配置文件里已经使用的账号名。
	reserved map[string]struct{}
	logger   *slog.Logger
	now      func() time.Time

	mutex   sync.Mutex
	pending map[string]pendingAuthorization
}

type pendingAuthorization struct {
	model.ChatGPTAuthorization
	verifier  string
	startedAt time.Time
}

func NewManager(client *Client, store Store, reservedNames []string, logger *slog.Logger) *Manager {
	reserved := make(map[string]struct{}, len(reservedNames))
	for _, name := range reservedNames {
		reserved[name] = struct{}{}
	}
	return &Manager{
		client:   client,
		store:    store,
		reserved: reserved,
		logger:   logger,
		now:      time.Now,
		pending:  make(map[string]pendingAuthorization),
	}
}

// Accounts lists the accounts whose usage can be queried.
func (manager *Manager) Accounts(ctx context.Context) ([]model.ChatGPTAccount, error) {
	return manager.store.ChatGPTAccounts(ctx)
}

func (manager *Manager) Account(ctx context.Context, id string) (model.ChatGPTAccount, error) {
	accounts, err := manager.store.ChatGPTAccounts(ctx)
	if err != nil {
		return model.ChatGPTAccount{}, err
	}
	for _, account := range accounts {
		if account.ID == id {
			return account, nil
		}
	}
	return model.ChatGPTAccount{}, errors.New("ChatGPT 账号不存在")
}

// Rename changes the name shown for an account.
func (manager *Manager) Rename(ctx context.Context, id, name string) error {
	name, err := manager.availableName(ctx, name, id)
	if err != nil {
		return err
	}
	return manager.store.RenameChatGPTAccount(ctx, id, name, manager.now())
}

func (manager *Manager) Delete(ctx context.Context, id string) error {
	return manager.store.DeleteChatGPTAccount(ctx, id)
}

// Authorize starts the login for a new account and returns its state.
func (manager *Manager) Authorize(ctx context.Context, name string) (string, error) {
	name, err := manager.availableName(ctx, name, "")
	if err != nil {
		return "", err
	}
	return manager.startAuthorization(name, ""), nil
}

// Reauthorize starts a new login for an existing account.
func (manager *Manager) Reauthorize(ctx context.Context, id string) (string, error) {
	account, err := manager.Account(ctx, id)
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
func (manager *Manager) Complete(ctx context.Context, state, callback string) (model.ChatGPTAccount, error) {
	manager.mutex.Lock()
	authorization, exists := manager.lookupPending(state)
	if !exists {
		manager.mutex.Unlock()
		return model.ChatGPTAccount{}, errors.New("这次授权已完成或已过期，请重新开始")
	}
	code, err := parseCallback(callback, state)
	if err == nil {
		// code 只能使用一次，无论换取是否成功都要重新开始。
		delete(manager.pending, state)
	}
	manager.mutex.Unlock()
	if err != nil {
		return model.ChatGPTAccount{}, err
	}

	// 浏览器断开后仍要保存已经换到的凭证。
	ctx = context.WithoutCancel(ctx)
	exchangeContext, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	identity, tokens, err := manager.client.exchange(exchangeContext, code, authorization.verifier)
	if err != nil {
		return model.ChatGPTAccount{}, err
	}

	accounts, err := manager.store.ChatGPTAccounts(ctx)
	if err != nil {
		return model.ChatGPTAccount{}, err
	}
	account := model.ChatGPTAccount{ID: authorization.AccountID, Name: authorization.Name, Identity: identity}
	for _, existing := range accounts {
		same, target := existing.Identity.SameLogin(identity), existing.ID == account.ID
		switch {
		case same && !target:
			return account, fmt.Errorf("这个 ChatGPT 登录已经添加为 %q", existing.Name)
		case target && !same:
			return account, fmt.Errorf("登录的账号 %s 与 %q 原来的账号 %s 不一致，没有保存", identity.Email, existing.Name, existing.Identity.Email)
		}
	}
	if account.ID != "" {
		return account, manager.store.SaveChatGPTTokens(ctx, account.ID, identity, tokens, manager.now())
	}
	account.ID, err = manager.store.AddChatGPTAccount(ctx, account.Name, identity, tokens, manager.now())
	return account, err
}

// GetCodingPlanUsage reads the quota of one account, refreshing its tokens when
// they are about to expire or are rejected.
func (manager *Manager) GetCodingPlanUsage(ctx context.Context, id string) (model.Usage, error) {
	account, tokens, err := manager.credentials(ctx, id, "")
	if err != nil {
		return model.Usage{}, err
	}
	usage, err := manager.client.Usage(ctx, tokens.AccessToken, account.Identity.AccountID)
	if errors.Is(err, errUnauthorized) {
		if account, tokens, err = manager.credentials(ctx, id, tokens.AccessToken); err != nil {
			return model.Usage{}, err
		}
		usage, err = manager.client.Usage(ctx, tokens.AccessToken, account.Identity.AccountID)
	}
	if err != nil {
		return model.Usage{}, err
	}
	if usage.Status != "" && usage.Status != account.Identity.PlanType {
		if err := manager.store.SaveChatGPTPlan(ctx, id, usage.Status); err != nil {
			manager.logger.Warn("更新 ChatGPT 套餐失败", "account", account.Name, "error", err)
		}
	}
	return usage, nil
}

// credentials returns usable tokens. rejected is an access token that the
// server refused although it has not expired.
func (manager *Manager) credentials(ctx context.Context, id, rejected string) (model.ChatGPTAccount, model.ChatGPTTokens, error) {
	leased := false
	for {
		// 拿到租约后必须重新读取：等待期间其他进程可能已经刷新过。
		account, tokens, err := manager.store.ChatGPTCredentials(ctx, id)
		if err == nil && account.ReauthReason != "" {
			err = reauthRequired(account.ReauthReason)
		}
		usable := tokens.AccessToken != rejected && tokens.ExpiresAt.After(manager.now().Add(refreshAhead))
		if err == nil && !usable && leased {
			tokens, err = manager.refresh(ctx, account, tokens.RefreshToken)
			usable = true
		}
		if err != nil || usable {
			if leased {
				manager.release(ctx, account)
			}
			return account, tokens, err
		}

		now := manager.now()
		if leased, err = manager.store.AcquireChatGPTRefresh(ctx, id, now, now.Add(refreshLease)); err != nil {
			return account, model.ChatGPTTokens{}, err
		}
		if !leased {
			select {
			case <-ctx.Done():
				return account, model.ChatGPTTokens{}, ctx.Err()
			case <-time.After(refreshLeaseGap):
			}
		}
	}
}

// refresh must run while holding the lease. Once the request is sent the old
// refresh token may be void, so neither step is abandoned when ctx ends.
func (manager *Manager) refresh(ctx context.Context, account model.ChatGPTAccount, refreshToken string) (model.ChatGPTTokens, error) {
	ctx = context.WithoutCancel(ctx)
	refreshContext, cancelRefresh := context.WithTimeout(ctx, refreshTimeout)
	defer cancelRefresh()
	identity, tokens, err := manager.client.refresh(refreshContext, refreshToken)

	saveContext, cancelSave := context.WithTimeout(ctx, saveTimeout)
	defer cancelSave()
	var permanent *reauthError
	if errors.As(err, &permanent) {
		if markErr := manager.store.MarkChatGPTReauth(saveContext, account.ID, permanent.reason, manager.now()); markErr != nil {
			manager.logger.Error("记录 ChatGPT 授权失效失败", "account", account.Name, "error", markErr)
		}
		return model.ChatGPTTokens{}, reauthRequired(permanent.reason)
	}
	if err != nil {
		return model.ChatGPTTokens{}, fmt.Errorf("刷新 ChatGPT 凭证失败: %w", err)
	}
	if !identity.SameLogin(account.Identity) {
		identity = account.Identity
	}
	if err := manager.store.SaveChatGPTTokens(saveContext, account.ID, identity, tokens, manager.now()); err != nil {
		return model.ChatGPTTokens{}, fmt.Errorf("保存刷新后的 ChatGPT 凭证失败: %w", err)
	}
	manager.logger.Info("ChatGPT 凭证已刷新", "account", account.Name, "expires_at", tokens.ExpiresAt)
	return tokens, nil
}

func (manager *Manager) release(ctx context.Context, account model.ChatGPTAccount) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := manager.store.ReleaseChatGPTRefresh(ctx, account.ID); err != nil {
		manager.logger.Warn("释放 ChatGPT 刷新租约失败", "account", account.Name, "error", err)
	}
}

func reauthRequired(reason string) error {
	return fmt.Errorf("ChatGPT 授权已失效，需要重新授权：%s", reason)
}

// availableName cleans a name and checks that no other account uses it. id is
// the account that will get the name, or empty for a new one.
func (manager *Manager) availableName(ctx context.Context, name, id string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("账号名称需要 1 到 %d 个字符，且不能包含换行等控制字符", maxNameLength)
	}
	accounts, err := manager.store.ChatGPTAccounts(ctx)
	if err != nil {
		return "", err
	}
	_, taken := manager.reserved[name]
	for _, account := range accounts {
		taken = taken || account.Name == name && account.ID != id
	}
	if taken {
		return "", fmt.Errorf("账号名称 %q 已被使用", name)
	}
	return name, nil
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
