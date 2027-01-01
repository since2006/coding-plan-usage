package accounts

import (
	"context"
	"crypto/subtle"
	"net/http"
	"net/url"

	"coding-plan-usage/internal/model"
)

const (
	ChatGPTPath = "/accounts/chatgpt"

	maxChatGPTFormSize = 64 << 10
)

const chatGPTTemplates = `{{define "chatgpt-head"}}<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>ChatGPT 账号</title>
  <style>
{{template "style"}}  </style>
</head>
{{end}}

{{define "chatgpt-list"}}{{template "chatgpt-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts">返回账号列表</a><a href="/usage">用量汇总</a></nav>
    <h1>ChatGPT 账号</h1>
    <div class="muted">授权后会定时查询 Codex 的 5 小时和每周额度，凭证加密保存并自动刷新。</div>
    {{- if .Accounts}}
    <table class="spaced">
      <thead><tr><th>账号</th><th>登录邮箱</th><th>套餐</th><th>状态</th><th>操作</th></tr></thead>
      <tbody>
      {{- range .Accounts}}
        <tr>
          <td>{{.Name}}</td>
          <td data-label="登录邮箱" class="wrap">{{or .Identity.Email "—"}}</td>
          <td data-label="套餐">{{or .Identity.PlanType "—"}}</td>
          {{- if .ReauthReason}}
          <td data-label="状态" class="wrap"><span><span class="warn">需要重新授权</span><br><span class="muted">{{.ReauthReason}}</span></span></td>
          {{- else}}
          <td data-label="状态">正常</td>
          {{- end}}
          <td data-label="操作"><span class="actions">
            <form method="post" action="/accounts/chatgpt">
              <input type="hidden" name="token" value="{{$.Token}}">
              <input type="hidden" name="name" value="{{.Name}}">
              <button type="submit" name="action" value="reauthorize" class="secondary">重新授权</button>
            </form>
            <a href="/accounts/chatgpt?delete={{.Name}}">删除</a>
          </span></td>
        </tr>
      {{- end}}
      </tbody>
    </table>
    {{- else}}
    <p class="notice">还没有 ChatGPT 账号，填写名称后开始授权。</p>
    {{- end}}
    <h2>添加账号</h2>
    <form method="post" action="/accounts/chatgpt" class="stack">
      <input type="hidden" name="token" value="{{.Token}}">
      <label for="name">账号名称，会显示在用量汇总和通知里，添加后不能修改</label>
      <input type="text" id="name" name="name" required maxlength="60" autocomplete="off">
      <button type="submit" name="action" value="authorize">生成授权链接</button>
    </form>
  </main>
</body>
</html>
{{end}}

{{define "chatgpt-authorize"}}{{template "chatgpt-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/chatgpt">取消</a></nav>
    <h1>{{if .Reauthorize}}重新授权{{else}}授权{{end}} {{.Name}}</h1>
    <div class="muted">30 分钟内有效，只能使用一次。</div>
    {{- if .Problem}}
    <p class="notice warn" role="alert">{{.Problem}}</p>
    {{- end}}
    <ol>
      <li><a href="{{.URL}}" target="_blank" rel="noreferrer">打开 ChatGPT 授权页面</a>，登录要监控的账号并同意授权。浏览器已经登录了别的账号时，请复制链接到无痕窗口打开。</li>
      <li>授权后浏览器会跳到 <code>http://localhost:1455/</code> 开头的地址并提示无法访问，这是正常的。</li>
      <li>复制地址栏里的整条地址，粘贴到下面提交。</li>
    </ol>
    <form method="post" action="/accounts/chatgpt" class="stack">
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

{{define "chatgpt-done"}}{{template "chatgpt-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/chatgpt">返回 ChatGPT 账号</a></nav>
    <h1>{{.Name}} 授权成功</h1>
    {{- if .Problem}}
    <p class="notice warn">凭证已保存，但第一次查询用量失败：{{.Problem}}</p>
    {{- else}}
    <p>已经查到用量，下次轮询开始会出现在汇总和通知里。</p>
    <dl>
      {{- range .Periods}}
      <div><dt>{{.Label}}</dt><dd>{{.Percent}}</dd></div>
      {{- end}}
    </dl>
    {{- end}}
  </main>
</body>
</html>
{{end}}

{{define "chatgpt-delete"}}{{template "chatgpt-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/chatgpt">取消</a></nav>
    <h1>删除 {{.Name}}</h1>
    <p>删除后不再查询这个账号，保存的凭证会一并删除，已记录的历史用量会保留。</p>
    <form method="post" action="/accounts/chatgpt">
      <input type="hidden" name="token" value="{{.Token}}">
      <input type="hidden" name="name" value="{{.Name}}">
      <button type="submit" name="action" value="delete">确认删除</button>
    </form>
  </main>
</body>
</html>
{{end}}

{{define "chatgpt-error"}}{{template "chatgpt-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts/chatgpt">返回 ChatGPT 账号</a></nav>
    <h1>操作没有完成</h1>
    <p>{{.}}</p>
  </main>
</body>
</html>
{{end}}`

