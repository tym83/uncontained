package agent

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
	"github.com/tym83/uncontained/pkg/kube"
)

// process is a started Run: an OS process or a wasm module instance.
type process interface {
	PID() int
	// Wait blocks until the process ends and returns its exit code.
	Wait() (int, error)
	// Stop ends the process; Wait returns afterwards.
	Stop()
	// Checkpoint returns the current state, or nil if there is none.
	Checkpoint() ([]byte, error)
}

// maxCheckpoint bounds the state kept in the API.
const maxCheckpoint = 64 << 10

// supervisor runs one Run on this machine, restarts it according to its
// restart policy and reports its status.
type supervisor struct {
	a   *Agent
	out *ring

	// placed is the Run as the agent first saw it; it never changes. run
	// belongs to the goroutine of run_, which refreshes it: other goroutines
	// use placed and uid.
	placed, run api.Run

	mu       sync.Mutex
	runUID   string // of run, for other goroutines
	ph       string
	proc     process
	stopping bool
	release  bool
	done     chan struct{}
	cancel   context.CancelFunc
	seq      int64
	lastCkpt []byte
}

func newSupervisor(a *Agent, r api.Run) *supervisor {
	return &supervisor{a: a, placed: r, run: r, runUID: r.UID, out: newRing(20), ph: api.PhasePending, done: make(chan struct{})}
}

func (s *supervisor) phase() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ph
}

// uid is the UID of the Run that the supervisor runs.
func (s *supervisor) uid() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runUID
}

// refresh replaces the Run with a newer reading of it.
func (s *supervisor) refresh(r api.Run) {
	s.run = r
	s.mu.Lock()
	s.runUID = r.UID
	s.mu.Unlock()
}

func (s *supervisor) setPhase(p string) {
	s.mu.Lock()
	s.ph = p
	s.mu.Unlock()
}

func runPath(r api.Run) string {
	return "/apis/uncontained.dev/v1alpha1/namespaces/" + r.Namespace + "/runs/" + r.Name
}

// update reads the Run, lets fn change its status and writes the status
// back with optimistic concurrency. fn returns false to skip the write.
func (s *supervisor) update(ctx context.Context, fn func(*api.Run) bool) error {
	for i := 0; i < 5; i++ {
		var r api.Run
		if err := s.a.c.Get(ctx, runPath(s.run), &r); err != nil {
			return err
		}
		if r.UID != s.run.UID {
			return errors.New("run was replaced")
		}
		if !fn(&r) {
			return nil
		}
		err := s.a.c.Update(ctx, runPath(r)+"/status", r, nil)
		if !kube.IsConflict(err) {
			return err
		}
	}
	return errors.New("too many conflicts")
}

// mine tells whether the Run's status belongs to this machine.
func (s *supervisor) mine(r *api.Run) bool {
	return r.Status.Machine == s.a.o.Name && r.Spec.MachineName == s.a.o.Name
}

func (s *supervisor) logf(format string, args ...any) {
	s.a.o.Logf("run %s/%s: "+format, append([]any{s.placed.Namespace, s.placed.Name}, args...)...)
}

