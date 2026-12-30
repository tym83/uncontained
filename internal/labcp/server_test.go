package labcp

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/tym83/uncontained/internal/controller"
	"github.com/tym83/uncontained/internal/webctl"
	"github.com/tym83/uncontained/pkg/agent"
	"github.com/tym83/uncontained/pkg/join"
	"github.com/tym83/uncontained/pkg/kube"
)

// lab is the control plane with the real controller, and kubectl for it.
type lab struct {
	t     *testing.T
	s     *Server
	ctx   context.Context
	files map[string]string
}

func start(t *testing.T) *lab {
	t.Helper()
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := &rest.Config{Host: "http://lab", BearerToken: Admin, Transport: s.Transport()}
	go func() { _ = controller.Run(ctx, cfg, controller.Options{Resync: 200 * time.Millisecond}) }()
	return &lab{t, s, ctx, map[string]string{}}
}

func (l *lab) client(token string) *kube.Client {
	h := &http.Client{Transport: l.s.Transport()}
	return &kube.Client{Server: "http://lab", Token: token, HTTP: h, Watch: h}
}

// kubectl returns the output and the exit code.
func (l *lab) kubectl(line string) (string, int) {
	var out bytes.Buffer
	code := webctl.Run(l.ctx, webctl.Env{Client: l.client(Admin), Server: "http://lab", Out: &out, Err: &out,
		Read: func(name string) ([]byte, error) {
			if f, ok := l.files[name]; ok {
				return []byte(f), nil
			}
			return nil, os.ErrNotExist
		}}, strings.Fields(line))
	return out.String(), code
}

func (l *lab) ok(line string) string {
	l.t.Helper()
	out, code := l.kubectl(line)
	if code != 0 {
		l.t.Fatalf("%s: %s", line, out)
	}
	return out
}

func (l *lab) wait(line, want string) string {
	l.t.Helper()
	var out string
	for range 150 {
		if out, _ = l.kubectl(line); strings.Contains(out, want) {
			return out
		}
		time.Sleep(100 * time.Millisecond)
	}
	l.t.Fatalf("%s never showed %q, the last was:\n%s", line, want, out)
	return ""
}

// machine enrolls a machine and runs an agent for it until stop is called.
func (l *lab) machine(name string) (stop func()) {
	l.t.Helper()
	link, err := join.Parse(strings.TrimSpace(l.ok("uncontained join " + name)))
	if err != nil {
		l.t.Fatal(err)
	}
	a := agent.New(l.client(link.Token), agent.Options{Name: link.Name, Heartbeat: 200 * time.Millisecond, LeaseDuration: 2 * time.Second,
		StateDir: l.t.TempDir(), DisableTunnel: true, Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(l.ctx)
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	l.t.Cleanup(stop)
	return stop
}

const program = `apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: hello}
spec:
  replicas: 1
  variants:
  - command: [sh, -c, "echo hello; sleep 60"]
`

func TestRunMovesWhenItsMachineIsGone(t *testing.T) {
	l := start(t)
	stop := l.machine("one")
	l.wait("get machines", "True")
	l.files["p.yaml"] = program
	if out := l.ok("apply -f p.yaml"); out != "program.uncontained.dev/hello created\n" {
		t.Fatal(out)
	}
	l.wait("get runs -o wide", "Running")
	l.wait("uncontained output hello-0", "hello")
	l.machine("two")
	l.wait("get machine two", "True")
	stop()
	l.wait("get machine one", "False")
	l.wait("get run hello-0 -o yaml", "moved from one")
	if out := l.ok("delete program hello"); !strings.Contains(out, `"hello" deleted`) {
		t.Fatal(out)
	}
	l.wait("get runs", "No resources found in default namespace.")
}

func TestApplyRemovesFieldsAndRefusesUnknownOnes(t *testing.T) {
	l := start(t)
	l.files["p.yaml"] = program
	l.ok("apply -f p.yaml")
	if out := l.ok("apply -f p.yaml"); !strings.Contains(out, "unchanged") {
		t.Fatal(out)
	}
	l.files["p.yaml"] = strings.Replace(program, "  replicas: 1\n", "", 1)
	if out := l.ok("apply -f p.yaml"); !strings.Contains(out, "configured") {
		t.Fatal(out)
	}
	if out := l.ok("get program hello -o yaml"); strings.Contains(out, "\n  replicas:") {
		t.Fatalf("replicas stayed:\n%s", out)
	}
	for _, c := range []struct{ old, bad, want string }{
		{"replicas: 1", "replcias: 1", `unknown field "spec.replcias"`},
		{"replicas: 1", "replicas: one", "must be of type integer"},
		{"replicas: 1", "restartPolicy: Sometimes", "Unsupported value"},
	} {
		l.files["bad.yaml"] = strings.Replace(program, c.old, c.bad, 1)
		if out, code := l.kubectl("apply -f bad.yaml"); code == 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit code %d, %s", c.bad, code, out)
		}
	}
}

func TestMachineMayChangeOnlyItself(t *testing.T) {
	l := start(t)
	link, err := join.Parse(strings.TrimSpace(l.ok("uncontained join one")))
	if err != nil {
		t.Fatal(err)
	}
	l.ok("uncontained join two")
	c := l.client(link.Token)
	patch := map[string]any{"metadata": map[string]any{"labels": map[string]string{"a": "b"}}}
	const machines = "/apis/uncontained.dev/v1alpha1/machines/"
	if err := c.MergePatch(l.ctx, machines+"one", patch, nil); err != nil {
		t.Error(err)
	}
	if err := c.MergePatch(l.ctx, machines+"two", patch, nil); err == nil {
		t.Error("machine one changed machine two")
	}
	if err := l.client("wrong").Get(l.ctx, machines+"one", nil); err == nil {
		t.Error("a wrong token was accepted")
	}
}

func TestAPIResources(t *testing.T) {
	l := start(t)
	out := l.ok("api-resources")
	for _, want := range []string{"machines", "programs", "runs"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
}
