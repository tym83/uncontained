package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/kube"
)

// oneRun is a control plane with one Run. It answers the first read, with
// which a supervisor refreshes its Run, after a moment, and fails every later
// request. It shares no lock with the test: one would order the accesses that
// the race detector has to see.
type oneRun struct {
	run      []byte
	requests atomic.Int32
}

func (c *oneRun) RoundTrip(r *http.Request) (*http.Response, error) {
	if c.requests.Add(1) > 1 {
		return nil, errors.New("the control plane is gone")
	}
	<-time.After(50 * time.Millisecond)
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(c.run))), Request: r}, nil
}

// The watch and the resync look at the supervisor of a Run while the
// supervisor refreshes the Run. Run with -race.
func TestSupervisorRefreshesItsRunWhileTheAgentReadsIt(t *testing.T) {
	var r api.Run
	r.Name, r.Namespace, r.UID = "hello-0", "default", "1"
	r.Spec.MachineName = "one"
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(*Agent, *oneRun){
		"observe": func(a *Agent, c *oneRun) {
			for c.requests.Load() < 2 {
				a.observe(t.Context(), r)
			}
		},
		"sync": func(a *Agent, c *oneRun) {
			for c.requests.Load() < 1 {
				runtime.Gosched()
			}
			a.sync(t.Context(), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := &oneRun{run: b}
			h := &http.Client{Transport: c}
			a := New(&kube.Client{Server: "http://cp", HTTP: h, Watch: h}, Options{Name: "one", StateDir: t.TempDir(), Logf: func(string, ...any) {}})
			a.observe(t.Context(), r)
			a.mu.Lock()
			sv := a.running[key(r)]
			a.mu.Unlock()
			read(a, c)
			a.stopAll()
			<-sv.done
		})
	}
}
