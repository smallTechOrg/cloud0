package httpapi

import "github.com/smallTechOrg/cloud0/internal/alerting"

// AlertsDeps is everything the /alerts and /budgets handlers need. main builds
// it with the read-only GCP clients always. Writes never reach GCP: Apply opens
// a pull request on the Terraform infra repo, so Writable is true only when the
// GitHub App (CLOUD0_IAC_REPO, CLOUD0_GITHUB_APP_*) is configured. Nil Alerts
// means the endpoints answer 503 alerts_not_configured.
type AlertsDeps struct {
	Writable    bool
	Builder     alerting.Builder
	Policies    alerting.PolicyClient
	Channels    alerting.ChannelClient
	Uptime      alerting.UptimeClient
	Incidents   alerting.IncidentClient
	Snoozes     alerting.SnoozeClient
	Budgets     alerting.BudgetClient
	Engine      alerting.Engine
	Router      alerting.Router
	Coverage    alerting.CoverageProvider
	History     alerting.HistoryProvider
	Suggestions alerting.SuggestionProvider
	// Changes tracks cloud0's pull requests on the infra repo (nil when the
	// GitHub App is not configured: GET /alerts/changes says what to set).
	Changes alerting.ChangesProvider
}
