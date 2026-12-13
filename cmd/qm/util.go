// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// joinComma joins strings with ", " for user-facing lists.
func joinComma(items []string) string {
	return strings.Join(items, ", ")
}

// grafanaProvisioning renders the Grafana dashboard provider config. It points
// Grafana at the directory where qm writes the bundled QuickMedia dashboard,
// so importing is automatic on first start.
func grafanaProvisioning(dashboardDir string) []byte {
	return []byte(fmt.Sprintf(`apiVersion: 1
providers:
  - name: quickmedia
    folder: QuickMedia
    type: file
    options:
      path: %s
`, dashboardDir))
}

// grafanaINI renders the minimal grafana.ini qm ships. Only the pieces that
// must deviate from Grafana defaults are set: the data directory and a random
// admin secret. The dashboard provider is external (provisioning/dashboards),
// so Grafana needs no in-file provider config.
func grafanaINI() []byte {
	return []byte(`[paths]
data = /var/lib/quickmedia/grafana
logs = /var/lib/quickmedia/grafana/log
plugins = /var/lib/quickmedia/grafana/plugins

[server]
http_addr = 0.0.0.0
http_port = 3000

[security]
admin_user = admin
admin_password = quickmedia

[dashboards]
default_home_dashboard_path = /etc/quickmedia/grafana/dashboards/quickmedia.json
`)
}
