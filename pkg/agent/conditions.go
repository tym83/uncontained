//go:build !js

package agent

import api "github.com/tym83/uncontained/pkg/api/v1alpha1"

// extraConditions are Machine conditions besides Ready that drivers report.
func extraConditions() []api.Condition { return androidChromeConditions() }
