// Package accounts serves the page listing plan expiry and invoice balances.
package accounts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"coding-plan-usage/internal/model"
)

const Path = "/accounts"

const queryTimeout = 30 * time.Second

// 仓库是公开的，因此只写入密码的 SHA-256，不写明文。哈希未加盐，密码必须是足够长的
// 随机串；更换时用 printf '%s' '新密码' | shasum -a 256 重新生成。
const (
	authUsername     = "admin"
	authPasswordHash = "36b5d73cb81fda5adef1cb32152282b2a4fe58d07ebc689b6f102cd25dfe6661"
)

const pageTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>账号到期与开票</title>
  <style>
    :root {
      color-scheme: light dark;
      --background: #f5f7fb;
      --surface: #ffffff;
      --text: #172033;
      --muted: #667085;
      --border: #e3e8f0;
      --accent: #2563eb;
      --warn: #b45309;
      --quote: #eff6ff;
      --shadow: 0 12px 32px rgba(15, 23, 42, .08);
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --background: #0d1117;
        --surface: #161b22;
        --text: #e6edf3;
        --muted: #9da7b3;
        --border: #30363d;
        --accent: #79c0ff;
        --warn: #f0b429;
        --quote: #111d2e;
        --shadow: none;
      }
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      background: var(--background);
      color: var(--text);
      font: 16px/1.7 -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif;
    }
    main {
      width: min(1040px, calc(100% - 32px));
      margin: 32px auto;
      padding: 28px 32px;
      border: 1px solid var(--border);
      border-radius: 16px;
      background: var(--surface);
      box-shadow: var(--shadow);
    }
    nav { display: flex; justify-content: flex-end; gap: 10px; margin-bottom: 12px; }
    nav a {
      padding: 5px 11px;
      border: 1px solid var(--border);
      border-radius: 8px;
      color: var(--accent);
      text-decoration: none;
      font-size: 14px;
    }
    nav a:hover { background: var(--quote); }
    h1 { margin: 0 0 6px; font-size: clamp(26px, 5vw, 36px); line-height: 1.25; }
    .muted { color: var(--muted); font-size: 14px; }
    .warn { color: var(--warn); font-weight: 600; }
    dl { display: flex; flex-wrap: wrap; gap: 12px 40px; margin: 20px 0 24px; }
    dt { color: var(--muted); font-size: 14px; }
    dd { margin: 0; font-size: 24px; font-weight: 700; line-height: 1.4; }
    dd small { display: block; color: var(--muted); font-size: 13px; font-weight: 400; }
    table { width: 100%; border-collapse: collapse; font-variant-numeric: tabular-nums; }
    th, td { padding: 10px 12px; border-bottom: 1px solid var(--border); text-align: left; white-space: nowrap; }
    th { color: var(--muted); font-size: 14px; font-weight: 500; }
    td:first-child { font-weight: 600; white-space: normal; overflow-wrap: anywhere; }
    .amount { text-align: right; }
    @media (max-width: 760px) {
      main { width: 100%; margin: 0; padding: 20px; border: 0; border-radius: 0; box-shadow: none; }
      thead { display: none; }
      table, tbody, tr, td { display: block; }
      tr { padding: 12px 0; border-bottom: 1px solid var(--border); }
      td, .amount { display: flex; justify-content: space-between; gap: 16px; padding: 3px 0; border: 0; text-align: right; }
      td::before { content: attr(data-label); color: var(--muted); font-weight: 400; text-align: left; }
      td:first-child::before { content: none; }
    }
  </style>
