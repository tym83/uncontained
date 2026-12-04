package agent

// InsecureRegistries are registries the image driver reaches over plain
// HTTP.
var InsecureRegistries []string

// AndroidChrome is set from the Android app's command line.
var AndroidChrome struct {
	Version   string // major version from PackageManager; empty if Chrome is missing
	DevTools  string // host:port of the shell helper that proxies DevTools
	TokenFile string
}
