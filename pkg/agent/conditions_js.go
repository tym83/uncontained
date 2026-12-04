//go:build js

package agent

import api "github.com/tym83/uncontained/pkg/api/v1alpha1"

func extraConditions() []api.Condition { return nil }
