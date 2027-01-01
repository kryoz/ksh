package obs_test

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/memory/obs"
)

var metricRef = regexp.MustCompile(`agentmem_[a-z0-9_]+`)

// TestGrafanaDashboardUsesTheCatalog keeps the shipped template in step with the
// exposition: a renamed or removed metric fails here instead of silently turning
// a panel into "No data" after an upgrade.
func TestGrafanaDashboardUsesTheCatalog(t *testing.T) {
	data, err := os.ReadFile("../../../deploy/grafana/agentmem.json")
	if err != nil {
		t.Fatalf("ReadFile(dashboard): %v", err)
	}

	var dashboard struct {
		SchemaVersion int `json:"schemaVersion"`
		Templating    struct {
			List []struct {
				Name string `json:"name"`
			} `json:"list"`
		} `json:"templating"`
		Panels []struct {
			Title   string `json:"title"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(data, &dashboard); err != nil {
		t.Fatalf("Unmarshal(dashboard): %v", err)
	}
	if dashboard.SchemaVersion < 39 {
		t.Fatalf("schemaVersion = %d, too old for current Grafana", dashboard.SchemaVersion)
	}

	var hasDatasource bool
	for _, variable := range dashboard.Templating.List {
		if variable.Name == "DS_PROMETHEUS" {
			hasDatasource = true
		}
	}
	if !hasDatasource {
		t.Fatal("the dashboard has no DS_PROMETHEUS datasource variable")
	}

	catalog := catalog(t)
	checked := 0
	for _, panel := range dashboard.Panels {
		for _, target := range panel.Targets {
			for _, ref := range metricRef.FindAllString(target.Expr, -1) {
				checked++
				family, suffix := splitMetric(strings.TrimPrefix(ref, "agentmem_"))
				kind, ok := catalog[family]
				if !ok {
					t.Errorf("panel %q uses unknown metric %q", panel.Title, ref)
					continue
				}
				if suffix != "" && kind != "histogram" {
					t.Errorf("panel %q uses %q, but %s is a %s, not a histogram", panel.Title, ref, family, kind)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("the dashboard has no PromQL targets")
	}
}

func catalog(t *testing.T) map[string]string {
	t.Helper()

	recorder := obs.NewPromRecorder("demo")
	recorder.SetGauge(obs.Gauge{
		Records:       map[obs.RecordKey]int{{Tier: "notes", Type: "decision", Status: "active"}: 1},
		StaleByReason: map[string]int{"source missing": 1},
	})
	recorder.Reindexed(time.Unix(1, 0))

	var out bytes.Buffer
	if err := recorder.Write(&out); err != nil {
		t.Fatalf("Write(): %v", err)
	}

	kinds := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		if !strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.HasPrefix(fields[2], "agentmem_") {
			continue
		}
		kinds[strings.TrimPrefix(fields[2], "agentmem_")] = fields[3]
	}
	return kinds
}

func splitMetric(ref string) (string, string) {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(ref, suffix) {
			return strings.TrimSuffix(ref, suffix), suffix
		}
	}
	return ref, ""
}
