// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	_ "embed"
)

//go:embed grafana-dashboard.json
var grafanaDashboardJSON []byte

// grafanaDashboard returns the embedded dashboard JSON. A deployment needs the
// dashboard on the Grafana host; embedding it here keeps the installer a single
// binary with no extra artifact to fetch.
func grafanaDashboard() []byte {
	return grafanaDashboardJSON
}