// run_ is the supervisor's main loop.
func (s *supervisor) run_(parent context.Context) {
	defer close(s.done)
	ctx, cancel := context.WithCancel(parent)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	defer cancel()

	s.waitHandoff(ctx)
	if ctx.Err() != nil {
		return
	}
	var restore []byte
	var current api.Run
	if err := s.a.c.Get(ctx, runPath(s.run), &current); err == nil {
		s.refresh(current)
		if cp := current.Status.Checkpoint; cp != nil && cp.Data != "" {
			if b, err := base64.StdEncoding.DecodeString(cp.Data); err == nil {
				restore = b
				s.seq = cp.Sequence
				s.logf("restoring checkpoint #%d taken on %s (%s)", cp.Sequence, cp.Machine, cp.OS)
			}
		}
	}
	restarts := int32(0)
	if s.run.Status.Machine == s.a.o.Name {
		restarts = s.run.Status.Restarts
	}
	b := kube.Backoff{Min: time.Second, Max: time.Minute}
	for first := true; ; first = false {
		if !first {
			restarts++
		}
		proc, err := s.start(ctx, restore)
		if err != nil {
			s.logf("start: %v", err)
			s.finish(ctx, api.PhaseFailed, nil, "start failed: "+err.Error(), restarts)
			return
		}
		s.mu.Lock()
		s.proc = proc
		stopping, release := s.stopping, s.release
		s.mu.Unlock()
		if stopping {
			// Released while starting: the Run left before it ran.
			if l, ok := proc.(leaver); ok && release {
				l.Leaving()
			}
			proc.Stop()
		}
		s.setPhase(api.PhaseRunning)
		s.claim(ctx, proc, restarts)
		code, waitErr := s.watch(ctx, proc)

		s.mu.Lock()
		stopping, release = s.stopping, s.release
		s.proc = nil
		s.mu.Unlock()
		if stopping {
			if release {
				s.released(parent, proc)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		ckpt, _ := proc.Checkpoint()
		if ckpt != nil {
			restore = ckpt
		}
		msg := fmt.Sprintf("exited with code %d", code)
		if waitErr != nil {
			msg = waitErr.Error()
		}
		policy := s.run.Spec.RestartPolicy
		if policy == "Always" || (policy == "OnFailure" && code != 0) {
			s.logf("%s, restarting (%s)", msg, policy)
			s.report(ctx, ckpt, nil)
			if !kube.Sleep(ctx, b.Next()) {
				return
			}
			continue
		}
		phase := api.PhaseSucceeded
		if code != 0 || waitErr != nil {
			phase = api.PhaseFailed
		}
		s.logf("%s: %s", msg, phase)
		s.finishWith(ctx, phase, &code, msg, restarts, ckpt)
		return
	}
}

// waitHandoff gives the previous machine time to save a final checkpoint
// before this one starts the Run, unless that machine is not ready.
func (s *supervisor) waitHandoff(ctx context.Context) {
	prev := s.run.Status.Machine
	if prev == "" || prev == s.a.o.Name || s.run.Status.Phase != api.PhaseRunning {
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var m api.Machine
		if err := s.a.c.Get(ctx, machinePath(prev), &m); err == nil && !machineReady(m) {
			s.logf("previous machine %s is not ready, not waiting for it", prev)
			return
		}
		var r api.Run
		if err := s.a.c.Get(ctx, runPath(s.run), &r); err != nil || r.Status.Machine != prev || r.Status.Phase != api.PhaseRunning {
			return
		}
		if !kube.Sleep(ctx, time.Second) {
			return
		}
	}
	s.logf("previous machine %s did not release the run in time", prev)
}

func machineReady(m api.Machine) bool {
	for _, c := range m.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}
	return false
}

func (s *supervisor) claim(ctx context.Context, proc process, restarts int32) {
	pid := proc.PID()
	var sandbox, podIP string
	if sb, ok := proc.(interface{ Sandbox() (string, string) }); ok {
		sandbox, podIP = sb.Sandbox()
	}
	err := s.update(ctx, func(r *api.Run) bool {
		if r.Spec.MachineName != s.a.o.Name {
			return false
		}
		st := &r.Status
		if n := len(st.History); n == 0 || st.History[n-1].Machine != s.a.o.Name {
			reason := "placed"
			if n > 0 {
				reason = "moved from " + st.History[n-1].Machine
			}
			st.History = append(st.History, api.Placement{Machine: s.a.o.Name, OS: s.a.info.OS, Since: now(), Reason: reason})
			if len(st.History) > 20 {
				st.History = st.History[len(st.History)-20:]
			}
		}
		st.Phase = api.PhaseRunning
		st.Machine = s.a.o.Name
		st.OS = s.a.info.OS
		st.PID = pid
		st.Sandbox, st.PodIP = sandbox, podIP
		st.ExitCode = nil
		st.StartedAt = now()
		st.FinishedAt = ""
		st.Restarts = restarts
		st.Message = "running on " + s.a.o.Name
		st.Output = s.out.lines()
		return true
	})
	if err != nil {
		s.logf("claim: %v", err)
	}
}

// watch waits for the process and, meanwhile, reports output and takes
// checkpoints.
func (s *supervisor) watch(ctx context.Context, proc process) (int, error) {
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		c, err := proc.Wait()
		done <- result{c, err}
	}()
	flush := time.NewTicker(2 * time.Second)
	defer flush.Stop()
	var ckptC <-chan time.Time
	if st := s.run.Spec.State; st != nil && st.IntervalSeconds > 0 {
		t := time.NewTicker(time.Duration(st.IntervalSeconds) * time.Second)
		defer t.Stop()
		ckptC = t.C
	}
	// Output written between the claim's snapshot and this point would
	// otherwise not be reported until the process writes again: report at
	// the first tick in any case.
	lastOut := int64(-1)
	for {
		select {
		case r := <-done:
			return r.code, r.err
		case <-ctx.Done():
			proc.Stop()
			r := <-done
			return r.code, r.err
		case <-flush.C:
			if v := s.out.version(); v != lastOut {
				lastOut = v
				s.report(ctx, nil, nil)
			}
		case <-ckptC:
			if b, err := proc.Checkpoint(); err == nil && b != nil {
				s.report(ctx, b, nil)
			}
		}
	}
}

// report writes output and, if given, a new checkpoint, while the Run is
// still this machine's.
func (s *supervisor) report(ctx context.Context, ckpt []byte, extra func(*api.RunStatus)) {
	if ckpt != nil && string(ckpt) == string(s.lastCkpt) {
		ckpt = nil
	}
	err := s.update(ctx, func(r *api.Run) bool {
		if !s.mine(r) {
			return false
		}
		r.Status.Output = s.out.lines()
		if ckpt != nil {
			s.setCheckpoint(&r.Status, ckpt)
		}
		if extra != nil {
			extra(&r.Status)
		}
		return true
	})
	if err != nil && ctx.Err() == nil {
		s.logf("report: %v", err)
	}
}

