package provider_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/provider"
)

// TestQuotaSupported pins the provider gate: a provider answers /usage only
// when the harness knows how to read its quota.
func TestQuotaSupported(t *testing.T) {
	t.Parallel()

	tests := []struct {
		provider string
		want     bool
	}{
		{provider: "zai", want: true},
		{provider: "openai-codex", want: true},
		{provider: "openai", want: false},
		{provider: "fake", want: false},
		{provider: "", want: false},
	}

	for _, tc := range tests {
		if got := provider.QuotaSupported(provider.Model{Provider: tc.provider}); got != tc.want {
			t.Errorf("QuotaSupported(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

// TestQuotaFetch runs one answer through the fetch and pins the parse of the
// Z.AI envelope: the windows, their units, the exact percentage and the
// failure voices of an account without a coding plan.
func TestQuotaFetch(t *testing.T) {
	t.Parallel()

	const resetSeconds = int64(1766080800)

	tests := []struct {
		name     string
		status   int
		body     string
		wantErr  string
		check    func(t *testing.T, report *provider.QuotaReport)
		checkKey string
	}{
		{
			name:   "credit, token and request windows",
			status: http.StatusOK,
			body: `{"success":true,"code":0,"data":{"level":"pro","limits":[
				{"type":"CREDIT_LIMIT","usage":12000,"currentValue":1438,"percentage":11,"unit":3,"number":5,"nextResetTime":1766080800000},
				{"type":"TOKENS_LIMIT","usage":100000000,"currentValue":4200000,"unit":4,"number":7},
				{"type":"TIME_LIMIT","usage":200,"currentValue":31,"unit":6}
			]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				if report.Plan != "pro" {
					t.Fatalf("Plan = %q, want pro", report.Plan)
				}
				if len(report.Limits) != 3 {
					t.Fatalf("Limits = %d windows, want 3", len(report.Limits))
				}
				credit := report.Limits[0]
				if credit.Kind != "credits" || credit.Label != "5h" {
					t.Fatalf("credit window = %s %s, want credits 5h", credit.Kind, credit.Label)
				}
				if credit.Used != 1438 || credit.Limit != 12000 {
					t.Fatalf("credit numbers = %v/%v, want 1438/12000", credit.Used, credit.Limit)
				}
				// The endpoint's rounded 11 loses against the exact ratio.
				if credit.Percent < 11.97 || credit.Percent > 11.99 {
					t.Fatalf("credit percent = %v, want about 11.98", credit.Percent)
				}
				if !credit.ResetsAt.Equal(time.Unix(resetSeconds, 0)) {
					t.Fatalf("credit reset = %v, want %v", credit.ResetsAt, time.Unix(resetSeconds, 0))
				}
				tokens := report.Limits[1]
				if tokens.Kind != "tokens" || tokens.Label != "7d" {
					t.Fatalf("token window = %s %s, want tokens 7d", tokens.Kind, tokens.Label)
				}
				requests := report.Limits[2]
				if requests.Kind != "requests" || requests.Label != "weekly" {
					t.Fatalf("request window = %s %s, want requests weekly", requests.Kind, requests.Label)
				}
			},
		},
		{
			name:   "zread feature limit is its own kind",
			status: http.StatusOK,
			body: `{"success":true,"code":0,"data":{"limits":[
				{"type":"TIME_LIMIT","usage":100,"currentValue":12,"unit":3,"usageDetails":[
					{"modelCode":"search-prime"},{"modelCode":"web-reader"},{"modelCode":"zread"}]}
			]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				if len(report.Limits) != 1 || report.Limits[0].Kind != "zread requests" {
					t.Fatalf("Limits = %+v, want one zread requests window", report.Limits)
				}
			},
		},
		{
			name:   "percentage overshoot clamps",
			status: http.StatusOK,
			body:   `{"success":true,"code":0,"data":{"limits":[{"type":"CREDIT_LIMIT","percentage":150,"unit":3}]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				if report.Limits[0].Percent != 100 {
					t.Fatalf("Percent = %v, want clamped 100", report.Limits[0].Percent)
				}
			},
		},
		{
			name:   "percentage-only row",
			status: http.StatusOK,
			body:   `{"success":true,"code":0,"data":{"limits":[{"type":"CREDIT_LIMIT","percentage":42,"unit":5}]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				window := report.Limits[0]
				if window.Used != -1 || window.Limit != -1 {
					t.Fatalf("numbers = %v/%v, want unknown", window.Used, window.Limit)
				}
				if window.Percent != 42 || window.Label != "monthly" {
					t.Fatalf("window = %v %q, want 42 monthly", window.Percent, window.Label)
				}
			},
		},
		{
			name:   "reset time in seconds",
			status: http.StatusOK,
			body:   `{"success":true,"code":0,"data":{"limits":[{"type":"CREDIT_LIMIT","usage":100,"currentValue":1,"nextResetTime":1766080800}]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				if !report.Limits[0].ResetsAt.Equal(time.Unix(resetSeconds, 0)) {
					t.Fatalf("reset = %v, want %v", report.Limits[0].ResetsAt, time.Unix(resetSeconds, 0))
				}
			},
		},
		{
			name:   "row without a type is dropped",
			status: http.StatusOK,
			body:   `{"success":true,"code":0,"data":{"limits":[{"usage":100,"currentValue":1},{"type":"CREDIT_LIMIT","usage":100,"currentValue":1}]}}`,
			check: func(t *testing.T, report *provider.QuotaReport) {
				t.Helper()
				if len(report.Limits) != 1 {
					t.Fatalf("Limits = %+v, want only the typed window kept", report.Limits)
				}
			},
		},
		{
			name:    "account without a coding plan",
			status:  http.StatusOK,
			body:    `{"success":false,"code":500,"msg":"当前用户不存在coding plan"}`,
			wantErr: "account has no GLM Coding Plan",
		},
		{
			name:    "refused answer",
			status:  http.StatusOK,
			body:    `{"success":false,"code":401,"msg":"unauthorized"}`,
			wantErr: "quota endpoint refused: code 401, unauthorized",
		},
		{
			name:    "http failure",
			status:  http.StatusInternalServerError,
			body:    "boom",
			wantErr: "quota endpoint returned 500",
		},
		{
			name:    "no windows",
			status:  http.StatusOK,
			body:    `{"success":true,"code":0,"data":{"limits":[]}}`,
			wantErr: "carries no windows",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/monitor/usage/quota/limit" {
					t.Errorf("path = %q, want the quota endpoint", r.URL.Path)
				}
				if key := r.Header.Get("Authorization"); key != "secret-key" {
					t.Errorf("Authorization = %q, want the raw key without a Bearer prefix", key)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			model := provider.Model{ID: "glm", Provider: "zai", BaseURL: srv.URL + "/api/coding/paas/v4", APIKey: "secret-key"}
			report, err := provider.Quota(context.Background(), model)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Quota() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Quota() error = %v", err)
			}
			tc.check(t, report)
		})
	}
}

// TestQuotaWithoutKey refuses a model whose catalog entry carries no key: the
// fetch would be a pointless request.
func TestQuotaWithoutKey(t *testing.T) {
	t.Parallel()

	_, err := provider.Quota(context.Background(), provider.Model{Provider: "zai"})
	if err == nil || !strings.Contains(err.Error(), "no API key") {
		t.Fatalf("Quota() error = %v, want the missing key refusal", err)
	}
}
