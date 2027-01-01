package chatgpt

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	authorizeURL = "https://auth.openai.com/oauth/authorize"
	// clientID 是 Codex CLI 的公开客户端标识，它只允许回调到本机的这个地址。
	clientID    = "app_EMoamEEZ73f0CkXaXp7hrann"
	redirectURI = "http://localhost:1455/auth/callback"
	scopes      = "openid profile email offline_access"

	// stateSuffix 是 ChatGPT 可能追加在 state 后面的引导标记，Codex 也会去掉它。
	stateSuffix = ".onboarding_entrypoint=life_sciences"

	// fallbackTokenLifetime 只在 access token 不含过期时间时使用。
	fallbackTokenLifetime = time.Hour
)

// reauthError means that the refresh token is unusable for good.
type reauthError struct{ reason string }

func (err *reauthError) Error() string { return err.reason }

func authorizationURL(state, verifier string) string {
	challenge := sha256.Sum256([]byte(verifier))
	return authorizeURL + "?" + url.Values{
		"response_type":              {"code"},
		"client_id":                  {clientID},
		"redirect_uri":               {redirectURI},
		"scope":                      {scopes},
		"state":                      {state},
		"code_challenge":             {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method":      {"S256"},
		"id_token_add_organizations": {"true"},
		"codex_cli_simplified_flow":  {"true"},
	}.Encode()
}

// parseCallback extracts the authorization code from the address that the
// browser was sent to after the login.
func parseCallback(callback, state string) (string, error) {
	callback = strings.TrimSpace(callback)
	parsed, err := url.Parse(callback)
	if err != nil || parsed.RawQuery == "" {
		return "", errors.New("这不是完整的回调地址，请复制浏览器地址栏里以 " + redirectURI + "?code= 开头的整条地址")
	}
	query := parsed.Query()
	if strings.TrimSuffix(query.Get("state"), stateSuffix) != state {
		return "", errors.New("回调地址不属于这次授权，请使用本页的授权链接重新登录")
	}
	if code := safeCode(query.Get("error")); code != "" {
		return "", fmt.Errorf("ChatGPT 没有完成授权（%s）", code)
	}
	code := query.Get("code")
	if code == "" {
		return "", errors.New("回调地址里没有 code 参数，请复制完整地址")
	}
	return code, nil
}

type tokenResponse struct {
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

func (client *Client) exchange(ctx context.Context, code, verifier string) (model.ChatGPTIdentity, model.ChatGPTTokens, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	response, err := client.requestTokens(ctx, "application/x-www-form-urlencoded", []byte(form.Encode()))
	if err != nil {
		return model.ChatGPTIdentity{}, model.ChatGPTTokens{}, fmt.Errorf("换取 ChatGPT 凭证失败: %w", err)
	}
	if response.AccessToken == "" || response.RefreshToken == "" {
		return model.ChatGPTIdentity{}, model.ChatGPTTokens{}, errors.New("ChatGPT 没有返回完整的凭证")
	}
	identity, err := parseIdentity(response.IDToken)
	return identity, client.newTokens(response), err
}

// refresh trades the refresh token for new tokens. The old refresh token is
// void afterwards, so the result must be stored. Identity fields are empty when
// the response does not repeat them.
func (client *Client) refresh(ctx context.Context, refreshToken string) (model.ChatGPTIdentity, model.ChatGPTTokens, error) {
	payload, err := json.Marshal(map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     clientID,
		"refresh_token": refreshToken,
	})
	if err != nil {
		return model.ChatGPTIdentity{}, model.ChatGPTTokens{}, err
	}
	response, err := client.requestTokens(ctx, "application/json", payload)
	if err != nil {
		return model.ChatGPTIdentity{}, model.ChatGPTTokens{}, err
	}
	if response.AccessToken == "" {
		return model.ChatGPTIdentity{}, model.ChatGPTTokens{}, errors.New("刷新 ChatGPT 凭证时没有返回 access token")
	}
	tokens := client.newTokens(response)
	if tokens.RefreshToken == "" {
		tokens.RefreshToken = refreshToken
	}
	identity, _ := parseIdentity(response.IDToken)
	return identity, tokens, nil
}

func (client *Client) requestTokens(ctx context.Context, contentType string, payload []byte) (tokenResponse, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.tokenURL, bytes.NewReader(payload))
	if err != nil {
		return tokenResponse{}, err
	}
	request.Header.Set("Content-Type", contentType)
	// 刷新和换取都只能成功一次，因此这里不重试。
	status, body, err := client.send(request)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("请求 OpenAI 登录接口: %w", err)
	}
	if status != http.StatusOK {
		return tokenResponse{}, tokenError(status, body)
	}
	var response tokenResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return tokenResponse{}, errors.New("OpenAI 登录接口返回了无法解析的内容")
	}
	return response, nil
}

