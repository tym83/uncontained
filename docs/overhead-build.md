# What a native variant per OS costs

A multi-OS image in uncontained is an ordinary OCI index whose entries are
native builds for each operating system, so the price of running without a
Linux VM is paid at build time and in the registry. This page measures that
price for the three sample images; the figures come from the `images`
workflow ([`images.yaml`](../.github/workflows/images.yaml)), run on GitHub's
`ubuntu-latest` runners on 2026-12-03.

## Build time

Each Go variant is built in its own job with an empty `GOCACHE`, so the time
below is a cold build including compilation of the standard library; modules
are downloaded before the clock starts.

| target | unc-hello, s | Caddy v2.11.9, s |
|---|---|---|
| linux/amd64 | 15.9 | 57.5 |
| linux/arm64 | 21.7 | 76.4 |
| darwin/arm64 | 18.2 | 50.6 |
| windows/amd64 | 19.5 | 49.4 |
| freebsd/amd64 | 14.7 | 73.0 |
| openbsd/amd64 | 13.9 | 75.2 |
| illumos/amd64 | 14.5 | 57.9 |
| wasip1/wasm | 8.5 | does not build |

Cross-compiling a Go program for another OS takes as long as compiling it for
Linux: the spread between targets (50 to 76 seconds for Caddy) is the spread
between runners, not between operating systems. Because the jobs run in
parallel, eight variants cost about as much wall-clock time as one. Caddy
does not build for `wasip1/wasm`: its dependency `github.com/chzyer/readline`
has no implementation of its terminal state for WASI (`undefined: State`).

The Python sample (py-hello) has no compilation step: its variants are a
portable CPython from python-build-standalone (macOS, Windows), the official
`python:3.13-slim` image (Linux), the CPython of the operating system packed
with the shared libraries it links (FreeBSD 14.3 and OmniOS, 1 to 2 seconds
each, inside a VM) and CPython built for WASI.

## Size in the registry

| image | variant | size | of which its own layers |
|---|---|---|---|
| unc-hello | linux/amd64 | 3.2 MB | 3.2 MB |
| unc-hello | darwin/arm64 | 3.0 MB | 3.0 MB |
| unc-hello | wasip1/wasm | 3.5 MB | 3.5 MB |
| unc-hello | windows/amd64 | 125.7 MB | 3.3 MB |
| Caddy | linux/amd64 | 23.2 MB | 23.2 MB |
| Caddy | darwin/arm64 | 22.0 MB | 22.0 MB |
| Caddy | windows/amd64 | 146.0 MB | 23.6 MB |
| py-hello | linux/amd64 | 43.1 MB | 1.2 KB |
| py-hello | darwin/arm64 | 28.9 MB | 28.9 MB |
| py-hello | freebsd/amd64 | 37.0 MB | 37.0 MB |
| py-hello | illumos/amd64 | 35.0 MB | 35.0 MB |
| py-hello | wasip1/wasm | 16.0 MB | 16.0 MB |
| py-hello | windows/amd64 | 148.4 MB | 26.0 MB |

Sizes are compressed. A native variant of a Go program is the same size on
every OS, about 3 MB for unc-hello and 22 MB for Caddy. The Windows variants
look large because they sit on `nanoserver:ltsc2022` (122 MB), which lets
the same image run as a Windows container; the agent's own runtime skips
those base layers (they are counted in the config label
`dev.uncontained.base-layers`), so a native Windows run downloads only the
3 to 26 MB of its own layers.

The layers are reproducible (sorted entries, owner 0, timestamps at the
epoch), so files that are the same in every variant produce the same layer
digest and are stored once: Caddy's configuration layer and py-hello's
application layer are each shared by all their variants. The whole Caddy
index, seven operating systems, takes 10 distinct layers in the registry.

## Where the cost goes when a variant cannot be built

When the program cannot be built for the target, `unc convert` ships the
Linux rootfs with blink, an x86-64 emulator; [convert-coverage.md](convert-coverage.md)
lists which of the top 50 images need it and what the emulator costs against
a native interpreter.
