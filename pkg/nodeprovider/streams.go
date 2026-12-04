package nodeprovider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/hashicorp/yamux"
	"k8s.io/cri-streaming/pkg/streaming/portforward"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
	utilexec "k8s.io/utils/exec"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tym83/uncontained/pkg/tunnel"
)

// The kubelet's defaults (streaming.DefaultConfig).
const (
	streamIdleTimeout     = 4 * time.Hour
	streamCreationTimeout = 30 * time.Second
)

// streamAuth guards exec, attach and port forwarding: only a client
// certificate from ClientCAFile with one of the allowed common names (the
// module's kube-apiserver) may use them.
func (p *Provider) streamAuth(so ServerOptions) func(http.HandlerFunc) http.HandlerFunc {
	allowed := so.StreamClients
	if len(allowed) == 0 {
		allowed = []string{"kube-apiserver-kubelet-client"}
	}
	return func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if so.ClientCAFile == "" {
				http.Error(w, "unc-node-provider: exec, attach and port forwarding need client certificates (-client-ca-file)", http.StatusForbidden)
				return
			}
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || !slices.Contains(allowed, r.TLS.VerifiedChains[0][0].Subject.CommonName) {
				http.Error(w, "unc-node-provider: client not allowed to open streams", http.StatusForbidden)
				return
			}
			h(w, r)
		}
	}
}

// target is one container (exec, attach) or pod (port forwarding) on a
// machine reached through its tunnel.
type target struct {
	sess      *yamux.Session
	namespace string
	run       string
	// podIP is set when the Pod has an address of its own (a zone), not
	// the machine's.
	podIP string
}

// targetFor finds the machine of a pod and its open tunnel.
func (p *Provider) targetFor(ctx context.Context, ns, pod, container string) (*target, int, error) {
	po, err := p.kc.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return nil, http.StatusNotFound, err
	}
	m := p.machine(po.Spec.NodeName)
	if m == nil {
		return nil, http.StatusNotFound, fmt.Errorf("pod %s/%s is not on an uncontained node", ns, pod)
	}
	sess := p.tun.get(m.Name)
	if sess == nil {
		return nil, http.StatusServiceUnavailable, fmt.Errorf("machine %s has no tunnel open (agent too old, or not connected)", m.Name)
	}
	t := &target{sess: sess, namespace: ns, run: RunName(pod, container)}
	if ip := po.Status.PodIP; ip != "" && ip != po.Status.HostIP {
		t.podIP = ip
	}
	return t, 0, nil
}

