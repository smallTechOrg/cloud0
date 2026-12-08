package httpapi

// registerAlertRoutes wires the Alerts endpoints of spec/api.md. Read-only
// endpoints live in alerts_read.go, preview/apply/adopt in alerts_write.go,
// and the direct snooze writes (the one exception to "changes are pull
// requests on the infra repo") in alerts_snooze.go.
func (d Deps) registerAlertRoutes(r *router) {
	d.registerAlertsRead(r)
	d.registerAlertsWrite(r)
	d.registerAlertsSnooze(r)
}
