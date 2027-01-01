package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ProviderVolcengine = "volcengine"
	ProviderZhipu      = "zhipu"
	ProviderChatGPT    = "chatgpt"
)

var providerLabels = map[string]string{
	ProviderVolcengine: "火山",
	ProviderZhipu:      "智谱",
	ProviderChatGPT:    "ChatGPT",
}

// ProviderLabel is the name of a provider shown to people, or empty when the
// provider is not supported.
func ProviderLabel(provider string) string { return providerLabels[provider] }

// Account is one monitored account. Its ID never changes, its name can.
type Account struct {
	ID       string
	Provider string
	Name     string
	Credentials
	// PlatformID 是火山或智谱的账号 ID，保存账号或打开“到期与开票”页面时查到。
	PlatformID string
	// ReauthReason is set once the ChatGPT tokens can no longer be refreshed.
	ReauthReason string
}

// Credentials are stored encrypted. Each provider uses only its own fields.
type Credentials struct {
	AccessKeyID     string       `json:"access_key_id,omitempty"`
	SecretAccessKey string       `json:"secret_access_key,omitempty"`
	APIKey          string       `json:"api_key,omitempty"`
	ChatGPT         ChatGPTLogin `json:"chatgpt,omitzero"`
}

// ParsePlatformID reads an account ID that is only shown to people, so numbers
// and strings are both fine and a missing one is empty.
func ParsePlatformID(raw json.RawMessage) string {
	if id := strings.Trim(string(raw), `"`); id != "null" {
		return id
	}
	return ""
}

// Validate checks that the account has the credentials its provider needs.
func (account Account) Validate() error {
	switch account.Provider {
	case ProviderVolcengine:
		if account.AccessKeyID == "" || account.SecretAccessKey == "" {
			return errors.New("火山账号需要同时填写 Access Key ID 和 Secret Access Key")
		}
	case ProviderZhipu:
		if account.APIKey == "" {
			return errors.New("智谱账号需要填写 API Key")
		}
	case ProviderChatGPT:
		if account.ChatGPT.AccessToken == "" || account.ChatGPT.RefreshToken == "" {
			return errors.New("ChatGPT 账号需要先完成授权")
		}
	default:
		return fmt.Errorf("不支持的账号平台 %q", account.Provider)
	}
	return nil
}

// ChatGPTLogin is one user in one ChatGPT workspace with its OAuth tokens. The
// refresh token can be used only once: every refresh returns its replacement.
type ChatGPTLogin struct {
	AccountID    string    `json:"account_id"`
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// Same reports whether both logins are the same user in the same workspace.
func (login ChatGPTLogin) Same(other ChatGPTLogin) bool {
	return login.AccountID == other.AccountID && login.UserID == other.UserID
}

// ChatGPTAuthorization is a login that was started but not completed yet.
type ChatGPTAuthorization struct {
	State string
	Name  string
	URL   string
	// AccountID is the account to authorize again, or empty for a new one.
	AccountID string
}
