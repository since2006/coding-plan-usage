package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"coding-plan-usage/internal/model"
)

// 以下流程与费用中心控制台“按金额开票”一致，接口未见于官方公开文档。
const (
	// 开票方“北京火山引擎科技有限公司”在接口中的编号。
	invoiceSubjectNo = "3423"

	verifiedAsEnterprise   = 5
	titleSourcePersonal    = 0
	titleSourceEnterprise  = 4
	invoiceTypeVATSpecial  = 2
	invoiceMediumPaper     = 2
	pendingApplicationCode = "98"
)

var taxNoPattern = regexp.MustCompile(`^[A-Z0-9]{15,20}$`)

type accountantAmount struct {
	AccountantTime string `json:"AccountantTime"`
	Amount         string `json:"Amount"`
}

type applyItem struct {
	InvoiceProject    string             `json:"InvoiceProject"`
	InvoiceItemAmount string             `json:"InvoiceItemAmount"`
	AccountantAmounts []accountantAmount `json:"AccountantAmounts"`
}

type applyEntity struct {
	ConsumeEntityCode string `json:"ConsumeEntityCode"`
	ApplyAmount       string `json:"ApplyAmount"`
	InvoiceMedium     int    `json:"InvoiceMedium"`
	Remark            string `json:"Remark"`
	// 是否在发票备注中展示对应的银行与注册信息。
	BankName        bool            `json:"BankName"`
	BankNo          bool            `json:"BankNo"`
	RegisteredAddr  bool            `json:"RegisteredAddr"`
	RegisteredTel   bool            `json:"RegisteredTel"`
	EmailID         json.RawMessage `json:"EmailID"`
	InvoiceItemList []applyItem     `json:"InvoiceItemList"`
}

type applyAccount struct {
	AccountID         json.RawMessage `json:"AccountID"`
	ConsumeEntityInfo []applyEntity   `json:"ConsumeEntityInfo"`
}

type agreement struct {
	Agree      bool  `json:"Agree"`
	SignedTime int64 `json:"SignedTime"`
}

type applyTitle struct {
	InvoiceType       int       `json:"InvoiceType"`
	InvoiceTitle      string    `json:"InvoiceTitle"`
	TaxpayerNo        string    `json:"TaxpayerNo"`
	BankName          string    `json:"BankName"`
	BankNo            string    `json:"BankNo"`
	RegisteredAddr    string    `json:"RegisteredAddr"`
	RegisteredTel     string    `json:"RegisteredTel"`
	InvoiceInfoSource int       `json:"InvoiceInfoSource"`
	EnterpriseType    int       `json:"EnterpriseType"`
	UserType          int       `json:"UserType"`
	ProofFileType     int       `json:"ProofFileType"`
	InvoiceAppDoc     agreement `json:"InvoiceAppDoc"`
}

type applyRequest struct {
	SubjectNo        string         `json:"SubjectNo"`
	ApplyInvoiceInfo applyTitle     `json:"ApplyInvoiceInfo"`
	AccountInfo      []applyAccount `json:"AccountInfo"`
}

// PrepareInvoice collects what would be submitted for the whole available
// amount. It only calls read and calculation actions.
func (client *Client) PrepareInvoice(ctx context.Context, accessKeyID, secretAccessKey string) (*model.InvoiceDraft, error) {
	draft, _, err := client.prepareInvoice(ctx, invoiceCredentials(accessKeyID, secretAccessKey))
	return draft, err
}

// SubmitInvoice applies for a real invoice. The caller must have obtained the
// person's consent to the invoice agreement at agreedAt. Everything is looked up
// again first, and nothing is submitted unless it still equals confirmed.
//
// The application itself is sent exactly once. An InvoiceUnknownError means it
// may have been accepted; any other error means it was not.
func (client *Client) SubmitInvoice(ctx context.Context, accessKeyID, secretAccessKey string, confirmed model.InvoiceDraft, agreedAt time.Time) (string, error) {
	credentials := invoiceCredentials(accessKeyID, secretAccessKey)
	draft, request, err := client.prepareInvoice(ctx, credentials)
	if err != nil {
		return "", err
	}
	if *draft != confirmed {
		return "", &model.InvoiceBlockedError{Reason: "开票信息在确认后发生变化，请重新预览"}
	}
	request.ApplyInvoiceInfo.InvoiceAppDoc = agreement{Agree: true, SignedTime: agreedAt.UnixMilli()}
	body, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("编码开票申请: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// 直接使用 callOnce：重试可能造成重复开票。
	raw, _, err := client.callOnce(ctx, http.MethodPost, client.endpoint, invoiceQuery("ApplyByAmountForAccountTime", nil), body, credentials)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code != "" && apiErr.StatusCode < http.StatusInternalServerError {
			return "", err
		}
		return "", &model.InvoiceUnknownError{Err: err}
	}
	applicationNo, err := parseApplyResponse(raw)
	if err != nil {
		var rejected *model.InvoiceBlockedError
		if errors.As(err, &rejected) {
			return "", err
		}
		return "", &model.InvoiceUnknownError{Err: err}
	}
	return applicationNo, nil
}

