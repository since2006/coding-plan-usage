package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"coding-plan-usage/internal/model"
)

const (
	InvoicePath = "/accounts/invoice"

	previewLifetime    = 10 * time.Minute
	submitTimeout      = 28 * time.Second
	maxInvoiceFormSize = 64 << 10

	agreementURL    = "https://res.volccdn.com/obj/volc-console-fe/vconsole-static/invoice.开具增值税发票申请书.f6483be1.pdf"
	volcConsoleURL  = "https://console.volcengine.com/finance/invoices"
	zhipuConsoleURL = "https://bigmodel.cn/finance-center/bill/invoice/list"
)

// selectionScript 由 CSP 按哈希放行，因此不能包含模板语法或注释。
const selectionScript = `
    (() => {
      const all = document.getElementById("select-all");
      const boxes = [...document.querySelectorAll('input[name="account"]')];
      const sync = () => {
        const count = boxes.filter((box) => box.checked).length;
        all.checked = count === boxes.length;
        all.indeterminate = count > 0 && count < boxes.length;
      };
      all.addEventListener("change", () => {
        boxes.forEach((box) => { box.checked = all.checked; });
        sync();
      });
      document.getElementById("invert").addEventListener("click", () => {
        boxes.forEach((box) => { box.checked = !box.checked; });
        sync();
      });
      boxes.forEach((box) => box.addEventListener("change", sync));
      window.addEventListener("pageshow", sync);
    })();
  `

