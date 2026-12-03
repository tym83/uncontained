//go:build js

package agent

import "syscall/js"

func osVersion() string {
	nav := js.Global().Get("navigator")
	if nav.IsUndefined() {
		return "js"
	}
	return nav.Get("userAgent").String()
}
