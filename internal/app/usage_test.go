package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/protocol"
)

// TestUsageCarriesGLMQuota pins the live quota section of the /usage report: a
// zai model appends the account's coding-plan windows, a failure of the quota
// endpoint stays one line, and any other provider gets no section at all.
func TestUsageCarriesGLMQuota(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	quota := `{"success":true,"code":0,"data":{"level":"pro","limits":[
		{"type":"CREDIT_LIMIT","usage":12000,"currentValue":1438,"percentage":11,"unit":3,"number":5,"nextResetTime":1766080800000}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Authorization"); key != "test-key" {
			t.Errorf("Authorization = %q, want the catalog key", key)
		}
		_, _ = w.Write([]byte(quota))
	}))
	defer srv.Close()

	writeZaiCatalog(t, root, srv.URL)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}

	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}

	for _, want := range []string{
		"quota (GLM Coding Plan pro)",
		"credits 5h: 1438/12000 (12%)",
		", resets ",
	} {
		if !strings.Contains(report.Text, want) {
			t.Fatalf("Usage() text misses %q:\n%s", want, report.Text)
		}
	}
}

// TestUsageQuotaFailureStaysOneLine keeps the session totals usable when the
// quota endpoint breaks: the failure renders as one line, not a command error.
func TestUsageQuotaFailureStaysOneLine(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	writeZaiCatalog(t, root, srv.URL)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}

	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if !strings.Contains(report.Text, "quota: unavailable") {
		t.Fatalf("Usage() text = %q, want the quota failure line", report.Text)
	}
	if !strings.Contains(report.Text, "no requests recorded yet") {
		t.Fatalf("Usage() text = %q, want the session totals section", report.Text)
	}
}

// TestUsageOfOtherProviderHasNoQuota keeps the report of a non-GLM model free
// of a quota section: the fetch is a provider-specific dialect.
func TestUsageOfOtherProviderHasNoQuota(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}

	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if strings.Contains(report.Text, "quota") {
		t.Fatalf("Usage() text = %q, want no quota section", report.Text)
	}
}

// TestUsageCarriesAdvisor pins the advisor section of the /usage report: an
// enabled advisor shows its model and running state, and the structured
// advisor field carries the same, while a disabled advisor says so with no
// model named.
func TestUsageCarriesAdvisor(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeProjectConfig(t, root, `{"advisor":{"enabled":true,"model":"demo"}}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}
	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if report.Advisor == nil || !report.Advisor.Enabled || report.Advisor.Model != "demo" || report.Advisor.State != "running" {
		t.Fatalf("Advisor = %+v, want enabled demo running", report.Advisor)
	}
	if !strings.Contains(report.Text, "Advisor") || !strings.Contains(report.Text, "running: demo") {
		t.Fatalf("Usage() text misses the advisor section:\n%s", report.Text)
	}

	offRoot := t.TempDir()
	writeProject(t, offRoot, "demo")
	off, err := app.New(app.Options{Root: offRoot})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = off.Close() }()
	raw, err = off.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}
	var offReport protocol.UsageReport
	if err := json.Unmarshal(raw, &offReport); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if offReport.Advisor == nil || offReport.Advisor.Enabled || offReport.Advisor.Model != "" {
		t.Fatalf("Advisor = %+v, want disabled with no model", offReport.Advisor)
	}
	if !strings.Contains(offReport.Text, "disabled (no model configured)") {
		t.Fatalf("Usage() text misses the disabled advisor line:\n%s", offReport.Text)
	}
}

// TestUsageCarriesAdvisorQuota pins the advisor quota: a cloud (zai) advisor
// model on a different account than the main model gets its own quota fetch,
// labelled advisor, while an advisor on the main model fetches nothing extra.
func TestUsageCarriesAdvisorQuota(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	quota := `{"success":true,"code":0,"data":{"level":"pro","limits":[
		{"type":"CREDIT_LIMIT","usage":12000,"currentValue":1438,"percentage":11,"unit":3,"number":5,"nextResetTime":1766080800000}]}}`
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(quota))
	}))
	defer srv.Close()

	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	catalog := fmt.Sprintf(`{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},{"id":"glm","provider":"zai","baseURL":%q,"apiKey":"test-key","contextWindow":4096,"maxOutput":64}]}`, srv.URL)
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	writeProjectConfig(t, root, `{"advisor":{"enabled":true,"model":"glm"}}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}
	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("quota calls = %d, want 1 advisor fetch", calls)
	}
	for _, want := range []string{"advisor quota (GLM Coding Plan pro)", "credits 5h: 1438/12000 (12%)"} {
		if !strings.Contains(report.Text, want) {
			t.Fatalf("Usage() text misses %q:\n%s", want, report.Text)
		}
	}
	if strings.Contains(report.Text, "\nquota (GLM") {
		t.Fatalf("Usage() text has a main-model quota too:\n%s", report.Text)
	}
}

// TestUsageAdvisorQuotaSameAccountSkipped pins the dedup on endpoint and key:
// two different zai ids on the same baseURL and API key share one account,
// so the advisor quota is not fetched a second time.
func TestUsageAdvisorQuotaSameAccountSkipped(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	quota := `{"success":true,"code":0,"data":{"level":"pro","limits":[
		{"type":"CREDIT_LIMIT","usage":12000,"currentValue":1438,"percentage":11,"unit":3,"number":5,"nextResetTime":1766080800000}]}}`
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(quota))
	}))
	defer srv.Close()

	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	catalog := fmt.Sprintf(`{"default":"glm","models":[{"id":"glm","provider":"zai","baseURL":%q,"apiKey":"test-key","contextWindow":4096,"maxOutput":64},{"id":"glm-advisor","provider":"zai","baseURL":%q,"apiKey":"test-key","contextWindow":4096,"maxOutput":64}]}`, srv.URL, srv.URL)
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	writeProjectConfig(t, root, `{"advisor":{"enabled":true,"model":"glm-advisor"}}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage() error = %v", err)
	}
	var report protocol.UsageReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if calls != 1 {
		t.Fatalf("quota calls = %d, want 1 fetch for the shared account", calls)
	}
	if strings.Contains(report.Text, "advisor quota") {
		t.Fatalf("Usage() text has a duplicate advisor quota:\n%s", report.Text)
	}
	if !strings.Contains(report.Text, "quota (GLM Coding Plan pro)") {
		t.Fatalf("Usage() text misses the main quota:\n%s", report.Text)
	}
}

// writeZaiCatalog replaces the fixture catalog with one zai model whose
// endpoint is the test server.
func writeZaiCatalog(t *testing.T, root, baseURL string) {
	t.Helper()

	catalog := fmt.Sprintf(`{"default":"glm","models":[{"id":"glm","provider":"zai","baseURL":%q,"apiKey":"test-key","contextWindow":4096,"maxOutput":64}]}`, baseURL)
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}
