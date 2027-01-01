package accounts

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	ManagePath = "/accounts/manage"

	maxManageFormSize = 64 << 10

	// checkTimeout 加上授权换取凭证的时间，要小于 HTTP 服务的写超时。
	checkTimeout = 15 * time.Second
)

const manageTemplates = `{{define "manage-head"}}<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>管理账号</title>
  <style>
{{template "style"}}  </style>
</head>
{{end}}

{{define "manage-list"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts">到期与开票</a><a href="/usage">用量汇总</a></nav>
    <h1>管理账号</h1>
    <div class="muted">修改后立即生效，下次查询就会使用。</div>
    <p class="actions">添加账号：<a href="/accounts/manage?add=volcengine">火山</a><a href="/accounts/manage?add=zhipu">智谱</a><a href="/accounts/manage?add=chatgpt">ChatGPT</a></p>
    {{- if .Accounts}}
    <table>
      <thead><tr><th>账号</th><th>平台</th><th>状态</th><th>操作</th></tr></thead>
      <tbody>
      {{- range .Accounts}}
        <tr>
          <td>{{.Name}}</td>
          <td data-label="平台" class="wrap"><span>{{provider .Provider}}{{with .ChatGPT.Email}}<br><span class="muted">{{.}}</span>{{end}}{{with .PlatformID}}<br><span class="muted">账号 ID {{.}}</span>{{end}}</span></td>
          {{- if .ReauthReason}}
          <td data-label="状态" class="wrap"><span><span class="warn">需要重新授权</span><br><span class="muted">{{.ReauthReason}}</span></span></td>
          {{- else}}
          <td data-label="状态">已配置</td>
          {{- end}}
          <td data-label="操作"><span class="actions">
            <a href="/accounts/manage?edit={{.ID}}">编辑</a>
            <a href="/accounts/manage?delete={{.ID}}">删除</a>
            {{- if eq .Provider "chatgpt"}}
            <form method="post" action="/accounts/manage">
              <input type="hidden" name="token" value="{{$.Token}}">
              <input type="hidden" name="id" value="{{.ID}}">
              <button type="submit" name="action" value="reauthorize" class="secondary">重新授权</button>
            </form>
            {{- end}}
          </span></td>
        </tr>
      {{- end}}
      </tbody>
    </table>
    {{- else}}
    <p class="notice">还没有账号。</p>
    {{- end}}
  </main>
</body>
</html>
{{end}}

{{define "manage-form"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/manage">取消</a></nav>
    <h1>{{if .ID}}编辑账号{{else}}添加账号{{end}}</h1>
    <div class="muted">平台：{{provider .Provider}}</div>
    {{- if .Problem}}
    <p class="notice warn" role="alert">{{.Problem}}</p>
    {{- end}}
    <form method="post" action="/accounts/manage" class="stack spaced">
      <input type="hidden" name="token" value="{{.Token}}">
      <input type="hidden" name="id" value="{{.ID}}">
      <input type="hidden" name="provider" value="{{.Provider}}">
      <label for="name">账号名称，会显示在用量汇总和通知里</label>
      <input type="text" id="name" name="name" value="{{.Name}}" required maxlength="60" autocomplete="off">
      {{- if eq .Provider "volcengine"}}
      <label for="access_key_id">Access Key ID{{if .ID}}，留空表示不修改{{end}}</label>
      <input type="text" id="access_key_id" name="access_key_id"{{if not .ID}} required{{end}} autocomplete="off" spellcheck="false">
      <label for="secret_access_key">Secret Access Key{{if .ID}}，留空表示不修改{{end}}</label>
      <input type="password" id="secret_access_key" name="secret_access_key"{{if not .ID}} required{{end}} autocomplete="new-password">
      {{- else if eq .Provider "zhipu"}}
      <label for="api_key">Coding Plan API Key{{if .ID}}，留空表示不修改{{end}}</label>
      <input type="password" id="api_key" name="api_key"{{if not .ID}} required{{end}} autocomplete="new-password">
      {{- end}}
      {{- if .ID}}
      <button type="submit" name="action" value="edit">保存</button>
      {{- else if eq .Provider "chatgpt"}}
      <button type="submit" name="action" value="authorize">生成授权链接</button>
      {{- else}}
      <button type="submit" name="action" value="add">添加</button>
      {{- end}}
    </form>
  </main>
</body>
</html>
{{end}}

{{define "manage-authorize"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/manage">取消</a></nav>
    <h1>{{if .AccountID}}重新授权{{else}}授权{{end}} {{.Name}}</h1>
    <div class="muted">30 分钟内有效，只能使用一次。</div>
    {{- if .Problem}}
    <p class="notice warn" role="alert">{{.Problem}}</p>
    {{- end}}
    <ol>
      <li><a href="{{.URL}}" target="_blank" rel="noreferrer">打开 ChatGPT 授权页面</a>，登录要监控的账号并同意授权。浏览器已经登录了别的账号时，请复制链接到无痕窗口打开。</li>
      <li>授权后浏览器会跳到 <code>http://localhost:1455/</code> 开头的地址并提示无法访问，这是正常的。</li>
      <li>复制地址栏里的整条地址，粘贴到下面提交。</li>
    </ol>
    <form method="post" action="/accounts/manage" class="stack">
      <input type="hidden" name="token" value="{{.Token}}">
      <input type="hidden" name="state" value="{{.State}}">
      <label for="callback">回调地址</label>
      <textarea id="callback" name="callback" rows="4" required autocomplete="off" spellcheck="false" placeholder="http://localhost:1455/auth/callback?code=..."></textarea>
      <button type="submit" name="action" value="complete">完成授权</button>
    </form>
  </main>
</body>
</html>
{{end}}

{{define "manage-saved"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/manage">返回管理账号</a></nav>
    <h1>{{.Account}} 已保存</h1>
    {{- with .PlatformID}}
    <div class="muted">账号 ID {{.}}</div>
    {{- end}}
    {{- if .Error}}
    <p class="notice warn">账号已保存，但查询用量失败：{{.Error}}</p>
    {{- else}}
    <p>已经查到用量，下次轮询开始会出现在汇总和通知里。</p>
    <dl>
      {{- range .Periods}}
      <div><dt>{{level .Level}}</dt><dd>{{percent .Percent}}</dd></div>
      {{- end}}
    </dl>
    {{- end}}
  </main>
</body>
</html>
{{end}}

{{define "manage-delete"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/manage">取消</a></nav>
    <h1>删除 {{.Name}}</h1>
    <p>删除后不再查询这个账号，保存的凭证会一并删除。以后重新添加会当成新账号，历史用量重新开始记录。</p>
    <form method="post" action="/accounts/manage">
      <input type="hidden" name="token" value="{{.Token}}">
      <input type="hidden" name="id" value="{{.ID}}">
      <button type="submit" name="action" value="delete">确认删除</button>
    </form>
  </main>
</body>
</html>
{{end}}

{{define "manage-error"}}{{template "manage-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/manage">返回管理账号</a></nav>
    <h1>操作没有完成</h1>
    <p>{{.}}</p>
  </main>
</body>
</html>
{{end}}`