var selectionScriptSource = func() string {
	sum := sha256.Sum256([]byte(selectionScript))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

const invoiceTemplates = `{{define "invoice-head"}}<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>一键开票</title>
  <style>
{{template "style"}}  </style>
</head>
{{end}}

{{define "invoice-preview"}}{{template "invoice-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts">返回账号列表</a><a href="/accounts/invoice">重新预览</a></nav>
    <article>
    <h1>确认开票信息</h1>
    <div class="muted">还没有提交。预览 10 分钟内有效，请核对抬头、税号、邮箱和金额。</div>
    <dl>
      <div><dt>可提交</dt><dd>{{.Ready}} 个账号</dd></div>
      <div><dt>合计金额</dt><dd>{{.Total}}</dd></div>
    </dl>
    <form method="post" action="/accounts/invoice">
      <input type="hidden" name="token" value="{{.Token}}">
      <table{{if .Ready}} class="selectable"{{end}}>
        <thead><tr><th>
          {{- if .Ready}}<span class="pick"><label class="pick"><input type="checkbox" id="select-all" checked> 全选</label><button type="button" id="invert" class="invert">反选</button></span>
          {{- else}}账号{{end}}</th><th>抬头与税号</th><th>接收邮箱</th><th>开票项目</th><th class="amount">金额</th></tr></thead>
        <tbody>
        {{- range .Rows}}
          <tr>
            {{- if .Ready}}
            <td><label class="pick"><input type="checkbox" name="account" value="{{.ID}}" checked> {{.Account}}</label></td>
            <td data-label="抬头与税号" class="wrap"><span>{{.Title}}<br><span class="muted">{{.TaxNo}}</span></span></td>
            <td data-label="接收邮箱" class="wrap">{{.Email}}</td>
            <td data-label="开票项目" class="wrap">{{.Project}}</td>
            <td data-label="金额" class="amount">{{.Amount}}</td>
            {{- else}}
            <td>{{.Account}}</td>
            <td data-label="不能提交" class="wrap{{if .Failed}} warn{{end}}" colspan="4">{{.Reason}}</td>
            {{- end}}
          </tr>
        {{- end}}
        </tbody>
      </table>
      {{- if .Ready}}
      <label class="consent"><input type="checkbox" name="agree" value="1" required><span>以上信息无误。对所选的火山账号，我已阅读并同意签署<a href="{{.AgreementURL}}" target="_blank" rel="noreferrer">《火山引擎开具增值税发票申请书》</a></span></label>
      <button type="submit">提交所选账号的开票申请</button>
      <p class="muted">提交后会产生真实发票，请只点击一次并等待结果页，最长约 30 秒。</p>
      {{- end}}
    </form>
    </article>
  </main>
  {{- if .Ready}}
  <script>` + selectionScript + `</script>
  {{- end}}
</body>
</html>
{{end}}

{{define "invoice-result"}}{{template "invoice-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts">返回账号列表</a></nav>
    <article>
    <h1>开票提交结果</h1>
    <dl>
      <div><dt>已提交</dt><dd>{{.Submitted}} 个</dd></div>
      <div><dt>未提交</dt><dd>{{.NotSubmitted}} 个</dd></div>
      <div><dt>结果未知</dt><dd{{if .Unknown}} class="warn"{{end}}>{{.Unknown}} 个</dd></div>
    </dl>
    {{- if .Unknown}}
    <p class="notice"><strong>结果未知的账号可能已经开票，请不要重复提交。</strong>先登录该账号，到<a href="{{.VolcConsoleURL}}" target="_blank" rel="noreferrer">火山费用中心</a>或<a href="{{.ZhipuConsoleURL}}" target="_blank" rel="noreferrer">智谱发票开具</a>页面查看开票记录。</p>
    {{- end}}
    <table>
      <thead><tr><th>账号</th><th class="amount">金额</th><th>结果</th><th>说明</th></tr></thead>
      <tbody>
      {{- range .Rows}}
        <tr>
          <td>{{.Account}}</td>
          <td data-label="金额" class="amount">{{.Amount}}</td>
          <td data-label="结果"{{if .Warn}} class="warn"{{end}}>{{.Outcome}}</td>
          <td data-label="说明" class="wrap">{{.Message}}</td>
        </tr>
      {{- end}}
      </tbody>
    </table>
    </article>
  </main>
</body>
</html>
{{end}}

{{define "invoice-error"}}{{template "invoice-head"}}<body>
  <main>
    <nav aria-label="页面操作"><a href="/accounts">返回账号列表</a></nav>
    <article>
    <h1>没有提交开票</h1>
    <p>{{.}}</p>
    <p><a href="/accounts/invoice">重新预览</a></p>
    </article>
  </main>
</body>
</html>
{{end}}`

// Invoicer previews and submits invoices. SubmitInvoices creates real invoices.
type Invoicer interface {
	PreviewInvoices(ctx context.Context) ([]model.InvoicePreview, error)
	// SubmitInvoices 的 confirmed 以账号 ID 为键；返回错误时没有提交任何申请。
	SubmitInvoices(ctx context.Context, confirmed map[string]model.InvoiceDraft, agreedAt time.Time) ([]model.InvoiceResult, error)
}

// invoicingState keeps the latest preview. Only that preview can be submitted,
// and only once. Accounts are identified by ID, because names can change.
type invoicingState struct {
	mutex     sync.Mutex
	token     string
	expiresAt time.Time
	drafts    map[string]model.InvoiceDraft
	// uncertain 记录提交结果未知的账号，进程存续期间不允许再次提交。
	uncertain map[string]struct{}
	// submitting 的账号正在提交，预览中不能再次选择。
	submitting bool
}

type invoicePreviewPage struct {
	Token        string
	Ready        int
	Total        string
	AgreementURL string
	Rows         []invoicePreviewRow
}

type invoicePreviewRow struct {
	ID, Account, Title, TaxNo, Email, Project, Amount string
	Reason                                            string
	Ready, Failed                                     bool
}

type invoiceResultPage struct {
	Submitted, NotSubmitted, Unknown int
	VolcConsoleURL, ZhipuConsoleURL  string
	Rows                             []invoiceResultRow
}

type invoiceResultRow struct {
	Account, Amount, Outcome, Message string
	Warn                              bool
}

func (handler *Handler) serveInvoice(writer http.ResponseWriter, request *http.Request) {
	switch request.Method {
	case http.MethodGet:
		handler.previewInvoices(writer, request)
	case http.MethodPost:
		handler.submitInvoices(writer, request)
	default:
		writer.Header().Set("Allow", "GET, POST")
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (handler *Handler) previewInvoices(writer http.ResponseWriter, request *http.Request) {
	state := &handler.invoicing
	state.mutex.Lock()
	submitting := state.submitting
	state.mutex.Unlock()
	if submitting {
		handler.render(writer, http.StatusConflict, "invoice-error", "另一批开票正在提交，请稍后再预览。")
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), queryTimeout)
	defer cancel()
	previews, err := handler.invoicer.PreviewInvoices(ctx)
	if err != nil {
		handler.logger.Error("开票预览失败", "error", err)
		handler.render(writer, http.StatusInternalServerError, "invoice-error", err.Error())
		return
	}

	state.mutex.Lock()
	defer state.mutex.Unlock()
	result := invoicePreviewPage{AgreementURL: agreementURL}
	drafts := make(map[string]model.InvoiceDraft)
	var totalCents int64
	for _, preview := range previews {
		row := invoicePreviewRow{ID: preview.ID, Account: preview.Account, Reason: preview.Blocked}
		_, uncertain := state.uncertain[preview.ID]
		switch {
		case uncertain:
			row.Reason, row.Failed = "上次提交结果未知，请先到控制台核对开票记录", true
		case preview.Error != "":
			handler.logger.Warn("开票预览失败", "account", preview.Account, "error", preview.Error)
			row.Reason, row.Failed = "查询失败", true
		case preview.Draft != nil:
			draft := *preview.Draft
			row.Ready = true
			row.Title, row.TaxNo, row.Email, row.Project = draft.Title, draft.TaxNo, draft.Email, draft.Project
			row.Amount = formatYuan(draft.AmountCents)
			drafts[preview.ID] = draft
			totalCents += draft.AmountCents
		}
		result.Rows = append(result.Rows, row)
	}
	result.Ready = len(drafts)
	result.Total = formatYuan(totalCents)

	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		handler.logger.Error("生成开票确认令牌失败", "error", err)
		http.Error(writer, "failed to prepare invoices", http.StatusInternalServerError)
		return
	}
	result.Token = hex.EncodeToString(random)
	state.token, state.drafts, state.expiresAt = result.Token, drafts, handler.now().Add(previewLifetime)
	writer.Header().Set("Content-Security-Policy", contentSecurityPolicy+"; script-src "+selectionScriptSource)
	handler.render(writer, http.StatusOK, "invoice-preview", result)
}

func (handler *Handler) submitInvoices(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxInvoiceFormSize)
	if err := request.ParseForm(); err != nil {
		handler.render(writer, http.StatusBadRequest, "invoice-error", "表单无效，请重新预览。")
		return
	}
	confirmed, status, problem := handler.claimPreview(request)
	if problem != "" {
		handler.render(writer, status, "invoice-error", problem)
		return
	}

	// 浏览器断开后仍要完成提交并记录结果，因此不随请求取消。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), submitTimeout)
	defer cancel()
	results, err := handler.invoicer.SubmitInvoices(ctx, confirmed, handler.now())

	state := &handler.invoicing
	state.mutex.Lock()
	state.submitting = false
	for _, result := range results {
		if result.Outcome == model.InvoiceUnknown {
			if state.uncertain == nil {
				state.uncertain = make(map[string]struct{})
			}
			state.uncertain[result.ID] = struct{}{}
		}
	}
	state.mutex.Unlock()
	if err != nil {
		handler.logger.Error("开票提交失败", "error", err)
		handler.render(writer, http.StatusInternalServerError, "invoice-error", err.Error())
		return
	}

	page := invoiceResultPage{VolcConsoleURL: volcConsoleURL, ZhipuConsoleURL: zhipuConsoleURL}
	for _, result := range results {
		amount := formatYuan(confirmed[result.ID].AmountCents)
		row := invoiceResultRow{Account: result.Account, Amount: amount, Message: result.Message}
		attributes := []any{"account", result.Account, "amount", amount, "outcome", result.Outcome, "application_no", result.ApplicationNo, "error", result.Message}
		switch result.Outcome {
		case model.InvoiceSubmitted:
			page.Submitted++
			row.Outcome = "已提交"
			if result.ApplicationNo != "" {
				row.Message = "申请编号 " + result.ApplicationNo
			}
			handler.logger.Info("开票申请已提交", attributes...)
		case model.InvoiceNotSubmitted:
			page.NotSubmitted++
			row.Outcome, row.Warn = "未提交", true
			handler.logger.Warn("开票申请未提交", attributes...)
		default:
			page.Unknown++
			row.Outcome, row.Warn = "结果未知", true
			handler.logger.Error("开票申请结果未知", attributes...)
		}
		page.Rows = append(page.Rows, row)
	}
	handler.render(writer, http.StatusOK, "invoice-result", page)
}

// claimPreview validates the form and consumes the preview, so that a double
// click, a page reload or a forged request cannot submit it again.
func (handler *Handler) claimPreview(request *http.Request) (map[string]model.InvoiceDraft, int, string) {
	state := &handler.invoicing
	state.mutex.Lock()
	defer state.mutex.Unlock()
	token := request.PostForm.Get("token")
	if state.token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(state.token)) != 1 || handler.now().After(state.expiresAt) {
		return nil, http.StatusConflict, "预览已失效或已经提交过。如果刚刚提交过，请先到控制台核对开票记录。"
	}
	if request.PostForm.Get("agree") != "1" {
		return nil, http.StatusBadRequest, "需要先确认开票信息并同意申请书。"
	}
	confirmed := make(map[string]model.InvoiceDraft)
	for _, id := range request.PostForm["account"] {
		draft, exists := state.drafts[id]
		if !exists {
			return nil, http.StatusBadRequest, "所选账号不在预览中，请重新预览。"
		}
		confirmed[id] = draft
	}
	if len(confirmed) == 0 {
		return nil, http.StatusBadRequest, "没有选择任何账号。"
	}
	state.token, state.drafts = "", nil
	state.submitting = true
	return confirmed, http.StatusOK, ""
}
