package drift

import "github.com/Sahaj-Tech-ltd/overkill/internal/journal"

// AlertNewDivergences writes each divergence the report marks New to the
// alert store in alertDir (OVERKILL_HOME/alerts) as an intent_drift alert,
// then records them in store so the next check does not alert them again.
// It returns how many alerts were written.
func AlertNewDivergences(alertDir string, store *IntentStore, report *IntentReport, sessionID string) (int, error) {
	if report == nil {
		return 0, nil
	}
	var fresh []Divergence
	for _, d := range report.Divergences {
		if d.New {
			fresh = append(fresh, d)
		}
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	alerts := journal.NewAlertStore(alertDir)
	defer alerts.Close()
	if err := alerts.Load(); err != nil {
		return 0, err
	}
	fps := make([]string, 0, len(fresh))
	var createErr error
	for _, d := range fresh {
		if createErr = alerts.Create(journal.AlertIntentDrift, d.Message, sessionID); createErr != nil {
			break
		}
		fps = append(fps, d.Fingerprint)
	}
	if store != nil {
		if err := store.MarkAlerted(report.Workspace, fps); err != nil && createErr == nil {
			createErr = err
		}
	}
	for i := range report.Divergences {
		for _, fp := range fps {
			if report.Divergences[i].Fingerprint == fp {
				report.Divergences[i].New = false
			}
		}
	}
	return len(fps), createErr
}
