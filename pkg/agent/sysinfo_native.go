//go:build !js

package agent

import (
	"bufio"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func out(name string, args ...string) string {
	b, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func osVersion() string {
	switch runtime.GOOS {
	case "linux":
		pretty := ""
		if f, err := os.Open("/etc/os-release"); err == nil {
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
					pretty = strings.Trim(v, `"`)
				}
			}
			f.Close()
		}
		k := out("uname", "-r")
		if pretty == "" {
			return "Linux " + k
		}
		return pretty + ", Linux " + k
	case "android":
		return "Android " + out("getprop", "ro.build.version.release") + ", " + out("getprop", "ro.product.model")
	case "darwin":
		return out("sw_vers", "-productName") + " " + out("sw_vers", "-productVersion") + " (" + out("sw_vers", "-buildVersion") + ")"
	case "illumos", "solaris":
		return out("uname", "-srv")
	case "windows":
		return strings.TrimSpace(out("cmd", "/c", "ver"))
	case "plan9":
		v, _ := os.ReadFile("/dev/osversion")
		return "Plan 9 " + strings.TrimSpace(string(v))
	default:
		return out("uname", "-sr")
	}
}
