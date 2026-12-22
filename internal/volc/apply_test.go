package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

func invoiceResponses() map[string]string {
	return map[string]string{
		"GetInvoiceAccount":                        `{"InvoiceAccount":{"AccountID":2100000001,"AvailableAmount":"299.8","VerifiedType":2}}`,
		"ListIssueApplication":                     `{"List":[],"Total":0}`,
		"GetLatestApplicationInvoiceTitle":         `{"InvoiceInfoSource":4,"InvoiceType":1,"InvoiceTitle":"示例公司","TaxpayerNo":"91440101000000000x"}`,
		"ListEmailForAccount":                      `{"List":[{"ID":7,"Email":"other@example.com","IsDefault":false},{"ID":8,"Email":"fp@example.com","IsDefault":true}]}`,
		"ListInvoiceMakerInfo":                     `[{"InvoiceMakerCode":"3423","InvoiceMediumInfo":[{"InvoiceType":1,"InvoiceMedium":"2,3"}]}]`,
		"PreCheckPersonalInvoiceApplication":       `{"Approve":1}`,
		"ListInvoiceExpenseByAmountForAccountTime": `{"List":[{"AccountID":2100000001,"AccountantTime":"2026-11","ConsumeEntityCode":"E1","InvoiceAmount":"299.8","CanSelect":true}]}`,
		"CalculateByAmountForAccountTime":          `{"ApplyAmount":"299.8","IsOwe":false,"List":[{"AccountID":2100000001,"ConsumeEntityCode":"E1","InvoiceProject":"*信息技术服务*技术服务费","ShowInvoiceProject":"*生产生活服务*技术服务费","Amount":"299.8","AccountantAmounts":[{"AccountantTime":"2026-11","Amount":"299.8"}]}]}`,
		"ApplyByAmountForAccountTime":              `{"ApplicationNo":"APP-1"}`,
	}
}

var confirmedDraft = model.InvoiceDraft{AmountCents: 29980, Title: "示例公司", TaxNo: "91440101000000000X", Email: "fp@example.com", Project: "*生产生活服务*技术服务费"}

type invoiceServer struct {
	*httptest.Server
	applyCalls  atomic.Int32
	applyBody   []byte
	applyStatus int
	calculation []byte
}

func newInvoiceServer(t *testing.T, responses map[string]string) *invoiceServer {
	t.Helper()
	server := &invoiceServer{applyStatus: http.StatusOK}
	server.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		action := request.URL.Query().Get("Action")
		body, _ := io.ReadAll(request.Body)
		switch action {
		case "ApplyByAmountForAccountTime":
			server.applyCalls.Add(1)
			server.applyBody = body
			writer.WriteHeader(server.applyStatus)
		case "CalculateByAmountForAccountTime":
			server.calculation = body
		}
		response, exists := responses[action]
		if !exists {
			t.Errorf("unexpected action %q", action)
		}
		if unwrapped, raw := strings.CutPrefix(response, "raw:"); raw {
			fmt.Fprint(writer, unwrapped)
			return
		}
		if strings.HasPrefix(response, `{"ResponseMetadata"`) {
			fmt.Fprint(writer, response)
			return
		}
		fmt.Fprintf(writer, `{"ResponseMetadata":{},"Result":%s}`, response)
	}))
	t.Cleanup(server.Close)
	return server
}

func (server *invoiceServer) client() *Client {
	return NewClient(WithEndpoint(server.URL+"/"), WithSleeper(func(context.Context, time.Duration) error { return nil }))
}

func assertJSON(t *testing.T, got []byte, want string) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("body = %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestPrepareInvoiceNeverApplies(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	draft, err := server.client().PrepareInvoice(context.Background(), "AK", "SK")
	if err != nil {
		t.Fatalf("PrepareInvoice() error = %v", err)
	}
	if *draft != confirmedDraft {
		t.Fatalf("draft = %+v", *draft)
	}
	if server.applyCalls.Load() != 0 {
		t.Fatal("preview must not apply for an invoice")
	}
	assertJSON(t, server.calculation, `{"SubjectNo":"3423","ApplyAmount":"299.80","ApplicationInfos":[{"AccountantTime":"2026-11","Amount":"299.80","AccountID":2100000001,"ConsumeEntityCode":"E1"}]}`)
}

func TestSubmitInvoiceSendsConsolePayloadOnce(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	applicationNo, err := server.client().SubmitInvoice(context.Background(), "AK", "SK", confirmedDraft, time.UnixMilli(1798012799123))
	if err != nil || applicationNo != "APP-1" || server.applyCalls.Load() != 1 {
		t.Fatalf("applicationNo = %q, error = %v, calls = %d", applicationNo, err, server.applyCalls.Load())
	}
	assertJSON(t, server.applyBody, `{
      "SubjectNo":"3423",
      "ApplyInvoiceInfo":{"InvoiceType":1,"InvoiceTitle":"示例公司","TaxpayerNo":"91440101000000000X","BankName":"","BankNo":"","RegisteredAddr":"","RegisteredTel":"","InvoiceInfoSource":4,"EnterpriseType":1,"UserType":1,"ProofFileType":1,"InvoiceAppDoc":{"Agree":true,"SignedTime":1798012799123}},
      "AccountInfo":[{"AccountID":2100000001,"ConsumeEntityInfo":[{"ConsumeEntityCode":"E1","ApplyAmount":"299.80","InvoiceMedium":3,"Remark":"","BankName":false,"BankNo":false,"RegisteredAddr":false,"RegisteredTel":false,"EmailID":8,"InvoiceItemList":[{"InvoiceProject":"*信息技术服务*技术服务费","InvoiceItemAmount":"299.80","AccountantAmounts":[{"AccountantTime":"2026-11","Amount":"299.80"}]}]}]}]
    }`)
}

