// Package deploy carries the CRDs and RBAC so that the apiserver binary can
// install them on start.
package deploy

import "embed"

//go:embed crds/*.yaml
var CRDs embed.FS
