package model

import "time"

// ChatGPTIdentity tells which ChatGPT login a set of tokens belongs to.
type ChatGPTIdentity struct {
	AccountID string
	UserID    string
	Email     string
	PlanType  string
}

// SameLogin reports whether both identities are the same user in the same
// workspace. Email and plan can change over time and are not compared.
func (identity ChatGPTIdentity) SameLogin(other ChatGPTIdentity) bool {
	return identity.AccountID == other.AccountID && identity.UserID == other.UserID
}

// ChatGPTTokens are the OAuth credentials of one login. The refresh token can
// be used only once: every refresh returns its replacement.
type ChatGPTTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
}

// ChatGPTAccount is an authorized login, identified by its immutable name.
type ChatGPTAccount struct {
	Name     string
	Identity ChatGPTIdentity
	// ReauthReason is set once the stored tokens can no longer be refreshed.
	ReauthReason string
}

// ChatGPTAuthorization is a login that was started but not completed yet.
type ChatGPTAuthorization struct {
	State string
	Name  string
	URL   string
	// Reauthorize is true when Name is an existing account.
	Reauthorize bool
}