// Store keeps the accounts. Its errors never contain credentials, so the page
// may show them.
type Store interface {
	Accounts(ctx context.Context) ([]model.Account, error)
	Account(ctx context.Context, id string) (model.Account, error)
	AddAccount(ctx context.Context, account model.Account) (model.Account, error)
	RenameAccount(ctx context.Context, id, name string) error
	SaveCredentials(ctx context.Context, id string, credentials model.Credentials) error
	SavePlatformID(ctx context.Context, id, platformID string) error
	DeleteAccount(ctx context.Context, id string) error
}

// Authorizer logs in to ChatGPT. Its errors never contain credentials either.
type Authorizer interface {
	Authorize(ctx context.Context, name string) (state string, err error)
	Reauthorize(ctx context.Context, id string) (state string, err error)
	Pending(state string) (model.ChatGPTAuthorization, bool)
	Complete(ctx context.Context, state, callback string) (model.Account, error)
}

type manageListPage struct {
	Token    string
	Accounts []model.Account
}

type manageFormPage struct{ Token, ID, Provider, Name, Problem string }

type manageAuthorizePage struct {
	model.ChatGPTAuthorization
	Token   string
	Problem string
}

func (handler *Handler) serveManage(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		handler.showManage(writer, request)
	case http.MethodPost:
		handler.changeAccount(writer, request)
	default:
		writer.Header().Set("Allow", "GET, POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (handler *Handler) showManage(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	switch {
	case query.Has("state"):
		authorization, exists := handler.chatGPT.Pending(query.Get("state"))
		if !exists {
			handler.failManage(writer, errors.New("这次授权已完成或已过期，请重新开始"))
			return
		}
		handler.render(writer, http.StatusOK, "manage-authorize", manageAuthorizePage{ChatGPTAuthorization: authorization, Token: handler.formToken})
	case query.Has("add"):
		handler.showForm(writer, "manage-form", model.Account{Provider: query.Get("add")}, nil)
	case query.Has("edit"), query.Has("delete"):
		page, id := "manage-form", query.Get("edit")
		if query.Has("delete") {
			page, id = "manage-delete", query.Get("delete")
		}
		account, err := handler.store.Account(request.Context(), id)
		if err != nil {
			handler.failManage(writer, err)
			return
		}
		handler.showForm(writer, page, account, nil)
	default:
		accounts, err := handler.store.Accounts(request.Context())
		if err != nil {
			handler.failManage(writer, err)
			return
		}
		handler.render(writer, http.StatusOK, "manage-list", manageListPage{Token: handler.formToken, Accounts: accounts})
	}
}

// showForm never fills in the credentials: the page cannot be used to read them.
func (handler *Handler) showForm(writer http.ResponseWriter, page string, account model.Account, problem error) {
	data, status := manageFormPage{Token: handler.formToken, ID: account.ID, Provider: account.Provider, Name: account.Name}, http.StatusOK
	if problem != nil {
		data.Problem, status = problem.Error(), http.StatusBadRequest
	}
	handler.render(writer, status, page, data)
}