</head>
<body>
  <main>
    <nav aria-label="页面操作">
      <a href="/accounts">刷新</a>
      <a href="/usage">用量汇总</a>
    </nav>
    <h1>账号到期与开票</h1>
    <div class="muted">查询时间：{{.GeneratedAt}}</div>
    <dl>
      <div><dt>可开票总额</dt><dd>{{.TotalAvailable}}{{if .InvoiceFailures}}<small class="warn">未计入 {{.InvoiceFailures}} 个查询失败的账号</small>{{end}}</dd></div>
      <div><dt>最近到期</dt><dd>{{.NextExpiry}}</dd></div>
      <div><dt>未开自动续费</dt><dd>{{.ManualRenewals}} 个</dd></div>
    </dl>
    <table>
      <thead><tr><th>账号</th><th>套餐</th><th>到期日期</th><th>自动续费</th><th class="amount">可开票</th><th class="amount">已开票</th></tr></thead>
      <tbody>
      {{- range .Rows}}
        <tr>
          <td>{{.Account}}</td>
          {{- if .PlanFailed}}
          <td data-label="套餐" class="warn">查询失败</td><td data-label="到期日期">—</td><td data-label="自动续费">—</td>
          {{- else if .HasPlan}}
          <td data-label="套餐">{{.Tier}}</td>
          <td data-label="到期日期"><span>{{.EndDate}} <span class="{{if .Urgent}}warn{{else}}muted{{end}}">{{.Remaining}}</span></span></td>
          <td data-label="自动续费"{{if not .AutoRenew}} class="warn"{{end}}>{{if .AutoRenew}}已开启{{else}}未开启{{end}}</td>
          {{- else}}
          <td data-label="套餐">无套餐</td><td data-label="到期日期">—</td><td data-label="自动续费">—</td>
          {{- end}}
          {{- if .InvoiceFailed}}
          <td data-label="可开票" class="amount warn">查询失败</td><td data-label="已开票" class="amount">—</td>
          {{- else if .HasInvoice}}
          <td data-label="可开票" class="amount"><span>{{.Available}}{{if .InvoiceNote}} <span class="muted">{{.InvoiceNote}}</span>{{end}}</span></td>
          <td data-label="已开票" class="amount">{{.Issued}}</td>
          {{- else}}
          <td data-label="可开票" class="amount muted">未接入</td><td data-label="已开票" class="amount">—</td>
          {{- end}}
        </tr>
      {{- end}}
      </tbody>
    </table>
    <p class="muted">开票数据仅限火山账号，以费用中心控制台为准。</p>
  </main>