func TestSubmitInvoiceAcceptsAnyResultWithoutError(t *testing.T) {
	for _, result := range []string{`[]`, `[{"AccountID":1}]`, `null`, `{}`, `raw:{"ResponseMetadata":{}}`} {
		responses := invoiceResponses()
		responses["ApplyByAmountForAccountTime"] = result
		server := newInvoiceServer(t, responses)
		applicationNo, err := server.client().SubmitInvoice(context.Background(), "AK", "SK", confirmedDraft, time.Now())
		if err != nil || applicationNo != "" || server.applyCalls.Load() != 1 {
			t.Errorf("Result %s: applicationNo = %q, error = %v, calls = %d", result, applicationNo, err, server.applyCalls.Load())
		}
	}
}

func TestSubmitInvoiceRefusesChangedDraft(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	stale := confirmedDraft
	stale.AmountCents--
	_, err := server.client().SubmitInvoice(context.Background(), "AK", "SK", stale, time.Now())
	var blocked *model.InvoiceBlockedError
	if !errors.As(err, &blocked) || server.applyCalls.Load() != 0 {
		t.Fatalf("error = %v, calls = %d", err, server.applyCalls.Load())
	}
}

func TestSubmitInvoiceClassifiesFailuresWithoutRetrying(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		response    string
		wantUnknown bool
	}{
		{name: "rejected", status: http.StatusBadRequest, response: `{"ResponseMetadata":{"Error":{"Code":"InvalidParameter","Message":"bad"}}}`},
		{name: "rejected with status 200", status: http.StatusOK, response: `{"ResponseMetadata":{"Error":{"Code":"Denied","Message":"no"}}}`},
		{name: "unsuccessful result", status: http.StatusOK, response: `{"Success":false}`},
		{name: "server error", status: http.StatusBadGateway, response: `{"ResponseMetadata":{"Error":{"Code":"InternalError","Message":"x"}}}`, wantUnknown: true},
		{name: "missing metadata", status: http.StatusOK, response: `raw:{}`, wantUnknown: true},
		{name: "broken body", status: http.StatusOK, response: `{"ResponseMetadata"`, wantUnknown: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			responses := invoiceResponses()
			responses["ApplyByAmountForAccountTime"] = test.response
			server := newInvoiceServer(t, responses)
			server.applyStatus = test.status
			_, err := server.client().SubmitInvoice(context.Background(), "AK", "SK", confirmedDraft, time.Now())
			var unknown *model.InvoiceUnknownError
			if err == nil || errors.As(err, &unknown) != test.wantUnknown {
				t.Fatalf("error = %v, want unknown = %t", err, test.wantUnknown)
			}
			if got := server.applyCalls.Load(); got != 1 {
				t.Fatalf("apply calls = %d, want exactly 1", got)
			}
		})
	}
}

func TestPrepareInvoiceBlocksUnsupportedAccounts(t *testing.T) {
	tests := []struct{ name, action, response, want string }{
		{"nothing available", "GetInvoiceAccount", `{"InvoiceAccount":{"AccountID":1,"AvailableAmount":"0"}}`, "没有可开票金额"},
		{"enterprise", "GetInvoiceAccount", `{"InvoiceAccount":{"AccountID":1,"AvailableAmount":"1","VerifiedType":5}}`, "企业实名"},
		{"pending", "ListIssueApplication", `{"List":[{}]}`, "进行中"},
		{"personal title", "GetLatestApplicationInvoiceTitle", `{"InvoiceInfoSource":0,"InvoiceType":1,"InvoiceTitle":"个人"}`, "企业抬头"},
		{"missing title", "GetLatestApplicationInvoiceTitle", `null`, "企业抬头"},
		{"bad tax number", "GetLatestApplicationInvoiceTitle", `{"InvoiceInfoSource":4,"InvoiceType":1,"InvoiceTitle":"公司","TaxpayerNo":"1"}`, "识别号"},
		{"no default email", "ListEmailForAccount", `{"List":[{"ID":7,"Email":"a@example.com"}]}`, "邮箱"},
		{"paper only", "ListInvoiceMakerInfo", `[{"InvoiceMakerCode":"3423","InvoiceMediumInfo":[{"InvoiceType":1,"InvoiceMedium":"2"}]}]`, "电子发票"},
		{"needs proof", "PreCheckPersonalInvoiceApplication", `{"Approve":0}`, "证明材料"},
		{"locked period", "ListInvoiceExpenseByAmountForAccountTime", `{"List":[{"AccountID":2100000001,"InvoiceAmount":"299.8","CanSelect":false}]}`, "账期"},
		{"amount exceeded", "CalculateByAmountForAccountTime", `{"IsOwe":true}`, "不足"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			responses := invoiceResponses()
			responses[test.action] = test.response
			_, err := newInvoiceServer(t, responses).client().PrepareInvoice(context.Background(), "AK", "SK")
			var blocked *model.InvoiceBlockedError
			if !errors.As(err, &blocked) || !strings.Contains(blocked.Reason, test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}

	responses := invoiceResponses()
	responses["CalculateByAmountForAccountTime"] = strings.ReplaceAll(responses["CalculateByAmountForAccountTime"], `"299.8"`, `"200"`)
	if _, err := newInvoiceServer(t, responses).client().PrepareInvoice(context.Background(), "AK", "SK"); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("mismatched total error = %v", err)
	}
}
