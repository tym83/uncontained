//go:build !js

package agent

import (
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

	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/tym83/uncontained/pkg/adb"
	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// Chrome on Android. The agent cannot start Chrome itself or reach its
// DevTools socket: localabstract:chrome_devtools_remote is open to the shell
// user, root and Chrome, and SELinux lets only adbd connect to an app's
// socket. So the app helps in two ways:
//
//   - it opens pages: the agent writes "@uncontained open-url <url>" lines
//     to stdout and the app's service sends VIEW intents to Chrome;
//   - it pairs once with Wireless debugging, and the agent asks adbd over
//     that connection to open the DevTools socket for it (pkg/adb), the
//     way "adb forward" does.
//
// Without Wireless debugging (after a reboot, until the user turns it on and
// re-pairs) the phone is a restore-only target: tabs arrive, no checkpoint
// leaves.

// ConditionChromeDevTools reports whether the DevTools socket is reachable.
const ConditionChromeDevTools = "ChromeDevTools"

var stdoutMu sync.Mutex

// appCommand asks the Android app to do something the agent cannot.
func appCommand(verb, arg string) {
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	fmt.Fprintf(os.Stdout, "@uncontained %s %s\n", verb, arg)
}

// errNoChrome means adbd is reachable but Chrome's socket is not there.
var errNoChrome = errors.New("Chrome is not running")

// adbConn is the agent's one connection to adbd, kept open between
// requests and opened again when it breaks or the port changes.
var adbConn struct {
	sync.Mutex
	key  *adb.Key
	addr string
	c    *adb.Conn
}

func adbConnection() (*adb.Conn, error) {
	if AndroidChrome.ADBKeyDir == "" || AndroidChrome.ADBPortFile == "" {
		return nil, errors.New("Wireless debugging is not set up")
	}
	raw, err := os.ReadFile(AndroidChrome.ADBPortFile)
	if err != nil {
		return nil, errors.New("Wireless debugging is off or not paired")
	}
	addr := net.JoinHostPort("127.0.0.1", strings.TrimSpace(string(raw)))
	adbConn.Lock()
	defer adbConn.Unlock()
	if adbConn.c != nil {
		select {
		case <-adbConn.c.Done():
			adbConn.c = nil
		default:
			if adbConn.addr == addr {
				return adbConn.c, nil
			}
			adbConn.c.Close()
			adbConn.c = nil
		}
	}
	if adbConn.key == nil {
		if adbConn.key, err = adb.LoadOrCreateKey(AndroidChrome.ADBKeyDir); err != nil {
			return nil, err
		}
	}
	c, err := adb.Dial(addr, adbConn.key)
	if err != nil {
		return nil, fmt.Errorf("Wireless debugging: %w", err)
	}
	adbConn.c, adbConn.addr = c, addr
	return c, nil
}

// devtoolsDial opens Chrome's DevTools socket through adbd.
func devtoolsDial(ctx context.Context) (net.Conn, error) {
	c, err := adbConnection()
	if err != nil {
		return nil, err
	}
	s, err := c.Open("localabstract:chrome_devtools_remote")
	if err != nil {
		select {
		case <-c.Done():
			return nil, fmt.Errorf("Wireless debugging: %v", c.Err())
		default:
		}
		return nil, fmt.Errorf("%w (%v)", errNoChrome, err)
	}
	return s, nil
}

var helperState struct {
	sync.Mutex
	at  time.Time
	err error
}

// helperErr checks at most every 30 seconds whether adbd can be reached
// over Wireless debugging; nil means it can (Chrome itself may be closed).
func helperErr() error {
	return helperErrContext(context.Background())
}

// helperErrContext is helperErr within ctx.
func helperErrContext(ctx context.Context) error {
	helperState.Lock()
	defer helperState.Unlock()
	if time.Since(helperState.at) < 30*time.Second {
		return helperState.err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
		return []api.Condition{{Type: ConditionChromeDevTools, Status: "False", Reason: "WirelessDebuggingUnavailable",
			Message:            "the Chrome DevTools helper is not running (" + err.Error() + "); re-pair in the app. Until then tabs can be restored here but not saved.",
			LastTransitionTime: now()}}
	}
	return []api.Condition{{Type: ConditionChromeDevTools, Status: "True", Reason: "WirelessDebugging",
		Message: "tabs are read over DevTools through adbd (Wireless debugging)", LastTransitionTime: now()}}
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
	var valid []string
	for _, pg := range pages {
		if u, err := url.Parse(pg); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			valid = append(valid, pg)
		}
	}
	pages = valid
	openAndroidTabs(context.Background(), s.out, pages, "opened %s\n")
	if helperErr() == nil {
		ensureAndroidTabs(s.out, pages)
	}
	if err := helperErr(); err != nil {
		fmt.Fprintf(s.out, "no checkpoints from this phone: %v\n", err)
	}
	return &androidChrome{done: make(chan struct{}), machine: s.a.o.Name, os: s.a.info.OS, out: s.out, opened: pages, started: time.Now()}, nil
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
	leaving bool
	stopped bool
	opened  []string // pages this Run opened, closed too when it leaves
	started time.Time
}

// Leaving marks that the tabs move away: Stop closes them after saving.
func (p *androidChrome) Leaving() {
	p.mu.Lock()
	p.leaving = true
	p.mu.Unlock()
}

func (p *androidChrome) PID() int { return 0 }
func (p *androidChrome) Wait() (int, error) {
	<-p.done
	return 0, nil
}