</body>
</html>
`

var parsedPageTemplate = template.Must(template.New("accounts").Parse(pageTemplate))

// Query returns the current details of every configured account.
type Query func(ctx context.Context) []model.AccountDetail

type Handler struct {
	query    Query
	location *time.Location
	logger   *slog.Logger
	now      func() time.Time

	passwordHash string
}

type page struct {
	GeneratedAt     string
	TotalAvailable  string
	InvoiceFailures int
	NextExpiry      string
	ManualRenewals  int
	Rows            []row
}

type row struct {
	Account string

	PlanFailed, HasPlan       bool
	Tier, EndDate, Remaining  string
	AutoRenew, Urgent         bool
	InvoiceFailed, HasInvoice bool
	Available, Issued         string
	InvoiceNote               string
}

func NewHandler(query Query, location *time.Location, logger *slog.Logger, now func() time.Time) (*Handler, error) {
	if query == nil {
		return nil, errors.New("账号信息查询函数不能为空")
	}
	if location == nil {
		location = time.Local
	}
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Handler{query: query, location: location, logger: logger, now: now, passwordHash: authPasswordHash}, nil
}

func (handler *Handler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setSecurityHeaders(writer.Header())
	if !handler.authorized(request) {
		writer.Header().Set("WWW-Authenticate", `Basic realm="accounts", charset="UTF-8"`)
		http.Error(writer, "unauthorized", http.StatusUnauthorized)
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), queryTimeout)
	defer cancel()
	details := handler.query(ctx)
	for _, detail := range details {
		// 页面只显示“查询失败”，具体原因留在日志里。
		if detail.PlanError != "" {
			handler.logger.Warn("套餐到期时间查询失败", "account", detail.Account, "error", detail.PlanError)
		}
		if detail.InvoiceError != "" {
			handler.logger.Warn("可开票金额查询失败", "account", detail.Account, "error", detail.InvoiceError)
		}
	}

	var body bytes.Buffer
	if err := parsedPageTemplate.Execute(&body, handler.buildPage(details)); err != nil {
		handler.logger.Error("渲染账号信息页面失败", "error", err)
		http.Error(writer, "failed to render accounts", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(body.Bytes())
}

func (handler *Handler) authorized(request *http.Request) bool {
	username, password, ok := request.BasicAuth()
	if !ok {
		return false
	}
	sum := sha256.Sum256([]byte(password))
	usernameMatches := subtle.ConstantTimeCompare([]byte(username), []byte(authUsername))
	passwordMatches := subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(handler.passwordHash))
	return usernameMatches&passwordMatches == 1
}

func (handler *Handler) buildPage(details []model.AccountDetail) page {
	now := handler.now().In(handler.location)
	details = append([]model.AccountDetail(nil), details...)
	// 最早到期的排在最前，没有到期日期的排在最后，其余保持配置顺序。
	sort.SliceStable(details, func(left, right int) bool {
		leftPlan, rightPlan := details[left].Plan, details[right].Plan
		if leftPlan == nil || rightPlan == nil {
			return leftPlan != nil && rightPlan == nil
		}
		return leftPlan.EndAt.Before(rightPlan.EndAt)
	})

	result := page{GeneratedAt: now.Format("2006-01-02 15:04:05 MST"), NextExpiry: "—"}
	var totalCents int64
	for _, detail := range details {
		current := row{Account: detail.Account, PlanFailed: detail.PlanError != "", InvoiceFailed: detail.InvoiceError != ""}
		if plan := detail.Plan; plan != nil {
			current.HasPlan = true
			current.Tier = plan.Tier
			current.EndDate = plan.EndAt.In(handler.location).Format(time.DateOnly)
			current.AutoRenew = plan.AutoRenew
			expired := plan.Status == model.PlanStatusExpired || !plan.EndAt.After(now)
			current.Remaining = remainingDays(plan.EndAt.In(handler.location), now, expired)
			current.Urgent = !plan.AutoRenew && (expired || plan.EndAt.Sub(now) <= model.PlanExpiryNotice)
			if !plan.AutoRenew {
				result.ManualRenewals++
			}
			if !expired && result.NextExpiry == "—" {
				result.NextExpiry = current.EndDate
			}
		}
		if invoice := detail.Invoice; invoice != nil {
			current.HasInvoice = true
			current.Available = formatYuan(invoice.AvailableCents)
			current.Issued = formatYuan(invoice.IssuedCents)
			switch {
			case invoice.InProgress:
				current.InvoiceNote = "申请中"
			case invoice.FrozenCents != 0:
				current.InvoiceNote = "冻结 " + formatYuan(invoice.FrozenCents)
			}
			totalCents += invoice.AvailableCents
		}
		if current.InvoiceFailed {
			result.InvoiceFailures++
		}
		result.Rows = append(result.Rows, current)
	}
	result.TotalAvailable = formatYuan(totalCents)
	return result
}

// remainingDays counts calendar days so that it always agrees with the date
// displayed next to it.
func remainingDays(endAt, now time.Time, expired bool) string {
	if expired {
		return "已到期"
	}
	midnight := func(value time.Time) time.Time {
		return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
	}
	days := int(midnight(endAt).Sub(midnight(now)) / (24 * time.Hour))
	if days == 0 {
		return "今天到期"
	}
	return fmt.Sprintf("剩 %d 天", days)
}

func formatYuan(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	digits := strconv.FormatInt(cents/100, 10)
	for index := len(digits) - 3; index > 0; index -= 3 {
		digits = digits[:index] + "," + digits[index:]
	}
	return fmt.Sprintf("%s¥%s.%02d", sign, digits, cents%100)
}

func setSecurityHeaders(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}
