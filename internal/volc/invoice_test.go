package volc

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"coding-plan-usage/internal/model"
)

func TestClientGetsInvoiceBalance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		if request.Method != http.MethodGet || query.Get("Action") != "GetInvoiceAccount" || query.Get("Version") != "2020-01-01" {
			t.Errorf("request = %s %s", request.Method, request.URL)
		}
		if got := request.Header.Get("Authorization"); !strings.Contains(got, "/cn-north-1/bill_volcano_engine/request") {
			t.Errorf("Authorization scope = %q", got)
		}
		fmt.Fprint(writer, `{"ResponseMetadata":{},"Result":{"InvoiceAccount":{"AccountID":2100000001,"AvailableAmount":"299.8","IssueAmount":"499.8","FreezeAmount":"0","InProgressApplication":true}}}`)
	}))
	defer server.Close()

	invoice, err := NewClient(WithEndpoint(server.URL+"/")).GetInvoice(context.Background(), "AK", "SK")
	if err != nil {
		t.Fatalf("GetInvoice() error = %v", err)
	}
	if want := (model.Invoice{AvailableCents: 29980, IssuedCents: 49980, InProgress: true, PlatformID: "2100000001"}); *invoice != want {
		t.Fatalf("invoice = %+v, want %+v", *invoice, want)
	}
}

func TestClientGetInvoiceAcceptsAnyAccountID(t *testing.T) {
	for field, want := range map[string]string{`"AccountID":"2100000001",`: "2100000001", `"AccountID":null,`: "", "": ""} {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(writer, `{"Result":{"InvoiceAccount":{`+field+`"AvailableAmount":"1","IssueAmount":"0","FreezeAmount":"0"}}}`)
		}))
		invoice, err := NewClient(WithEndpoint(server.URL+"/")).GetInvoice(context.Background(), "AK", "SK")
		server.Close()
		if err != nil || invoice.PlatformID != want || invoice.AvailableCents != 100 {
			t.Errorf("%s: invoice = %+v, %v", field, invoice, err)
		}
	}
}

func TestClientGetInvoiceRejectsUnexpectedResponses(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{name: "api error", body: `{"ResponseMetadata":{"Error":{"Code":"AccessDenied","Message":"denied"}}}`, want: "AccessDenied"},
		{name: "missing account", body: `{"Result":{}}`, want: "缺少 InvoiceAccount"},
		{name: "missing amount", body: `{"Result":{"InvoiceAccount":{"AvailableAmount":"1","FreezeAmount":"0"}}}`, want: "IssueAmount"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(writer, test.body)
			}))
			defer server.Close()
			invoice, err := NewClient(WithEndpoint(server.URL+"/")).GetInvoice(context.Background(), "AK", "SK")
			if invoice != nil || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("invoice = %+v, error = %v, want %q", invoice, err, test.want)
			}
		})
	}
}
