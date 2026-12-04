// unc-hello is a tiny HTTP service that answers with the operating system,
// architecture and host it runs on, and with the machine and isolation kind
// the uncontained agent passes in UNC_MACHINE and UNC_ISOLATION.
//
// It uses only the standard library so that it builds for every GOOS the
// uncontained images cover, including plan9 and wasip1.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// version is set with -ldflags "-X main.version=...".
var version = "dev"

type answer struct {
	Service   string `json:"service"`
	Version   string `json:"version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Hostname  string `json:"hostname"`
	Machine   string `json:"machine,omitempty"`
	Isolation string `json:"isolation,omitempty"`
	Run       string `json:"run,omitempty"`
	GoVersion string `json:"goVersion"`
	PID       int    `json:"pid"`
	Uptime    string `json:"uptime"`
}

var started = time.Now()

func current() answer {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown (" + err.Error() + ")"
	}
	return answer{
		Service:   "unc-hello",
		Version:   version,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Hostname:  host,
		Machine:   os.Getenv("UNC_MACHINE"),
		Isolation: os.Getenv("UNC_ISOLATION"),
		Run:       os.Getenv("UNC_RUN"),
		GoVersion: runtime.Version(),
		PID:       os.Getpid(),
		Uptime:    time.Since(started).Round(time.Second).String(),
	}
}

func (a answer) text() string {
	s := fmt.Sprintf("unc-hello %s: %s/%s on %s", a.Version, a.OS, a.Arch, a.Hostname)
	if a.Machine != "" {
		s += " machine=" + a.Machine
	}
	if a.Isolation != "" {
		s += " isolation=" + a.Isolation
	}
	return s + "\n"
}

func handler(w http.ResponseWriter, r *http.Request) {
	a := current()
	if r.URL.Query().Has("json") || r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(a)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, a.text())
}

// The counter is the service's state: a number in $UNC_STATE/count (the
// volume the uncontained agent packs into the Run's checkpoint and restores
// on the next machine), written through a temporary file so that a stop at
// any moment leaves either the old or the new value.
var countMu sync.Mutex

func stateFile() string {
	if d := os.Getenv("UNC_STATE"); d != "" {
		return filepath.Join(d, "count")
	}
	return ""
}

func readCount() int {
	b, err := os.ReadFile(stateFile())
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func bump() (int, error) {
	countMu.Lock()
	defer countMu.Unlock()
	f := stateFile()
	if f == "" {
		return 0, fmt.Errorf("UNC_STATE is not set")
	}
	n := readCount() + 1
	tmp := f + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(n)+"\n"), 0o644); err != nil {
		return 0, err
	}
	return n, os.Rename(tmp, f)
}

func countHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method == http.MethodGet && r.URL.Query().Has("peek") {
		fmt.Fprintf(w, "count=%d %s/%s machine=%s\n", readCount(), runtime.GOOS, runtime.GOARCH, os.Getenv("UNC_MACHINE"))
		return
	}
	n, err := bump()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fmt.Fprintf(w, "count=%d %s/%s machine=%s\n", n, runtime.GOOS, runtime.GOARCH, os.Getenv("UNC_MACHINE"))
}

func main() {
	addr := ":8080"
	if p := os.Getenv("PORT"); p != "" {
		addr = ":" + p
	}
	if l := os.Getenv("UNC_LISTEN"); l != "" {
		addr = l
	}
	flag.StringVar(&addr, "listen", addr, "address to listen on")
	once := flag.Bool("once", false, "print the answer to stdout and exit instead of serving HTTP")
	asJSON := flag.Bool("json", false, "with -once, print JSON")
	count := flag.Bool("count", false, "with -once, increment the counter in $UNC_STATE and print it")
	tick := flag.Duration("tick", 0, "while serving, also increment the counter every interval and log it")
	bench := flag.Int("bench", 0, "count the primes below N by trial division, print the time and exit (a CPU workload)")
	printEnv := flag.String("env", "", "print the environment variables with this prefix (\"*\" for all) and exit")
	cat := flag.Bool("cat", false, "print the files named as arguments and exit (1 if one is missing); absolute paths are taken below $UNC_ROOTFS when it is set")
	exit := flag.Int("exit", -1, "print a line and exit with this code")
	tty := flag.Bool("tty", false, "print whether stdin and stdout are terminals, and TERM, then exit")
	echo := flag.Bool("echo", false, "print every line read from stdin back with a prefix until end of input")
	accessLog := flag.Bool("access-log", false, "while serving, log every request")
	flag.Parse()

	// Checks for kubectl exec on the node provider's nodes.
	if *exit >= 0 {
		fmt.Printf("unc-hello %s/%s exiting with %d\n", runtime.GOOS, runtime.GOARCH, *exit)
		os.Exit(*exit)
	}
	if *tty {
		fmt.Printf("tty stdin=%v stdout=%v TERM=%s %s/%s\n", isTerminal(os.Stdin), isTerminal(os.Stdout), os.Getenv("TERM"), runtime.GOOS, runtime.GOARCH)
		return
	}
	if *echo {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			fmt.Printf("%s/%s got: %s\n", runtime.GOOS, runtime.GOARCH, sc.Text())
		}
		return
	}

	if *bench > 0 {
		t := time.Now()
		n := primes(*bench)
		fmt.Printf("bench primes<%d=%d in %.3f s %s/%s\n", *bench, n, time.Since(t).Seconds(), runtime.GOOS, runtime.GOARCH)
		return
	}

	// Checks for the conformance subset of the node provider (the upstream
	// e2e images have no FreeBSD or illumos builds).
	if *printEnv != "" {
		env := os.Environ()
		sort.Strings(env)
		for _, e := range env {
			if *printEnv == "*" || strings.HasPrefix(e, *printEnv) {
				fmt.Println(e)
			}
		}
		return
	}
	if *cat {
		rc := 0
		for _, f := range flag.Args() {
			p := f
			if r := os.Getenv("UNC_ROOTFS"); r != "" && strings.HasPrefix(f, "/") {
				p = filepath.Join(r, filepath.FromSlash(f))
			}
			b, err := os.ReadFile(p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
				rc = 1
				continue
			}
			fmt.Printf("%s=%s\n", f, strings.TrimRight(string(b), "\n"))
		}
		os.Exit(rc)
	}

	if *count {
		n, err := bump()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("count=%d %s/%s machine=%s\n", n, runtime.GOOS, runtime.GOARCH, os.Getenv("UNC_MACHINE"))
		return
	}
	if *once || !canListen {
		a := current()
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(a)
		} else {
			fmt.Print(a.text())
		}
		return
	}

	ln, err := listen(addr)
	if err != nil {
		log.Fatalf("listen %s: %v", addr, err)
	}
	log.Printf("unc-hello %s serving on %s (%s/%s)", version, ln.Addr(), runtime.GOOS, runtime.GOARCH)
	if stateFile() != "" {
		log.Printf("state %s: count=%d", stateFile(), readCount())
	}
	if *tick > 0 {
		go func() {
			for range time.Tick(*tick) {
				if n, err := bump(); err == nil {
					log.Printf("count=%d %s/%s machine=%s", n, runtime.GOOS, runtime.GOARCH, os.Getenv("UNC_MACHINE"))
				}
			}
		}()
	}
	http.HandleFunc("/", handler)
	http.HandleFunc("/count", countHandler)
	http.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	var h http.Handler = http.DefaultServeMux
	if *accessLog {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Printf("%s %s from %s", r.Method, r.URL.Path, r.RemoteAddr)
			http.DefaultServeMux.ServeHTTP(w, r)
		})
	}
	log.Fatal(http.Serve(ln, h))
}

// listenTCP is the default listener for every GOOS with sockets.
func listenTCP(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

// primes counts the primes below n by trial division: integer arithmetic
// and branches only, so the time measures how fast the CPU runs the code.
func primes(n int) int {
	c := 0
	for i := 2; i < n; i++ {
		p := true
		for d := 2; d*d <= i; d++ {
			if i%d == 0 {
				p = false
				break
			}
		}
		if p {
			c++
		}
	}
	return c
}

// isTerminal tells a character device (a terminal or console) from a
// pipe or file, on every system.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
