//go:build !js

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// startImageWasm runs the wasip1/wasm variant of an image in wazero: the
// module is the entrypoint file, the rootfs is pre-opened as "/" and the
// volume, if any, as /unc-state.
func startImageWasm(ctx context.Context, s *supervisor, rootfs string, argv, env []string, volume string) (process, error) {
	mod, err := os.ReadFile(inRootfs(rootfs, argv[0]))
	if err != nil {
		return nil, fmt.Errorf("wasm entrypoint: %w", err)
	}
	wctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	p := &imageWasmProcess{wasmProcess: &wasmProcess{cancel: cancel, done: make(chan struct{})}, volume: volume}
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
	fsc := wazero.NewFSConfig().WithDirMount(rootfs, "/")
	if volume != "" {
		fsc = fsc.WithDirMount(volume, "/unc-state")
	}
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithArgs(argv...).
		WithStdout(s.out).WithStderr(s.out).
		WithSysWalltime().WithSysNanotime().WithSysNanosleep().
		WithRandSource(randReader{}).
		WithFSConfig(fsc)
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			cfg = cfg.WithEnv(k, v)
		}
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

type imageWasmProcess struct {
	*wasmProcess
	volume string
}

func (p *imageWasmProcess) Checkpoint() ([]byte, error) {
	if p.volume == "" {
		return nil, nil
	}
	return packVolume(p.volume)
}
