package zhipu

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
	tests := []struct{ name, body, wantError string }{
		{name: "balance", body: `{"code":200,"success":true,"data":{"amountInvoicing":1417.07,"amountInvoiced":2883.39}}`},
		{name: "missing amount", body: `{"code":200,"data":{"amountInvoicing":1}}`, wantError: "缺少金额"},
		{name: "missing data", body: `{"code":200}`, wantError: "缺少 data"},
		{name: "denied", body: `{"code":401,"success":false,"msg":"denied"}`, wantError: "denied"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.Method != http.MethodGet || request.Header.Get("Authorization") != "key" {
					t.Errorf("method = %s, authorization = %q", request.Method, request.Header.Get("Authorization"))
				}
				fmt.Fprint(writer, test.body)
			}))
			defer server.Close()
			invoice, err := NewClient(WithEndpoint(server.URL)).GetInvoice(context.Background(), "key")
			if test.wantError != "" {
				if invoice != nil || err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("invoice = %+v, error = %v", invoice, err)
				}
				return
			}
			if want := (model.Invoice{AvailableCents: 141707, IssuedCents: 288339}); err != nil || *invoice != want {
				t.Fatalf("invoice = %+v, error = %v", invoice, err)
			}
		})
	}
}
