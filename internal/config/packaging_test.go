package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

// TestPackagingStarterConfig parses the starter config the dist ships, so a
// hand edit that breaks a section is caught here instead of on a stranger's
// machine. The values are the tuned ones of the author's global config with
// private endpoints and keys left out.
func TestPackagingStarterConfig(t *testing.T) {
	// t.Setenv forbids t.Parallel: clear the overrides the loaders apply.
	t.Setenv("SEARXNG_URL", "")
	t.Setenv("SEARXNG_API_KEY", "")
	t.Setenv("WEB_SEARCH_PROVIDER", "")
	t.Setenv("KSH_RESEARCH_ENABLED", "")
	t.Setenv("KSH_RESEARCH_MODE", "")

	dir := filepath.Join("..", "..", "packaging", "config")
	cfgPath := filepath.Join(dir, "config.json")

	lspCfg, err := config.LoadLSP(cfgPath)
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if !lspCfg.Enabled || lspCfg.MaxPerFile != 40 {
		t.Fatalf("lsp = enabled %v maxPerFile %d, want enabled and 40", lspCfg.Enabled, lspCfg.MaxPerFile)
	}
	if _, ok := lspCfg.Servers["go"]; !ok {
		t.Fatal("lsp servers has no go entry")
	}

	memCfg, err := config.LoadMemory(cfgPath)
	if err != nil {
		t.Fatalf("LoadMemory() error = %v", err)
	}
	if !memCfg.Enabled || !memCfg.Embeddings.Enabled {
		t.Fatal("memory or its embeddings are off, want both on")
	}
	if memCfg.Embeddings.Timeout.Milliseconds() != 10000 {
		t.Fatalf("embeddings timeout = %v, want 10s", memCfg.Embeddings.Timeout)
	}
	if memCfg.Consolidate.TriggerInboxSize != 7 {
		t.Fatalf("consolidate triggerInboxSize = %d, want 7", memCfg.Consolidate.TriggerInboxSize)
	}

	webCfg, err := config.LoadWeb(cfgPath)
	if err != nil {
		t.Fatalf("LoadWeb() error = %v", err)
	}
	if !webCfg.Enabled || webCfg.MaxResults != 5 || webCfg.BaseURL != "" {
		t.Fatalf("web = enabled %v maxResults %d baseURL %q, want enabled, 5 and no backend", webCfg.Enabled, webCfg.MaxResults, webCfg.BaseURL)
	}

	researchCfg, err := config.LoadResearch(cfgPath)
	if err != nil {
		t.Fatalf("LoadResearch() error = %v", err)
	}
	if !researchCfg.Enabled || researchCfg.TimeoutMs != 600000 || researchCfg.ReportMaxChars != 65000 {
		t.Fatalf("research = enabled %v timeoutMs %d reportMaxChars %d, want enabled, 600000 and 65000",
			researchCfg.Enabled, researchCfg.TimeoutMs, researchCfg.ReportMaxChars)
	}

	advisorCfg, err := config.LoadAdvisor(cfgPath)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if advisorCfg.Model != "local" || advisorCfg.ReasoningEffort != "high" || advisorCfg.Enabled || advisorCfg.ReviewInterval != 5 {
		t.Fatalf("advisor = model %q effort %q enabled %v, want local/high and off", advisorCfg.Model, advisorCfg.ReasoningEffort, advisorCfg.Enabled)
	}

	catalog, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}
	def, ok := catalog.Default()
	if !ok || def.ID != "local" {
		t.Fatalf("catalog default = %q ok %v, want local", def.ID, ok)
	}
	if _, ok := catalog.Get("api"); !ok {
		t.Fatal("catalog has no api entry")
	}

	for _, name := range []string{"config.json", "models.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("ReadFile(%s) error = %v", name, err)
		}
		for _, leak := range []string{"home.vpn", "lamodatech", "api.deepseek.com", "api.z.ai", "sk-"} {
			if strings.Contains(string(data), leak) {
				t.Errorf("%s carries a private endpoint or key %q", name, leak)
			}
		}
	}
}