func (handler *Handler) changeAccount(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxManageFormSize)
	if err := request.ParseForm(); err != nil {
		handler.failManage(writer, errors.New("表单无效，请返回重试"))
		return
	}
	form := request.PostForm
	// Basic Auth 会被浏览器自动带上，靠这个令牌拦截其他网站伪造的提交。
	if subtle.ConstantTimeCompare([]byte(form.Get("token")), []byte(handler.formToken)) != 1 {
		handler.render(writer, http.StatusForbidden, "manage-error", "页面已过期，请返回后刷新再试")
		return
	}

	ctx := request.Context()
	account := model.Account{ID: form.Get("id"), Provider: form.Get("provider"), Name: form.Get("name"), Credentials: model.Credentials{
		AccessKeyID:     strings.TrimSpace(form.Get("access_key_id")),
		SecretAccessKey: strings.TrimSpace(form.Get("secret_access_key")),
		APIKey:          strings.TrimSpace(form.Get("api_key")),
	}}
	switch form.Get("action") {
	case "add":
		added, err := handler.store.AddAccount(ctx, account)
		if err != nil {
			handler.showForm(writer, "manage-form", account, err)
			return
		}
		handler.showSaved(writer, request, added)
	case "edit":
		handler.editAccount(writer, request, account)
	case "delete":
		if err := handler.store.DeleteAccount(ctx, account.ID); err != nil {
			handler.failManage(writer, err)
			return
		}
		handler.logger.Info("账号已删除", "id", account.ID)
		http.Redirect(writer, request, ManagePath, http.StatusSeeOther)
	case "authorize":
		state, err := handler.chatGPT.Authorize(ctx, account.Name)
		if err != nil {
			handler.showForm(writer, "manage-form", account, err)
			return
		}
		http.Redirect(writer, request, ManagePath+"?state="+url.QueryEscape(state), http.StatusSeeOther)
	case "reauthorize":
		state, err := handler.chatGPT.Reauthorize(ctx, account.ID)
		if err != nil {
			handler.failManage(writer, err)
			return
		}
		http.Redirect(writer, request, ManagePath+"?state="+url.QueryEscape(state), http.StatusSeeOther)
	case "complete":
		handler.completeAuthorization(writer, request, form.Get("state"), form.Get("callback"))
	default:
		handler.failManage(writer, errors.New("不支持的操作"))
	}
}

// editAccount always renames, but replaces the credentials only when new ones
// were entered. ChatGPT credentials change only by authorizing again.
func (handler *Handler) editAccount(writer http.ResponseWriter, request *http.Request, edited model.Account) {
	ctx := request.Context()
	account, err := handler.store.Account(ctx, edited.ID)
	if err != nil {
		handler.failManage(writer, err)
		return
	}
	account.Name = edited.Name
	replace := account.Provider != model.ProviderChatGPT && edited.Credentials != model.Credentials{}
	if replace {
		account.Credentials = edited.Credentials
	}
	if err = account.Validate(); err == nil {
		err = handler.store.RenameAccount(ctx, account.ID, account.Name)
	}
	if err == nil && replace {
		err = handler.store.SaveCredentials(ctx, account.ID, account.Credentials)
	}
	switch {
	case err != nil:
		handler.showForm(writer, "manage-form", account, err)
	case replace:
		handler.showSaved(writer, request, account)
	default:
		handler.logger.Info("账号已改名", "id", account.ID, "account", account.Name)
		http.Redirect(writer, request, ManagePath, http.StatusSeeOther)
	}
}

func (handler *Handler) completeAuthorization(writer http.ResponseWriter, request *http.Request, state, callback string) {
	account, err := handler.chatGPT.Complete(request.Context(), state, callback)
	if err == nil {
		handler.showSaved(writer, request, account)
		return
	}
	// 只是地址粘贴错了，留在原页面重新粘贴即可。
	if authorization, pending := handler.chatGPT.Pending(state); pending {
		handler.render(writer, http.StatusBadRequest, "manage-authorize", manageAuthorizePage{ChatGPTAuthorization: authorization, Token: handler.formToken, Problem: err.Error()})
		return
	}
	handler.failManage(writer, err)
}

// showSaved queries the usage once, so that wrong credentials show up at once.
func (handler *Handler) showSaved(writer http.ResponseWriter, request *http.Request, account model.Account) {
	ctx, cancel := context.WithTimeout(request.Context(), checkTimeout)
	defer cancel()
	usage := handler.checkUsage(ctx, account)
	handler.savePlatformID(request.Context(), account.ID, account.Name, usage.PlatformID)
	handler.logger.Info("账号凭证已保存", "id", account.ID, "account", account.Name, "provider", account.Provider, "usage_error", usage.Error)
	handler.render(writer, http.StatusOK, "manage-saved", usage)
}

func (handler *Handler) failManage(writer http.ResponseWriter, err error) {
	handler.logger.Warn("账号操作失败", "error", err)
	handler.render(writer, http.StatusBadRequest, "manage-error", err.Error())
}
