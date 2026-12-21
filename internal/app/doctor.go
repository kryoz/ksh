package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kryoz/ksh/internal/deps"
)

// Doctor answers the /doctor command: the external programs the harness calls on
// this machine, and the install of the ones it lacks. The report is pre-rendered
// text, the shape every machine report in ksh has: a client shows the machine it
// runs on without probing it, and the fix runs where the server runs.
func (a *App) Doctor(ctx context.Context, action string) (json.RawMessage, error) {
	proj := a.current()
	options, err := deps.OptionsFromConfig(proj.globalDir, proj.projectDir)
	if err != nil {
		return nil, err
	}
	checker := deps.New(deps.Detect(), options)

	var text string
	switch action {
	case "", "show":
		text = checker.Report(ctx)
	case "fix":
		text = checker.Fix(ctx)
	case "help":
		text = deps.Usage()
	default:
		return nil, fmt.Errorf("unknown doctor action %q", action)
	}

	raw, err := json.Marshal(map[string]string{"action": action, "text": text})
	if err != nil {
		return nil, fmt.Errorf("encoding doctor report: %w", err)
	}

	return raw, nil
}
