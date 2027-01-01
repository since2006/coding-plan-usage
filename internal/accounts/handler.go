// Package accounts serves the page listing plan expiry and invoice balances.
package accounts

import (
	"bytes"
	"context"
	"crypto/rand"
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

const authUsername = "admin"

const pageTemplate = `{{define "accounts"}}<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>账号到期与开票</title>
  <style>
{{template "style"}}  </style>
</head>
<body>
  <main>
    <nav aria-label="页面操作">
      <a href="/accounts">刷新</a>
      <a href="/usage">用量汇总</a>
      <a href="/accounts/manage">管理账号</a>
      {{- if .CanInvoice}}
      <a class="primary" href="/accounts/invoice">一键开票</a>
      {{- end}}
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
          <td data-label="可开票" class="amount">—</td><td data-label="已开票" class="amount">—</td>
          {{- end}}
        </tr>
      {{- end}}
      </tbody>
    </table>
    <p class="muted">开票金额以各平台控制台为准。一键开票提交前会先预览。</p>
  </main>
</body>
</html>
{{end}}`

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"provider": model.ProviderLabel,
	"level":    model.LevelLabel,
	"percent":  model.FormatPercent,
}).Parse(styleTemplate + pageTemplate + invoiceTemplates + manageTemplates))

// Query returns the current details of every account that has a plan.
type Query func(ctx context.Context) ([]model.AccountDetail, error)

// authPasswordHash is the hex SHA-256 of the Basic Auth password, injected at
// build time with -ldflags "-X". The repository is public, so it must not be
// committed. While it is empty every login is rejected.
var authPasswordHash string

// Options are what the pages need. Location, Logger and Now have defaults.
type Options struct {
	Query Query
	// Invoicer 为空时不提供开票页面。
	Invoicer Invoicer
	Store    Store
	ChatGPT  Authorizer
	// CheckUsage 在保存账号后立即查询一次用量和平台上的账号 ID。
	CheckUsage func(ctx context.Context, account model.Account) model.AccountUsage
	Location   *time.Location
	Logger     *slog.Logger
	Now        func() time.Time
}

type Handler struct {
	query      Query
	store      Store
	chatGPT    Authorizer
	checkUsage func(ctx context.Context, account model.Account) model.AccountUsage
	location   *time.Location
	logger     *slog.Logger
	now        func() time.Time

	passwordHash string
	invoicer     Invoicer
	invoicing    invoicingState

	// formToken 每次启动随机生成，写在本站表单里用来识别伪造的提交。
	formToken string
}

type page struct {
	CanInvoice      bool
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

func NewHandler(options Options) (*Handler, error) {
	if options.Query == nil {
		return nil, errors.New("账号信息查询函数不能为空")
	}
	if options.Location == nil {
		options.Location = time.Local
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Handler{
		query:        options.Query,
		store:        options.Store,
		chatGPT:      options.ChatGPT,
		checkUsage:   options.CheckUsage,
		location:     options.Location,
		logger:       options.Logger,
		now:          options.Now,
		passwordHash: authPasswordHash,
		invoicer:     options.Invoicer,
		formToken:    rand.Text(),
	}, nil
}

func (handler *Handler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setSecurityHeaders(writer.Header())
	if !handler.authorized(request) {
		writer.Header().Set("WWW-Authenticate", `Basic realm="accounts", charset="UTF-8"`)
		http.Error(writer, "unauthorized", http.StatusUnauthorized)
		return
	}
	if request.URL.Path == InvoicePath && handler.invoicer != nil {
		handler.serveInvoice(writer, request)
		return
	}
	if request.URL.Path == ManagePath {
		handler.serveManage(writer, request)
		return
	}
	if request.URL.Path != Path {
		http.NotFound(writer, request)
		return
	}
	if request.Method != http.MethodGet {
		writer.Header().Set("Allow", http.MethodGet)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	ctx, cancel := context.WithTimeout(request.Context(), queryTimeout)
	defer cancel()
	details, err := handler.query(ctx)
	if err != nil {
		handler.logger.Error("读取账号失败", "error", err)
		handler.render(writer, http.StatusInternalServerError, "manage-error", err.Error())
		return
	}
	for _, detail := range details {
		// 页面只显示“查询失败”，具体原因留在日志里。
		if detail.PlanError != "" {
			handler.logger.Warn("套餐到期时间查询失败", "account", detail.Account, "error", detail.PlanError)
		}
		if detail.InvoiceError != "" {
			handler.logger.Warn("可开票金额查询失败", "account", detail.Account, "error", detail.InvoiceError)
		}
		handler.savePlatformID(ctx, detail.ID, detail.Account, detail.PlatformID)
	}
	handler.render(writer, http.StatusOK, "accounts", handler.buildPage(details))
}

// savePlatformID 只影响管理页的显示，失败时记录日志即可。
func (handler *Handler) savePlatformID(ctx context.Context, id, account, platformID string) {
	if platformID == "" {
		return
	}
	if err := handler.store.SavePlatformID(ctx, id, platformID); err != nil {
		handler.logger.Warn("保存平台账号 ID 失败", "account", account, "error", err)
	}
}

func (handler *Handler) render(writer http.ResponseWriter, status int, name string, data any) {
	var body bytes.Buffer
	if err := templates.ExecuteTemplate(&body, name, data); err != nil {
		handler.logger.Error("渲染账号信息页面失败", "template", name, "error", err)
		http.Error(writer, "failed to render page", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(status)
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
	// 最早到期的排在最前，没有到期日期的排在最后，其余保持添加顺序。
	sort.SliceStable(details, func(left, right int) bool {
		leftPlan, rightPlan := details[left].Plan, details[right].Plan
		if leftPlan == nil || rightPlan == nil {
			return leftPlan != nil && rightPlan == nil
		}
		return leftPlan.EndAt.Before(rightPlan.EndAt)
	})

	result := page{CanInvoice: handler.invoicer != nil, GeneratedAt: now.Format("2006-01-02 15:04:05 MST"), NextExpiry: "—"}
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

const contentSecurityPolicy = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func setSecurityHeaders(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", contentSecurityPolicy)
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
}
