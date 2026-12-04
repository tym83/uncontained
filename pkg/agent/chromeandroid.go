//go:build !js

package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Chrome on Android. The agent cannot start Chrome itself or reach its
// DevTools socket (localabstract:chrome_devtools_remote accepts only the
// shell user, root and Chrome), so the app helps in two ways:
//
//   - it opens pages: the agent writes "@uncontained open-url <url>" lines
//     to stdout and the app's service sends VIEW intents to Chrome;
//   - a helper it started as the shell user over Wireless debugging proxies
//     the DevTools socket to a loopback port, guarded by a token.
//
// Without the helper (after a reboot, until the user re-pairs) the phone is
// a restore-only target: tabs arrive, no checkpoint leaves.

// ConditionChromeDevTools reports whether the helper is reachable.
const ConditionChromeDevTools = "ChromeDevTools"

var stdoutMu sync.Mutex

// appCommand asks the Android app to do something the agent cannot.
func appCommand(verb, arg string) {
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	fmt.Fprintf(os.Stdout, "@uncontained %s %s\n", verb, arg)
}

// devtoolsDial connects to the helper and passes the token. It returns
// errNoChrome when the helper runs but Chrome's socket is not there.
var errNoChrome = errors.New("the helper runs, but Chrome is not running")

func devtoolsDial(ctx context.Context) (net.Conn, error) {
	if AndroidChrome.DevTools == "" {
		return nil, errors.New("no helper configured")
	}
	tok, err := os.ReadFile(AndroidChrome.TokenFile)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", AndroidChrome.DevTools)
	if err != nil {
		return nil, err
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write(append([]byte(strings.TrimSpace(string(tok))), '\n')); err != nil {
		c.Close()
		return nil, err
	}
	line, err := bufio.NewReader(&oneByte{c}).ReadString('\n')
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("helper: %w", err)
	}
	line = strings.TrimSpace(line)
	switch {
	case line == "OK":
		_ = c.SetDeadline(time.Time{})
		return c, nil
	case strings.HasPrefix(line, "NOCHROME"):
		c.Close()
		if why := strings.TrimSpace(strings.TrimPrefix(line, "NOCHROME")); why != "" {
			return nil, fmt.Errorf("%w (%s)", errNoChrome, why)
		}
		return nil, errNoChrome
	}
	c.Close()
	return nil, fmt.Errorf("helper answered %q", line)
}

// oneByte reads one byte at a time so that the status line is consumed
// without swallowing what Chrome sends after it.
type oneByte struct{ c net.Conn }

func (o *oneByte) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return o.c.Read(p)
}

var helperState struct {
	sync.Mutex
	at  time.Time
	err error
}

// helperErr probes the helper at most every 10 seconds; nil means it runs
// (Chrome itself may be stopped).
func helperErr() error {
	helperState.Lock()
	defer helperState.Unlock()
	if time.Since(helperState.at) < 10*time.Second {
		return helperState.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := devtoolsDial(ctx)
	if c != nil {
		c.Close()
	}
	if errors.Is(err, errNoChrome) {
		err = nil
	}
	helperState.at, helperState.err = time.Now(), err
	return err
}

func androidChromeCapabilities() []string {
	if AndroidChrome.Version == "" {
		return nil
	}
	c := "app:google-chrome@" + AndroidChrome.Version
	if helperErr() != nil {
		c += ";restore-only"
	}
	return []string{c}
}

func androidChromeConditions() []api.Condition {
	if AndroidChrome.Version == "" {
		return nil
	}
	if err := helperErr(); err != nil {
		return []api.Condition{{Type: ConditionChromeDevTools, Status: "False", Reason: "HelperNotRunning",
			Message:            "the Chrome DevTools helper is not running (" + err.Error() + "); re-pair in the app. Until then tabs can be restored here but not saved.",
			LastTransitionTime: now()}}
	}
	return []api.Condition{{Type: ConditionChromeDevTools, Status: "True", Reason: "HelperRunning",
		Message: "tabs are read over DevTools through the shell helper", LastTransitionTime: now()}}
}

func devtoolsClient() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return devtoolsDial(ctx) },
		DisableKeepAlives: true,
	}}
}

func startAndroidChrome(s *supervisor, spec api.RunSpec, restore []byte) (process, error) {
	if AndroidChrome.Version == "" {
		return nil, errors.New("Chrome is not installed on this phone")
	}
	var pages []string
	var tabs chromeState
	if len(restore) > 0 && json.Unmarshal(restore, &tabs) == nil && len(tabs.Tabs) > 0 {
		for _, t := range tabs.Tabs {
			pages = append(pages, t.URL)
		}
		fmt.Fprintf(s.out, "restoring %d tabs saved on %s (%s)\n", len(tabs.Tabs), tabs.Machine, tabs.OS)
	} else {
		for _, a := range spec.App.Args {
			if !strings.HasPrefix(a, "-") {
				pages = append(pages, a)
			}
		}
	}
	for _, pg := range pages {
		if u, err := url.Parse(pg); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			appCommand("open-url", pg)
			fmt.Fprintf(s.out, "opened %s\n", pg)
			time.Sleep(700 * time.Millisecond)
		}
	}
	if err := helperErr(); err != nil {
		fmt.Fprintf(s.out, "no checkpoints from this phone: %v\n", err)
	}
	return &androidChrome{done: make(chan struct{}), machine: s.a.o.Name, os: s.a.info.OS, out: s.out}, nil
}

// androidChrome stands for the user's Chrome: the agent does not own its
// process, so the Run lasts until it is stopped or moved.
type androidChrome struct {
	done        chan struct{}
	once        sync.Once
	machine, os string
	out         io.Writer

	mu      sync.Mutex
	last    []byte
	lastErr string
}

func (p *androidChrome) PID() int { return 0 }
func (p *androidChrome) Wait() (int, error) {
	<-p.done
	return 0, nil
}

// Checkpoint reads the tabs through the helper; without it there is none.
func (p *androidChrome) Checkpoint() ([]byte, error) {
	b, err := cdpTabs(devtoolsClient(), "http://127.0.0.1", p.machine, p.os)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.last = b
		if p.lastErr != "" {
			fmt.Fprintln(p.out, "reading tabs again")
			p.lastErr = ""
		}
	} else if err.Error() != p.lastErr {
		// Report each new reason once in the Run's output.
		p.lastErr = err.Error()
		fmt.Fprintf(p.out, "cannot read tabs: %v\n", err)
	}
	return p.last, nil
}

// Stop saves the tabs; Chrome stays open, as it is the user's browser.
func (p *androidChrome) Stop() {
	_, _ = p.Checkpoint()
	p.once.Do(func() { close(p.done) })
}