func (p *Provider) serveExec(w http.ResponseWriter, r *http.Request) {
	ns, pod, container := r.PathValue("ns"), r.PathValue("pod"), r.PathValue("container")
	t, code, err := p.targetFor(r.Context(), ns, pod, container)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	opts, err := remotecommand.NewOptions(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cmd := r.URL.Query()["command"]
	remotecommand.ServeExec(w, r, t, pod, r.PathValue("uid"), container, cmd, opts,
		streamIdleTimeout, streamCreationTimeout, remotecommand.SupportedStreamingProtocols)
}

func (p *Provider) serveAttach(w http.ResponseWriter, r *http.Request) {
	ns, pod, container := r.PathValue("ns"), r.PathValue("pod"), r.PathValue("container")
	t, code, err := p.targetFor(r.Context(), ns, pod, container)
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	opts, err := remotecommand.NewOptions(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	remotecommand.ServeAttach(w, r, t, pod, r.PathValue("uid"), container, opts,
		streamIdleTimeout, streamCreationTimeout, remotecommand.SupportedStreamingProtocols)
}

func (p *Provider) servePortForward(w http.ResponseWriter, r *http.Request) {
	ns, pod := r.PathValue("ns"), r.PathValue("pod")
	t, code, err := p.targetFor(r.Context(), ns, pod, "")
	if err != nil {
		http.Error(w, err.Error(), code)
		return
	}
	opts, err := portforward.NewV4Options(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	portforward.ServePortForward(w, r, t, pod, r.PathValue("uid"), opts,
		streamIdleTimeout, streamCreationTimeout, portforward.SupportedProtocols)
}

// ExecInContainer runs cmd in the container's isolation on its machine.
func (t *target) ExecInContainer(ctx context.Context, _, _, _ string, cmd []string, in io.Reader, out, errw io.WriteCloser,
	tty bool, resize <-chan remotecommand.TerminalSize, _ time.Duration) error {
	return t.stream(ctx, tunnel.Request{Op: tunnel.OpExec, Command: cmd, TTY: tty, Stdin: in != nil}, in, out, errw, resize)
}

// AttachContainer follows the output of the container's process.
func (t *target) AttachContainer(ctx context.Context, _, _, _ string, in io.Reader, out, errw io.WriteCloser,
	tty bool, resize <-chan remotecommand.TerminalSize) error {
	return t.stream(ctx, tunnel.Request{Op: tunnel.OpAttach, TTY: tty, Stdin: in != nil}, nil, out, errw, nil)
}

func (t *target) stream(ctx context.Context, req tunnel.Request, in io.Reader, out, errw io.Writer, resize <-chan remotecommand.TerminalSize) error {
	req.Namespace, req.Run = t.namespace, t.run
	st, err := t.sess.OpenStream()
	if err != nil {
		return fmt.Errorf("open a stream to the machine: %w", err)
	}
	defer st.Close()
	if err := tunnel.WriteRequest(st, req); err != nil {
		return err
	}
	fw := tunnel.NewFrameWriter(st)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			st.Close()
		case <-done:
		}
	}()
	if in != nil {
		go func() {
			_, err := io.Copy(fw.Writer(tunnel.FrameStdin), in)
			if err == nil {
				_ = fw.Frame(tunnel.FrameStdinEOF, nil)
			}
		}()
	}
	if resize != nil {
		go func() {
			for {
				select {
				case s, ok := <-resize:
					if !ok {
						return
					}
					if fw.Resize(s.Width, s.Height) != nil {
						return
					}
				case <-done:
					return
				}
			}
		}()
	}
	if errw == nil {
		errw = out // a terminal has one output
	}
	for {
		typ, p, err := tunnel.ReadFrame(st)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("the connection to the machine broke")
		}
		switch typ {
		case tunnel.FrameStdout:
			if out != nil {
				_, _ = out.Write(p)
			}
		case tunnel.FrameStderr:
			if errw != nil {
				_, _ = errw.Write(p)
			}
		case tunnel.FrameExit:
			e := tunnel.ParseExit(p)
			switch {
			case e.Error != "":
				return errors.New(e.Error)
			case e.Code != 0:
				return utilexec.CodeExitError{Err: fmt.Errorf("command terminated with exit code %d", e.Code), Code: e.Code}
			}
			return nil
		}
	}
}

// PortForward connects stream to the port on the pod's machine.
func (t *target) PortForward(ctx context.Context, _, _ string, port int32, stream io.ReadWriteCloser) error {
	defer stream.Close()
	st, err := t.sess.OpenStream()
	if err != nil {
		return fmt.Errorf("open a stream to the machine: %w", err)
	}
	defer st.Close()
	if err := tunnel.WriteRequest(st, tunnel.Request{Op: tunnel.OpPortForward, Namespace: t.namespace, Port: port, Host: t.podIP}); err != nil {
		return err
	}
	typ, p, err := tunnel.ReadFrame(st)
	if err != nil {
		return err
	}
	if typ != tunnel.FrameReady {
		e := tunnel.ParseExit(p)
		return fmt.Errorf("port %s: %s", strconv.Itoa(int(port)), e.Error)
	}
	// Client to machine; Close on a yamux stream is a half-close, so the
	// answer still comes back.
	go func() {
		_, _ = io.Copy(st, stream)
		_ = st.Close()
	}()
	back := make(chan struct{})
	go func() {
		_, _ = io.Copy(stream, st)
		close(back)
	}()
	select {
	case <-back:
	case <-ctx.Done():
	}
	return nil
}