// tokenError reports only the status and the error code, because the body is
// controlled by the server and could repeat credentials.
func tokenError(status int, body []byte) error {
	var response struct {
		Error json.RawMessage `json:"error"`
	}
	var detail struct {
		Code string `json:"code"`
	}
	code := ""
	if json.Unmarshal(body, &response) == nil && json.Unmarshal(response.Error, &code) != nil {
		_ = json.Unmarshal(response.Error, &detail)
		code = detail.Code
	}
	code = safeCode(code)
	message := fmt.Sprintf("OpenAI 登录接口返回 HTTP %d", status)
	if code != "" {
		message += "（" + code + "）"
	}
	switch code {
	case "invalid_grant", "refresh_token_expired", "refresh_token_reused", "refresh_token_invalidated":
		return &reauthError{reason: message}
	}
	if status == http.StatusUnauthorized {
		return &reauthError{reason: message}
	}
	if status == http.StatusForbidden {
		message += "，请检查服务器出口地区或 chatgpt.proxy_url"
	}
	return errors.New(message)
}

var codePattern = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)

func safeCode(code string) string {
	code = strings.ToLower(code)
	if code != "" && !codePattern.MatchString(code) {
		return "unknown_error"
	}
	return code
}

func (client *Client) newTokens(response tokenResponse) model.ChatGPTTokens {
	tokens := model.ChatGPTTokens{
		AccessToken:  response.AccessToken,
		RefreshToken: response.RefreshToken,
		ExpiresAt:    client.now().Add(fallbackTokenLifetime),
	}
	var claims struct {
		ExpiresAt int64 `json:"exp"`
	}
	if decodeClaims(response.AccessToken, &claims) == nil && claims.ExpiresAt > 0 {
		tokens.ExpiresAt = time.Unix(claims.ExpiresAt, 0)
	}
	return tokens
}

// parseIdentity reads the ID token without checking its signature: it always
// comes directly from OpenAI over TLS.
func parseIdentity(idToken string) (model.ChatGPTIdentity, error) {
	var claims struct {
		Subject string `json:"sub"`
		Email   string `json:"email"`
		Auth    struct {
			AccountID string `json:"chatgpt_account_id"`
			UserID    string `json:"chatgpt_user_id"`
			PlanType  string `json:"chatgpt_plan_type"`
		} `json:"https://api.openai.com/auth"`
	}
	if err := decodeClaims(idToken, &claims); err != nil {
		return model.ChatGPTIdentity{}, err
	}
	identity := model.ChatGPTIdentity{
		AccountID: claims.Auth.AccountID,
		UserID:    claims.Auth.UserID,
		Email:     claims.Email,
		PlanType:  claims.Auth.PlanType,
	}
	if identity.UserID == "" {
		identity.UserID = claims.Subject
	}
	if identity.AccountID == "" || identity.UserID == "" {
		return model.ChatGPTIdentity{}, errors.New("登录信息里没有 ChatGPT 账号标识")
	}
	return identity, nil
}

func decodeClaims(token string, claims any) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("OpenAI 返回的登录信息格式无效")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil || json.Unmarshal(payload, claims) != nil {
		return errors.New("OpenAI 返回的登录信息格式无效")
	}
	return nil
}
