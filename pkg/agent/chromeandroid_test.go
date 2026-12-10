//go:build !js

package agent

import "testing"

func TestHasTab(t *testing.T) {
	tabs := []chromeTab{
		{URL: "https://kubernetes.io/docs/concepts/architecture/"},
		{URL: "https://github.com/tym83/uncontained"},
		{URL: "https://cozystack.io/en/"},
	}
	for page, want := range map[string]bool{
		"https://kubernetes.io/docs/concepts/architecture": true,  // no trailing slash
		"https://github.com/tym83/uncontained/":            true,  // trailing slash
		"https://cozystack.io/":                            true,  // the site root, redirected within the site
		"https://go.dev/":                                  false, // no tab
		"https://github.com/tym83/other":                   false, // same host, other page
	} {
		if got := hasTab(tabs, page); got != want {
			t.Errorf("hasTab(%q) = %v, want %v", page, got, want)
		}
	}
}
