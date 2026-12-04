package agent

// InsecureRegistries are registries the image driver reaches over plain
// HTTP.
var InsecureRegistries []string

// AndroidChrome is set from the Android app's command line.
var AndroidChrome struct {
	Version     string // major version from PackageManager; empty if Chrome is missing
	ADBKeyDir   string // directory with the key paired with Wireless debugging
	ADBPortFile string // file with the current Wireless debugging port, written by the app
}