// parseApplyResponse follows the console: a response with ResponseMetadata and
// no error (callOnce already checked that) means the application was accepted,
// whatever Result holds. 实测成功时 Result 是数组，且不一定带有申请编号。
func parseApplyResponse(raw []byte) (string, error) {
	var envelope struct {
		ResponseMetadata *json.RawMessage `json:"ResponseMetadata"`
		Result           json.RawMessage  `json:"Result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return "", fmt.Errorf("解析开票申请响应: %w", err)
	}
	if envelope.ResponseMetadata == nil {
		return "", errors.New("开票申请响应缺少 ResponseMetadata")
	}
	var result struct {
		Success       *bool  `json:"Success"`
		ApplicationNo string `json:"ApplicationNo"`
	}
	if err := json.Unmarshal(envelope.Result, &result); err != nil {
		return "", nil
	}
	if result.Success != nil && !*result.Success {
		return "", blocked("火山拒绝了开票申请")
	}
	return result.ApplicationNo, nil
}

func invoiceCredentials(accessKeyID, secretAccessKey string) Credentials {
	return Credentials{
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		Region:          invoiceRegion,
		Service:         invoiceService,
	}
}

func invoiceQuery(action string, parameters map[string]string) url.Values {
	query := url.Values{}
	query.Set("Action", action)
	query.Set("Version", invoiceVersion)
	for name, value := range parameters {
		query.Set(name, value)
	}
	return query
}

// invoiceRead calls a side-effect-free action, so it may be retried.
func (client *Client) invoiceRead(ctx context.Context, credentials Credentials, action string, parameters map[string]string, body, result any) error {
	method, encoded := http.MethodGet, []byte(nil)
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return fmt.Errorf("编码 %s 请求: %w", action, err)
		}
		method = http.MethodPost
	}
	raw, err := client.call(ctx, method, client.endpoint, invoiceQuery(action, parameters), encoded, credentials)
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	envelope := struct{ Result any }{Result: result}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("解析 %s 响应: %w", action, err)
	}
	return nil
}

func blocked(reason string) error { return &model.InvoiceBlockedError{Reason: reason} }

func (client *Client) prepareInvoice(ctx context.Context, credentials Credentials) (*model.InvoiceDraft, *applyRequest, error) {
	read := func(action string, parameters map[string]string, body, result any) error {
		return client.invoiceRead(ctx, credentials, action, parameters, body, result)
	}

	var account struct {
		InvoiceAccount *struct {
			AccountID                      json.RawMessage
			AvailableAmount                string
			VerifiedType                   int
			InProgressApplication          bool
			IsFinanceManageMajor           bool
			IsFinanceManageInvoiceSub      bool
			FinanceManageSupportMultiTitle bool
		}
	}
	if err := read(invoiceAction, map[string]string{"SubjectNo": invoiceSubjectNo}, nil, &account); err != nil {
		return nil, nil, err
	}
	info := account.InvoiceAccount
	if info == nil || len(info.AccountID) == 0 {
		return nil, nil, errors.New("火山开票响应缺少 InvoiceAccount")
	}
	amountCents, err := parseCents(info.AvailableAmount)
	if err != nil {
		return nil, nil, err
	}
	amount := formatCents(amountCents)
	switch {
	case amountCents <= 0:
		return nil, nil, blocked("没有可开票金额")
	case info.VerifiedType == verifiedAsEnterprise:
		return nil, nil, blocked("企业实名账号的开票流程不同，请到控制台开票")
	case info.IsFinanceManageMajor || info.IsFinanceManageInvoiceSub || info.FinanceManageSupportMultiTitle:
		return nil, nil, blocked("账号启用了企业财务管理，请到控制台开票")
	case info.InProgressApplication:
		return nil, nil, blocked("有正在审核的抬头或实名变更")
	}

	var pending struct{ List []json.RawMessage }
	if err := read("ListIssueApplication", map[string]string{"Limit": "1", "Status": pendingApplicationCode}, nil, &pending); err != nil {
		return nil, nil, err
	}
	if len(pending.List) > 0 {
		return nil, nil, blocked("已有进行中的开票申请")
	}

	var title struct {
		InvoiceInfoSource *int
		InvoiceType       int
		InvoiceTitle      string
		TaxpayerNo        string
		BankName          string
		BankNo            string
		RegisteredAddr    string
		RegisteredTel     string
	}
	if err := read("GetLatestApplicationInvoiceTitle", nil, nil, &title); err != nil {
		return nil, nil, err
	}
	taxNo := strings.ToUpper(strings.TrimSpace(title.TaxpayerNo))
	switch {
	case title.InvoiceInfoSource == nil || *title.InvoiceInfoSource == titleSourcePersonal || strings.TrimSpace(title.InvoiceTitle) == "":
		return nil, nil, blocked("没有预填企业抬头，请先在控制台填写")
	case !taxNoPattern.MatchString(taxNo):
		return nil, nil, blocked("预填的纳税人识别号无效")
	case title.InvoiceType < 1 || title.InvoiceType > invoiceTypeVATSpecial:
		return nil, nil, blocked("预填的发票类型暂不支持")
	}

	var emails struct {
		List []struct {
			ID        json.RawMessage
			Email     string
			IsDefault bool
		}
	}
	if err := read("ListEmailForAccount", nil, nil, &emails); err != nil {
		return nil, nil, err
	}
	var emailID json.RawMessage
	var email string
	for _, candidate := range emails.List {
		if candidate.IsDefault && len(candidate.ID) > 0 && candidate.Email != "" {
			emailID, email = candidate.ID, candidate.Email
			break
		}
	}
	if email == "" {
		return nil, nil, blocked("没有预填默认接收邮箱，请先在控制台填写")
	}

	var makers []struct {
		InvoiceMakerCode  string
		InvoiceMediumInfo []struct {
			InvoiceType   int
			InvoiceMedium string
		}
	}
	if err := read("ListInvoiceMakerInfo", nil, nil, &makers); err != nil {
		return nil, nil, err
	}
	medium := 0
	for _, maker := range makers {
		if maker.InvoiceMakerCode != invoiceSubjectNo {
			continue
		}
		for _, option := range maker.InvoiceMediumInfo {
			if option.InvoiceType == title.InvoiceType {
				medium = electronicMedium(option.InvoiceMedium)
			}
		}
	}
	if medium == 0 {
		return nil, nil, blocked("该发票类型没有可用的电子发票")
	}

	var precheck struct{ Approve int }
	if err := read("PreCheckPersonalInvoiceApplication", map[string]string{"ApplyAmount": amount}, nil, &precheck); err != nil {
		return nil, nil, err
	}
	if precheck.Approve != 1 {
		return nil, nil, blocked("需要补充证明材料，请到控制台开票")
	}

	var expenses struct {
		List []struct {
			AccountID         json.RawMessage
			AccountantTime    string
			ConsumeEntityCode string
			InvoiceAmount     string
			CanSelect         bool
		}
	}
	if err := read("ListInvoiceExpenseByAmountForAccountTime", map[string]string{"ApplyAmount": amount, "SubjectNo": invoiceSubjectNo}, nil, &expenses); err != nil {
		return nil, nil, err
	}
	type applicationInfo struct {
		AccountantTime    string
		Amount            string
		AccountID         json.RawMessage
		ConsumeEntityCode string
	}
	calculation := struct {
		SubjectNo        string
		ApplyAmount      string
		ApplicationInfos []applicationInfo
	}{SubjectNo: invoiceSubjectNo, ApplyAmount: amount}
	for _, expense := range expenses.List {
		cents, err := parseCents(expense.InvoiceAmount)
		if err != nil {
			return nil, nil, err
		}
		if !expense.CanSelect || string(expense.AccountID) != string(info.AccountID) {
			return nil, nil, blocked("有账期暂时不能开票，请到控制台处理")
		}
		calculation.ApplicationInfos = append(calculation.ApplicationInfos, applicationInfo{expense.AccountantTime, formatCents(cents), expense.AccountID, expense.ConsumeEntityCode})
	}
	if len(calculation.ApplicationInfos) == 0 {
		return nil, nil, blocked("没有可开票的账期")
	}

	var calculated struct {
		ApplyAmount string
		IsOwe       bool
		List        []struct {
			AccountID          json.RawMessage
			ConsumeEntityCode  string
			InvoiceProject     string
			ShowInvoiceProject string
			Amount             string
			AccountantAmounts  []accountantAmount
		}
	}
	if err := read("CalculateByAmountForAccountTime", nil, calculation, &calculated); err != nil {
		return nil, nil, err
	}
	if calculated.IsOwe {
		return nil, nil, blocked("可开票金额不足，请到控制台处理")
	}

	entity := applyEntity{
		ApplyAmount:    amount,
		InvoiceMedium:  medium,
		BankName:       strings.TrimSpace(title.BankName) != "",
		BankNo:         strings.TrimSpace(title.BankNo) != "",
		RegisteredAddr: strings.TrimSpace(title.RegisteredAddr) != "",
		RegisteredTel:  strings.TrimSpace(title.RegisteredTel) != "",
		EmailID:        emailID,
	}
	var projects []string
	var totalCents int64
	for _, item := range calculated.List {
		cents, err := parseCents(item.Amount)
		if err != nil {
			return nil, nil, err
		}
		if string(item.AccountID) != string(info.AccountID) || item.ConsumeEntityCode == "" || item.InvoiceProject == "" ||
			(entity.ConsumeEntityCode != "" && entity.ConsumeEntityCode != item.ConsumeEntityCode) {
			return nil, nil, blocked("开票项目涉及多个主体，请到控制台处理")
		}
		entity.ConsumeEntityCode = item.ConsumeEntityCode
		var itemCents int64
		amounts := make([]accountantAmount, 0, len(item.AccountantAmounts))
		for _, part := range item.AccountantAmounts {
			partCents, err := parseCents(part.Amount)
			if err != nil {
				return nil, nil, err
			}
			itemCents += partCents
			amounts = append(amounts, accountantAmount{part.AccountantTime, formatCents(partCents)})
		}
		if itemCents != cents {
			return nil, nil, errors.New("火山返回的分账期金额与开票项目金额不一致")
		}
		totalCents += cents
		entity.InvoiceItemList = append(entity.InvoiceItemList, applyItem{item.InvoiceProject, formatCents(cents), amounts})
		project := item.ShowInvoiceProject
		if project == "" {
			project = item.InvoiceProject
		}
		projects = append(projects, project)
	}
	if totalCents != amountCents {
		return nil, nil, errors.New("火山返回的开票项目合计与可开票金额不一致")
	}

	draft := &model.InvoiceDraft{
		AmountCents: amountCents,
		Title:       strings.TrimSpace(title.InvoiceTitle),
		TaxNo:       taxNo,
		Email:       email,
		Project:     strings.Join(projects, "、"),
	}
	return draft, &applyRequest{
		SubjectNo: invoiceSubjectNo,
		ApplyInvoiceInfo: applyTitle{
			InvoiceType:       title.InvoiceType,
			InvoiceTitle:      draft.Title,
			TaxpayerNo:        taxNo,
			BankName:          strings.TrimSpace(title.BankName),
			BankNo:            strings.TrimSpace(title.BankNo),
			RegisteredAddr:    strings.TrimSpace(title.RegisteredAddr),
			RegisteredTel:     strings.TrimSpace(title.RegisteredTel),
			InvoiceInfoSource: titleSourceEnterprise,
			EnterpriseType:    1,
			UserType:          1,
			ProofFileType:     1,
		},
		AccountInfo: []applyAccount{{AccountID: info.AccountID, ConsumeEntityInfo: []applyEntity{entity}}},
	}, nil
}

// electronicMedium picks the first medium that is not a paper invoice, which
// would need a postal address; it returns 0 when there is none.
func electronicMedium(value string) int {
	for _, text := range strings.Split(value, ",") {
		if medium, err := strconv.Atoi(strings.TrimSpace(text)); err == nil && medium > 0 && medium != invoiceMediumPaper {
			return medium
		}
	}
	return 0
}

func formatCents(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}
