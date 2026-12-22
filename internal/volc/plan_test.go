package volc

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientGetsCodingPlan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got := request.URL.Query().Get("Action"); got != "GetPersonalPlan" {
			t.Errorf("Action = %q", got)
		}
		if got := request.URL.Query().Get("Version"); got != "2024-01-01" {
			t.Errorf("Version = %q", got)
		}
		body, _ := io.ReadAll(request.Body)
		if string(body) != `{"Plan":"CodingPlan"}` {
			t.Errorf("body = %q", body)
		}
		if got := request.Header.Get("X-Content-Sha256"); got != sha256Hex(body) {
			t.Errorf("signed body hash = %q", got)
		}
		if request.Header.Get("Authorization") == "" {
			t.Error("missing Authorization")
		}
		fmt.Fprint(writer, `{"ResponseMetadata":{"RequestId":"req"},"Result":{"PlanType":"Pro","Status":"Running","StartTime":"2026-10-15T00:00:00+08:00","EndTime":"2027-01-15T23:59:59+08:00","AutoRenew":true}}`)
	}))
	defer server.Close()

	plan, err := NewClient(WithEndpoint(server.URL+"/")).GetCodingPlan(context.Background(), "AK", "SK")
	if err != nil {
		t.Fatalf("GetCodingPlan() error = %v", err)
	}
	want := time.Date(2027, 1, 15, 15, 59, 59, 0, time.UTC)
	if plan == nil || plan.Tier != "Pro" || plan.Status != "Running" || !plan.AutoRenew || !plan.EndAt.Equal(want) {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestClientGetCodingPlanHandlesMissingAndInvalidPlans(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "not purchased", status: http.StatusNotFound, body: `{"ResponseMetadata":{"Error":{"Code":"ResourceNotFound.Plan","Message":"none"}}}`},
		{name: "access denied", status: http.StatusForbidden, body: `{"ResponseMetadata":{"Error":{"Code":"AccessDenied","Message":"denied"}}}`, want: "AccessDenied"},
		{name: "missing result", status: http.StatusOK, body: `{"ResponseMetadata":{}}`, want: "缺少 Result"},
		{name: "missing end time", status: http.StatusOK, body: `{"Result":{"PlanType":"Lite"}}`, want: "到期时间"},
		{name: "end time without offset", status: http.StatusOK, body: `{"Result":{"EndTime":"2027-01-15T00:00:00"}}`, want: "到期时间"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(test.status)
				fmt.Fprint(writer, test.body)
			}))
			defer server.Close()
			plan, err := NewClient(WithEndpoint(server.URL+"/")).GetCodingPlan(context.Background(), "AK", "SK")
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

func TestParseISOTimeAcceptsCommonOffsets(t *testing.T) {
	want := time.Date(2027, 1, 14, 16, 0, 0, 0, time.UTC)
	for _, value := range []string{"2027-01-14T16:00:00Z", "2027-01-14T16:00:00.000Z", "2027-01-15T00:00:00+08:00", "2027-01-15T00:00:00+0800"} {
		if got, err := parseISOTime(value); err != nil || !got.Equal(want) {
			t.Errorf("parseISOTime(%q) = %v, %v", value, got, err)
		}
	}
}