// Checkpoint reads the tabs through the helper; without it there is none.
func (p *androidChrome) Checkpoint() ([]byte, error) {
	p.mu.Lock()
	if p.stopped {
		// The final state was saved by Stop; the tabs may be closed since.
		defer p.mu.Unlock()
		return p.last, nil
	}
	p.mu.Unlock()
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

// Stop saves the tabs. Chrome stays open, as it is the user's browser;
// when the Run moves away, the tabs it saved are closed here, so that they
// are not left behind on the phone.
func (p *androidChrome) Stop() {
	p.mu.Lock()
	leaving := p.leaving
	p.mu.Unlock()
	if leaving {
		// Pages opened by intent a moment ago may not be listed yet.
		if d := 5*time.Second - time.Since(p.started); d > 0 {
			time.Sleep(d)
		}
	}
	_, _ = p.Checkpoint()
	p.mu.Lock()
	p.stopped = true
	saved := p.last
	// Close what was saved and what this Run opened itself, which a
	// checkpoint taken while Chrome was still loading may miss.
	var st chromeState
	if saved != nil {
		_ = json.Unmarshal(saved, &st)
	}
	have := map[string]int{}
	for _, t := range st.Tabs {
		have[t.URL]++
	}
	for _, u := range p.opened {
		if have[u] > 0 {
			have[u]--
			continue
		}
		st.Tabs = append(st.Tabs, chromeTab{URL: u})
	}
	last, _ := json.Marshal(st)
	p.mu.Unlock()
	if leaving && len(st.Tabs) > 0 {
		if n, err := closeTabs(devtoolsClient(), "http://127.0.0.1", last); err != nil {
			fmt.Fprintf(p.out, "cannot close the moved tabs: %v\n", err)
		} else {
			fmt.Fprintf(p.out, "closed %d tabs that moved away\n", n)
		}
	}
	p.once.Do(func() { close(p.done) })
}

// closeTabs closes the pages whose URLs are in the checkpoint.
func closeTabs(c *http.Client, base string, checkpoint []byte) (int, error) {
	var st chromeState
	if err := json.Unmarshal(checkpoint, &st); err != nil {
		return 0, err
	}
	moved := map[string]int{}
	for _, t := range st.Tabs {
		moved[t.URL]++
	}
	resp, err := c.Get(base + "/json/list")
	if err != nil {
		return 0, err
	}
	var targets []struct{ ID, Type, URL string }
	err = json.NewDecoder(resp.Body).Decode(&targets)
	resp.Body.Close()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range targets {
		if t.Type != "page" || moved[t.URL] == 0 {
			continue
		}
		moved[t.URL]--
		r, err := c.Get(base + "/json/close/" + t.ID)
		if err != nil {
			return n, err
		}
		r.Body.Close()
		n++
	}
	return n, nil
}

// openAndroidTabs opens each page in a new tab: through DevTools when
// the helper is up, as Chrome then opens exactly one tab per request; else
// by intents to Chrome, spaced out, since Chrome may fold intents that come
// in quick succession into one tab.
func openAndroidTabs(ctx context.Context, out io.Writer, pages []string, format string) {
	tick := time.NewTicker(1500 * time.Millisecond)
	defer tick.Stop()
	for i, pg := range pages {
		if !openTabDevTools(ctx, pg) {
			if i > 0 {
				<-tick.C
			}
			appCommand("open-url", pg)
		}
		fmt.Fprintf(out, format, pg)
	}
}

// openTabDevTools opens a page with PUT /json/new; false when DevTools is
// out of reach or refuses.
func openTabDevTools(ctx context.Context, page string) bool {
	if helperErrContext(ctx) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://127.0.0.1/json/new?"+page, nil)
	if err != nil {
		return false
	}
	resp, err := devtoolsClient().Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// ensureAndroidTabs checks over DevTools that every restored page has a
// tab and opens the missing ones again, for a few rounds at most.
func ensureAndroidTabs(out io.Writer, pages []string) {
	_ = wait.PollUntilContextTimeout(context.Background(), 3*time.Second, 10*time.Second, false,
		func(ctx context.Context) (bool, error) {
			missing, err := missingTabs(pages)
			if err != nil || len(missing) == 0 {
				return true, nil //nolint:nilerr // without DevTools there is nothing to check
			}
			openAndroidTabs(ctx, out, missing, "opening %s again: no tab has it\n")
			return false, nil
		})
}

// missingTabs lists the pages no tab shows.
func missingTabs(pages []string) ([]string, error) {
	b, err := cdpTabs(devtoolsClient(), "http://127.0.0.1", "", "")
	if err != nil {
		return nil, err
	}
	var st chromeState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("decode tabs: %w", err)
	}
	var missing []string
	for _, pg := range pages {
		if !hasTab(st.Tabs, pg) {
			missing = append(missing, pg)
		}
	}
	return missing, nil
}

// hasTab tells whether a tab shows the page: the same host and path, so
// that a trailing slash or a redirect within the site still counts.
func hasTab(tabs []chromeTab, page string) bool {
	want, err := url.Parse(page)
	if err != nil {
		return false
	}
	for _, t := range tabs {
		got, err := url.Parse(t.URL)
		if err != nil || got.Host != want.Host {
			continue
		}
		if strings.TrimSuffix(got.Path, "/") == strings.TrimSuffix(want.Path, "/") || want.Path == "" || want.Path == "/" {
			return true
		}
	}
	return false
}
