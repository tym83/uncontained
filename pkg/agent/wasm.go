package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	api "github.com/tym83/uncontained/pkg/api/v1alpha1"
)

// The wasm module sees its state directory as /state; the agent restores
// /state/checkpoint before start and reads it back for checkpoints.
const checkpointFile = "checkpoint"

type wasmProcess struct {
	cancel   context.CancelFunc
	done     chan struct{}
	code     int
	err      error
	stateDir string
}

func (s *supervisor) startWasm(ctx context.Context, spec api.RunSpec, restore []byte) (process, error) {
	mod, err := s.a.fetchModule(ctx, s.run.Namespace, spec.Wasm)
	if err != nil {
		return nil, err
	}
	stateDir := filepath.Join(s.a.o.StateDir, "runs", s.run.UID, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, err
	}
	if restore != nil {
		if err := os.WriteFile(filepath.Join(stateDir, checkpointFile), restore, 0o644); err != nil {
			return nil, err
		}
	} else {
		_ = os.Remove(filepath.Join(stateDir, checkpointFile))
	}
	wctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &wasmProcess{cancel: cancel, done: make(chan struct{}), stateDir: stateDir}
	rt := wazero.NewRuntimeWithConfig(wctx, wazero.NewRuntimeConfig().WithCloseOnContextDone(true))
	if _, err := wasi_snapshot_preview1.Instantiate(wctx, rt); err != nil {
		cancel()
		return nil, err
	}
	compiled, err := rt.CompileModule(wctx, mod)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("compile wasm: %w", err)
	}
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithArgs(append([]string{"program"}, spec.Wasm.Args...)...).
		WithStdout(s.out).WithStderr(s.out).
		WithSysWalltime().WithSysNanotime().WithSysNanosleep().
		WithRandSource(randReader{}).
		WithFSConfig(wazero.NewFSConfig().WithDirMount(stateDir, "/state"))
	cfg = cfg.WithEnv("UNCONTAINED_MACHINE", s.a.o.Name).WithEnv("UNCONTAINED_OS", s.a.info.OS).
		WithEnv("UNCONTAINED_ARCH", s.a.info.Arch).WithEnv("UNCONTAINED_OS_VERSION", s.a.info.OSVersion)
	for _, e := range spec.Wasm.Env {
		cfg = cfg.WithEnv(e.Name, e.Value)
	}
	go func() {
		defer close(p.done)
		defer rt.Close(context.Background())
		_, err := rt.InstantiateModule(wctx, compiled, cfg)
		var ee *sys.ExitError
		switch {
		case err == nil:
		case errors.As(err, &ee):
			p.code = int(ee.ExitCode())
		default:
			p.code, p.err = -1, err
		}
	}()
	return p, nil
}

func (p *wasmProcess) PID() int { return 0 }

func (p *wasmProcess) Wait() (int, error) {
	<-p.done
	return p.code, p.err
}

func (p *wasmProcess) Stop() {
	p.cancel()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
	}
}

func (p *wasmProcess) Checkpoint() ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(p.stateDir, checkpointFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	return b, err
}

type randReader struct{}

func (randReader) Read(p []byte) (int, error) { return cryptoRead(p) }

var fetchMu sync.Mutex

// fetchModule returns the module bytes, from the cache by digest when it
// can: a module crosses a slow link once per machine.
func (a *Agent) fetchModule(ctx context.Context, namespace string, w *api.WasmSpec) ([]byte, error) {
	fetchMu.Lock()
	defer fetchMu.Unlock()
	cache := filepath.Join(a.o.StateDir, "wasm")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, err
	}
	if w.SHA256 != "" {
		if b, err := os.ReadFile(filepath.Join(cache, w.SHA256+".wasm")); err == nil && digest(b) == w.SHA256 {
			return b, nil
		}
	}
	var b []byte
	switch {
	case w.URL != "":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.URL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch %s: %s", w.URL, resp.Status)
		}
		if b, err = io.ReadAll(io.LimitReader(resp.Body, 256<<20)); err != nil {
			return nil, err
		}
	case w.ConfigMap != nil:
		var cm struct {
			BinaryData map[string]string `json:"binaryData"`
		}
		if err := a.c.Get(ctx, "/api/v1/namespaces/"+namespace+"/configmaps/"+w.ConfigMap.Name, &cm); err != nil {
			return nil, err
		}
		enc, ok := cm.BinaryData[w.ConfigMap.Key]
		if !ok {
			return nil, fmt.Errorf("configmap %s has no binaryData key %s", w.ConfigMap.Name, w.ConfigMap.Key)
		}
		var err error
		if b, err = base64.StdEncoding.DecodeString(enc); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("wasm has neither url nor configMap")
	}
	d := digest(b)
	if w.SHA256 != "" && d != w.SHA256 {
		return nil, fmt.Errorf("module digest %s does not match %s", d, w.SHA256)
	}
	_ = os.WriteFile(filepath.Join(cache, d+".wasm"), b, 0o644)
	if !bytes.HasPrefix(b, []byte("\x00asm")) {
		return nil, errors.New("not a wasm module")
	}
	return b, nil
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
