package zhipu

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
	"testing"

	"coding-plan-usage/internal/model"
)

var confirmedDraft = model.InvoiceDraft{AmountCents: 141707, Title: "示例公司", TaxNo: "91440101000000000X", Email: "fp@example.com", Project: "*服务*技术服务费"}

type invoiceServer struct {
	*httptest.Server
	creations    int
	createBody   []byte
	createStatus int
}

func invoiceResponses() map[string]string {
	return map[string]string{
		"/profile": `{"code":200,"success":true,"data":{"amountInvoicing":1417.07,"amountInvoiced":0}}`,
		"/title":   `{"code":200,"data":{"profileId":42,"applyType":"ENTERPRISES_REG","titleName":"示例公司","titleTaxNo":"91440101000000000x","titleEmail":"fp@example.com","titleMismatch":null}}`,
		"/bills?1": `{"code":200,"data":{"totalPage":2,"data":[{"billBillingNo":"B1","billInvoicingAmount":161.98,"billGoodsName":"*服务*技术服务费","billSellerCode":"BEIJING"},{"billBillingNo":"B0","billInvoicingAmount":0,"billSellerCode":"OTHER"}]}}`,
		"/bills?2": `{"code":200,"data":{"totalPage":2,"data":[{"billBillingNo":"B2","billInvoicingAmount":1255.09,"billGoodsName":"*服务*技术服务费","billSellerCode":"BEIJING"}]}}`,
		"/create":  `{"code":200,"success":true,"data":null}`,
	}
}

func newInvoiceServer(t *testing.T, responses map[string]string) *invoiceServer {
	t.Helper()
	server := &invoiceServer{createStatus: http.StatusOK}
	server.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		key := request.URL.Path
		switch key {
		case "/bills":
			key += "?" + request.URL.Query().Get("pageNum")
		case "/title":
			if got := request.URL.Query().Get("applyType"); got != "ENTERPRISES_REG" {
				t.Errorf("applyType = %q", got)
			}
		case "/create":
			if request.Method != http.MethodPost || !strings.HasPrefix(request.Header.Get("Content-Type"), "application/json") {
				t.Errorf("create request = %s %q", request.Method, request.Header.Get("Content-Type"))
			}
			server.creations++
			server.createBody, _ = io.ReadAll(request.Body)
			writer.WriteHeader(server.createStatus)
		}
		response, exists := responses[key]
		if !exists {
			t.Errorf("unexpected request %s", request.URL)
		}
		fmt.Fprint(writer, response)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestPrepareInvoiceNeverCreates(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	draft, err := NewClient(WithEndpoint(server.URL)).PrepareInvoice(context.Background(), "key")
	if err != nil || *draft != confirmedDraft || server.creations != 0 {
		t.Fatalf("draft = %+v, error = %v, creations = %d", draft, err, server.creations)
	}
}

func TestSubmitInvoiceSendsConsolePayloadOnce(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	if err := NewClient(WithEndpoint(server.URL)).SubmitInvoice(context.Background(), "key", confirmedDraft); err != nil || server.creations != 1 {
		t.Fatalf("error = %v, creations = %d", err, server.creations)
	}
	var got map[string]any
	if err := json.Unmarshal(server.createBody, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"chooseBillNoList": []any{"B1", "B2"}, "profileId": 42.0, "remarks": "", "applyAmount": 1417.07}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %s", server.createBody)
	}
}

func TestSubmitInvoiceRefusesChangedDraft(t *testing.T) {
	server := newInvoiceServer(t, invoiceResponses())
	stale := confirmedDraft
	stale.Email = "old@example.com"
	var blocked *model.InvoiceBlockedError
	if err := NewClient(WithEndpoint(server.URL)).SubmitInvoice(context.Background(), "key", stale); !errors.As(err, &blocked) || server.creations != 0 {
		t.Fatalf("error = %v, creations = %d", err, server.creations)
	}
}

func TestSubmitInvoiceClassifiesFailuresWithoutRetrying(t *testing.T) {
	tests := []struct {
		name, response string
		status         int
		wantUnknown    bool
	}{
		{name: "business rejection", status: 200, response: `{"code":1001,"success":false,"msg":"bad"}`},
		{name: "http rejection", status: 401, response: `{"code":401,"msg":"denied"}`},
		{name: "business server error", status: 200, response: `{"code":500,"success":false,"msg":"busy"}`, wantUnknown: true},
		{name: "http server error", status: 502, response: `bad gateway`, wantUnknown: true},
		{name: "contradictory failure", status: 200, response: `{"code":200,"success":false}`, wantUnknown: true},
		{name: "missing code", status: 200, response: `{}`, wantUnknown: true},
		{name: "broken body", status: 200, response: `{`, wantUnknown: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			responses := invoiceResponses()
			responses["/create"] = test.response
			server := newInvoiceServer(t, responses)
			server.createStatus = test.status
			err := NewClient(WithEndpoint(server.URL)).SubmitInvoice(context.Background(), "key", confirmedDraft)
			var unknown *model.InvoiceUnknownError
			if err == nil || errors.As(err, &unknown) != test.wantUnknown || server.creations != 1 {
				t.Fatalf("error = %v, want unknown = %t, creations = %d", err, test.wantUnknown, server.creations)
			}
		})
	}
}

func TestPrepareInvoiceBlocksUnsupportedAccounts(t *testing.T) {
	tests := []struct{ name, path, old, new, want string }{
		{"nothing available", "/profile", "1417.07", "0", "没有可开票金额"},
		{"no enterprise title", "/title", `"profileId":42`, `"profileId":null`, "抬头"},
		{"bad tax number", "/title", "91440101000000000x", "1", "识别号"},
		{"no email", "/title", "fp@example.com", "", "邮箱"},
		{"mismatched title", "/title", `"titleMismatch":null`, `"titleMismatch":true`, "不符"},
		{"several sellers", "/bills?2", "BEIJING", "SHANGHAI", "多个开票主体"},
		{"mismatched total", "/bills?2", "1255.09", "1", "不一致"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			responses := invoiceResponses()
			responses[test.path] = strings.Replace(responses[test.path], test.old, test.new, 1)
			_, err := NewClient(WithEndpoint(newInvoiceServer(t, responses).URL)).PrepareInvoice(context.Background(), "key")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}
