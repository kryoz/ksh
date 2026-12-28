package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCodexResponsesURL(t *testing.T) {
	t.Parallel()
	tests := []struct{ base, want string }{
		{"", "https://chatgpt.com/backend-api/codex/responses"},
		{"https://chatgpt.com/backend-api", "https://chatgpt.com/backend-api/codex/responses"},
		{"https://chatgpt.com/backend-api/", "https://chatgpt.com/backend-api/codex/responses"},
		{"https://chatgpt.com/backend-api/codex", "https://chatgpt.com/backend-api/codex/responses"},
		{"https://chatgpt.com/backend-api/codex/responses", "https://chatgpt.com/backend-api/codex/responses"},
		{"https://api.openai.com/v1", "https://api.openai.com/v1/responses"},
		{"https://proxy.example.com/backend-api", "https://proxy.example.com/backend-api/codex/responses"},
	}
	for _, tc := range tests {
		if got := codexResponsesURL(tc.base); got != tc.want {
			t.Errorf("codexResponsesURL(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}

func TestNormalizeCodexBaseURL(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"", codexDefaultBaseURL},
		{"https://chatgpt.com/backend-api/codex/responses", "https://chatgpt.com/backend-api"},
		{"https://chat.openai.com/backend-api", "https://chat.openai.com/backend-api"},
		{"https://api.openai.com/v1", codexDefaultBaseURL},
		{"http://127.0.0.1:9999", "http://127.0.0.1:9999"},
		{"not a url", codexDefaultBaseURL},
	}
	for _, tc := range tests {
		if got := normalizeCodexBaseURL(tc.in); got != tc.want {
			t.Errorf("normalizeCodexBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseCodexQuota(t *testing.T) {
	t.Parallel()
	resetAt := time.Now().Add(5 * time.Hour).Unix()
	body := `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_at":` + itoa(resetAt) + `},"secondary_window":{"used_percent":7,"limit_window_seconds":604800,"reset_after_seconds":3600}},"additional_rate_limits":[{"limit_name":"codex","rate_limit":{"primary_window":{"used_percent":10,"limit_window_seconds":18000}}}],"credits":{"has_credits":true,"balance":25}}`
	report, err := parseCodexQuota([]byte(body))
	if err != nil {
		t.Fatalf("parseCodexQuota() error = %v", err)
	}
	if report.Plan != "pro" {
		t.Errorf("Plan = %q, want pro", report.Plan)
	}
	if len(report.Limits) != 4 {
		t.Fatalf("Limits = %d, want 4 (plan 5h, plan 7d, codex 5h, credits)", len(report.Limits))
	}
	primary := report.Limits[0]
	if primary.Kind != "requests" || primary.Label != "plan 5h" || primary.Percent != 42 {
		t.Errorf("primary = %+v, want requests plan 5h 42%%", primary)
	}
	if primary.ResetsAt.Unix() != resetAt {
		t.Errorf("primary reset = %v, want %v", primary.ResetsAt, resetAt)
	}
	secondary := report.Limits[1]
	if secondary.Label != "plan 7d" || secondary.Percent != 7 {
		t.Errorf("secondary = %+v, want plan 7d 7%%", secondary)
	}
	if secondary.ResetsAt.Before(time.Now().Add(3590 * time.Second)) {
		t.Errorf("secondary reset = %v, want about an hour out", secondary.ResetsAt)
	}
	if report.Limits[2].Label != "codex 5h" {
		t.Errorf("additional label = %q, want codex 5h", report.Limits[2].Label)
	}
	if report.Limits[3].Kind != "credits" || report.Limits[3].Used != 25 {
		t.Errorf("credits = %+v, want credits used 25", report.Limits[3])
	}
}

func itoa(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestCodexQuotaFetch(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wham/usage" {
			t.Errorf("path = %s, want /wham/usage", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"plan_type":"free","rate_limit":{"primary_window":{"used_percent":10,"limit_window_seconds":18000}}}`))
	}))
	defer server.Close()
	report, err := codexQuota(context.Background(), Model{Provider: "openai-codex", BaseURL: server.URL, APIKey: "test-key"}, http.DefaultClient, "")
	if err != nil {
		t.Fatalf("codexQuota() error = %v", err)
	}
	if len(report.Limits) != 1 || report.Limits[0].Percent != 10 {
		t.Fatalf("Limits = %+v, want one 10%% window", report.Limits)
	}
}

func TestDecodeCodexJWT(t *testing.T) {
	t.Parallel()
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acct_1","chatgpt_plan_type":"PRO"},"https://api.openai.com/profile":{"email":"User@Example.com"}}`))
	token := "header." + payload + ".sig"
	claims := decodeCodexJWT(token)
	if claims == nil {
		t.Fatal("decodeCodexJWT() = nil")
	}
	if claims.AccountID != "acct_1" || claims.Email != "user@example.com" || claims.PlanType != "pro" {
		t.Errorf("claims = %+v, want acct_1 / user@example.com / pro", claims)
	}
	if decodeCodexJWT("not-a-jwt") != nil {
		t.Error("decodeCodexJWT(not-a-jwt) != nil")
	}
	if codexAccountID(token) != "acct_1" {
		t.Errorf("codexAccountID() = %q, want acct_1", codexAccountID(token))
	}
}

func TestCodexAuthSaveLoad(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "codex-auth.json")
	auth := &CodexAuth{AccessToken: "a", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour).Unix(), AccountID: "acct_1"}
	if err := saveCodexAuth(path, auth); err != nil {
		t.Fatalf("saveCodexAuth() error = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 0600", info.Mode().Perm())
	}
	loaded, err := loadCodexAuth(path)
	if err != nil {
		t.Fatalf("loadCodexAuth() error = %v", err)
	}
	if loaded.AccessToken != "a" || loaded.RefreshToken != "r" || loaded.AccountID != "acct_1" {
		t.Errorf("loaded = %+v", loaded)
	}
	if _, err := loadCodexAuth(filepath.Join(t.TempDir(), "missing.json")); err != nil {
		t.Errorf("missing auth should load nil, got %v", err)
	}
}

func TestResolveCodexTokenWithAPIKey(t *testing.T) {
	t.Parallel()
	token, account, err := resolveCodexToken(context.Background(), Model{APIKey: "plain-key"}, http.DefaultClient, "")
	if err != nil {
		t.Fatalf("resolveCodexToken() error = %v", err)
	}
	if token != "plain-key" || account != "" {
		t.Errorf("token = %q account = %q", token, account)
	}
	if _, _, err := resolveCodexToken(context.Background(), Model{}, http.DefaultClient, ""); err == nil {
		t.Error("no key and no auth file should error")
	}
}
