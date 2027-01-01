package zhipu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"coding-plan-usage/internal/model"
)

func getPlan(t *testing.T, status int, body string) (*model.Plan, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "zhipu-key" {
			t.Errorf("method = %s, authorization = %q", request.Method, request.Header.Get("Authorization"))
		}
		writer.WriteHeader(status)
		fmt.Fprint(writer, body)
	}))
	defer server.Close()
	return NewClient(WithPlanEndpoint(server.URL), WithMaxAttempts(1)).GetCodingPlan(context.Background(), "zhipu-key")
}

func TestClientGetsPlanOfCurrentPeriod(t *testing.T) {
	const template = `{"code":200,"success":true,"data":[
      {"customerId":"old","productName":"GLM Coding Lite","status":"EXPIRED","autoRenew":0,"nextRenewTime":"2026-04-19","inCurrentPeriod":false},
      {"customerId":1234567890123456789,"productName":"GLM Coding Max","status":"VALID","autoRenew":%s,"currentRenewTime":"2026-10-19","nextRenewTime":"2027-01-19","valid":"%s","inCurrentPeriod":true}
    ]}`
	tests := []struct {
		name, autoRenew, valid string
		wantAutoRenew          bool
		wantEndAt              time.Time
	}{
		{name: "valid describes next period", autoRenew: "1", valid: "2027-01-19 10:00:00-2027-04-19 10:00:00", wantAutoRenew: true, wantEndAt: time.Date(2027, 1, 19, 2, 0, 0, 0, time.UTC)},
		{name: "valid describes another period", autoRenew: "0", valid: "2026-10-19 10:00:00-2027-01-19 10:00:00", wantEndAt: time.Date(2027, 1, 18, 16, 0, 0, 0, time.UTC)},
		{name: "valid is empty", autoRenew: "0", wantEndAt: time.Date(2027, 1, 18, 16, 0, 0, 0, time.UTC)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan, err := getPlan(t, http.StatusOK, fmt.Sprintf(template, test.autoRenew, test.valid))
			if err != nil {
				t.Fatalf("GetCodingPlan() error = %v", err)
			}
			if plan == nil || plan.Tier != "Max" || plan.Status != "VALID" || plan.PlatformID != "1234567890123456789" || plan.AutoRenew != test.wantAutoRenew || !plan.EndAt.Equal(test.wantEndAt) {
				t.Fatalf("plan = %+v", plan)
			}
		})
	}
}

func TestClientGetCodingPlanHandlesMissingAndInvalidPlans(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "no subscription", status: http.StatusOK, body: `{"code":200,"data":[]}`},
		{name: "only past subscription", status: http.StatusOK, body: `{"code":200,"data":[{"inCurrentPeriod":false}]}`},
		{name: "missing data", status: http.StatusOK, body: `{"code":200}`, want: "缺少 data"},
		{name: "missing auto renew", status: http.StatusOK, body: `{"code":200,"data":[{"inCurrentPeriod":true,"nextRenewTime":"2027-01-19"}]}`, want: "缺少 autoRenew"},
		{name: "missing renew date", status: http.StatusOK, body: `{"code":200,"data":[{"inCurrentPeriod":true,"autoRenew":0,"nextRenewTime":null}]}`, want: "下次续费日期"},
		{name: "error envelope", status: http.StatusOK, body: `{"code":401,"success":false,"msg":"denied"}`, want: "denied"},
		{name: "http error", status: http.StatusUnauthorized, body: `{"code":401,"msg":"denied"}`, want: "HTTP 401"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan, err := getPlan(t, test.status, test.body)
			if plan != nil {
				t.Fatalf("plan = %+v", plan)
			}
			if test.want == "" {
				if err != nil {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}