func (s *supervisor) setCheckpoint(st *api.RunStatus, ckpt []byte) {
	if len(ckpt) > maxCheckpoint {
		s.logf("checkpoint of %d bytes is over the %d byte limit, not saved", len(ckpt), maxCheckpoint)
		return
	}
	s.seq++
	adapter := api.AdapterWasmFile
	if s.run.Spec.State != nil {
		adapter = s.run.Spec.State.Adapter
	}
	st.Checkpoint = &api.Checkpoint{Adapter: adapter, Data: base64.StdEncoding.EncodeToString(ckpt),
		Sequence: s.seq, Machine: s.a.o.Name, OS: s.a.info.OS, Time: now()}
	s.lastCkpt = ckpt
}

func (s *supervisor) finish(ctx context.Context, phase string, code *int, msg string, restarts int32) {
	s.finishWith(ctx, phase, code, msg, restarts, nil)
}

func (s *supervisor) finishWith(ctx context.Context, phase string, code *int, msg string, restarts int32, ckpt []byte) {
	s.setPhase(phase)
	err := s.update(ctx, func(r *api.Run) bool {
		if r.Spec.MachineName != s.a.o.Name {
			return false
		}
		st := &r.Status
		st.Phase, st.Machine, st.OS = phase, s.a.o.Name, s.a.info.OS
		st.ExitCode, st.Message, st.FinishedAt, st.Restarts = code, msg, now(), restarts
		st.Output = s.out.lines()
		if ckpt != nil {
			s.setCheckpoint(st, ckpt)
		}
		return true
	})
	if err != nil {
		s.logf("final status: %v", err)
	}
}

// released saves the final checkpoint of a Run moved to another machine.
func (s *supervisor) released(ctx context.Context, proc process) {
	ckpt, _ := proc.Checkpoint()
	s.setPhase(api.PhaseReleased)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err := s.update(cctx, func(r *api.Run) bool {
		if r.Status.Machine != s.a.o.Name || r.Spec.MachineName == s.a.o.Name {
			return false
		}
		st := &r.Status
		st.Phase = api.PhaseReleased
		st.FinishedAt = now()
		st.Message = fmt.Sprintf("released by %s for %s", s.a.o.Name, r.Spec.MachineName)
		st.Output = s.out.lines()
		if ckpt != nil {
			s.setCheckpoint(st, ckpt)
		}
		return true
	})
	if err != nil && !kube.IsNotFound(err) {
		s.logf("release: %v", err)
	} else if ckpt != nil {
		s.logf("released with checkpoint #%d", s.seq)
	}
}

// stop ends the Run on this machine. With release set, a Run that still
// exists gets its final checkpoint and the phase Released.
func (s *supervisor) stop(release bool) {
	s.mu.Lock()
	s.stopping, s.release = true, release
	proc, cancel := s.proc, s.cancel
	s.mu.Unlock()
	if proc != nil {
		if l, ok := proc.(leaver); ok && release {
			l.Leaving()
		}
		proc.Stop()
	} else if cancel != nil {
		cancel()
	}
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		s.logf("did not stop within 20s")
	}
}

func (s *supervisor) start(ctx context.Context, restore []byte) (process, error) {
	for _, d := range drivers {
		if d.Accepts(s.run.Spec) {
			return d.Start(ctx, s, s.run.Spec, restore)
		}
	}
	return nil, errors.New("no driver on this machine accepts the run")
}

// ring keeps the last lines written to it and copies what is written to
// its subscribers (`kubectl attach`).
type ring struct {
	mu      sync.Mutex
	max     int
	buf     []string
	partial strings.Builder
	ver     int64
	subs    map[chan []byte]struct{}
}

func newRing(n int) *ring { return &ring{max: n} }

// subscribe returns a channel that receives what is written from now on;
// a subscriber that falls behind by more than 256 writes loses output
// rather than slowing the process down.
func (r *ring) subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 256)
	r.mu.Lock()
	if r.subs == nil {
		r.subs = map[chan []byte]struct{}{}
	}
	r.subs[ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		r.mu.Unlock()
	}
}

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for ch := range r.subs {
		select {
		case ch <- append([]byte(nil), p...):
		default:
		}
	}
	for _, c := range string(p) {
		if c == '\n' {
			r.push(r.partial.String())
			r.partial.Reset()
			continue
		}
		if c != '\r' && r.partial.Len() < 1000 {
			r.partial.WriteRune(c)
		}
	}
	r.ver++
	return len(p), nil
}

func (r *ring) push(l string) {
	r.buf = append(r.buf, l)
	if len(r.buf) > r.max {
		r.buf = r.buf[len(r.buf)-r.max:]
	}
}

func (r *ring) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.buf...)
	if r.partial.Len() > 0 {
		out = append(out, r.partial.String())
	}
	return out
}

func (r *ring) version() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ver
}

// leaver is a process that behaves differently when its Run leaves the
// machine (it moves away or is deleted) than when the agent stops.
type leaver interface{ Leaving() }