// ChatGPTManager authorizes ChatGPT logins. Its errors never contain
// credentials, so the page may show them.
type ChatGPTManager interface {
	Accounts(ctx context.Context) ([]model.ChatGPTAccount, error)
	Authorize(ctx context.Context, name string, reauthorize bool) (state string, err error)
	Pending(state string) (model.ChatGPTAuthorization, bool)
	Complete(ctx context.Context, state, callback string) (name string, err error)
	Delete(ctx context.Context, name string) error
	GetCodingPlanUsage(ctx context.Context, name string) (model.Usage, error)
}

type chatGPTListPage struct {
	Token    string
	Accounts []model.ChatGPTAccount
}

type chatGPTAuthorizePage struct {
	model.ChatGPTAuthorization
	Token   string
	Problem string
}

type chatGPTDonePage struct {
	Name    string
	Problem string
	Periods []chatGPTPeriod
}

type chatGPTPeriod struct{ Label, Percent string }

type chatGPTDeletePage struct{ Name, Token string }

func (handler *Handler) serveChatGPT(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		handler.showChatGPT(writer, request)
	case http.MethodPost:
		handler.changeChatGPT(writer, request)
	default:
		writer.Header().Set("Allow", "GET, POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (handler *Handler) showChatGPT(writer http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	if state := query.Get("state"); state != "" {
		authorization, exists := handler.chatGPT.Pending(state)
		if !exists {
			handler.render(writer, http.StatusNotFound, "chatgpt-error", "这次授权已完成或已过期，请重新开始。")
			return
		}
		handler.render(writer, http.StatusOK, "chatgpt-authorize", chatGPTAuthorizePage{ChatGPTAuthorization: authorization, Token: handler.formToken})
		return
	}
	if name := query.Get("delete"); name != "" {
		handler.render(writer, http.StatusOK, "chatgpt-delete", chatGPTDeletePage{Name: name, Token: handler.formToken})
		return
	}
	accounts, err := handler.chatGPT.Accounts(request.Context())
	if err != nil {
		handler.failChatGPT(writer, "读取账号", "", err)
		return
	}
	handler.render(writer, http.StatusOK, "chatgpt-list", chatGPTListPage{Token: handler.formToken, Accounts: accounts})
}

func (handler *Handler) changeChatGPT(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxChatGPTFormSize)
	if err := request.ParseForm(); err != nil {
		handler.render(writer, http.StatusBadRequest, "chatgpt-error", "表单无效，请返回重试。")
		return
	}
	form := request.PostForm
	// Basic Auth 会被浏览器自动带上，靠这个令牌拦截其他网站伪造的提交。
	if subtle.ConstantTimeCompare([]byte(form.Get("token")), []byte(handler.formToken)) != 1 {
		handler.render(writer, http.StatusForbidden, "chatgpt-error", "页面已过期，请返回后刷新再试。")
		return
	}

	name := form.Get("name")
	switch action := form.Get("action"); action {
	case "authorize", "reauthorize":
		state, err := handler.chatGPT.Authorize(request.Context(), name, action == "reauthorize")
		if err != nil {
			handler.failChatGPT(writer, "开始授权", name, err)
			return
		}
		http.Redirect(writer, request, ChatGPTPath+"?state="+url.QueryEscape(state), http.StatusSeeOther)
	case "complete":
		handler.completeChatGPT(writer, request, form.Get("state"), form.Get("callback"))
	case "delete":
		if err := handler.chatGPT.Delete(request.Context(), name); err != nil {
			handler.failChatGPT(writer, "删除账号", name, err)
			return
		}
		handler.logger.Info("ChatGPT 账号已删除", "account", name)
		http.Redirect(writer, request, ChatGPTPath, http.StatusSeeOther)
	default:
		handler.render(writer, http.StatusBadRequest, "chatgpt-error", "不支持的操作。")
	}
}

func (handler *Handler) completeChatGPT(writer http.ResponseWriter, request *http.Request, state, callback string) {
	name, err := handler.chatGPT.Complete(request.Context(), state, callback)
	if err != nil {
		// 只是地址粘贴错了，留在原页面重新粘贴即可。
		if authorization, pending := handler.chatGPT.Pending(state); pending {
			handler.render(writer, http.StatusBadRequest, "chatgpt-authorize", chatGPTAuthorizePage{ChatGPTAuthorization: authorization, Token: handler.formToken, Problem: err.Error()})
			return
		}
		handler.failChatGPT(writer, "完成授权", name, err)
		return
	}
	handler.logger.Info("ChatGPT 账号已授权", "account", name)

	page := chatGPTDonePage{Name: name}
	usage, err := handler.chatGPT.GetCodingPlanUsage(request.Context(), name)
	if err != nil {
		handler.logger.Warn("授权后查询 ChatGPT 用量失败", "account", name, "error", err)
		page.Problem = err.Error()
	}
	for _, period := range usage.Periods {
		page.Periods = append(page.Periods, chatGPTPeriod{Label: model.LevelLabel(period.Level), Percent: model.FormatPercent(period.Percent)})
	}
	handler.render(writer, http.StatusOK, "chatgpt-done", page)
}

func (handler *Handler) failChatGPT(writer http.ResponseWriter, operation, name string, err error) {
	handler.logger.Warn("ChatGPT 账号操作失败", "operation", operation, "account", name, "error", err)
	handler.render(writer, http.StatusBadRequest, "chatgpt-error", operation+"失败："+err.Error())
}
