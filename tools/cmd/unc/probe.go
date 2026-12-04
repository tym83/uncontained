package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// cmdProbe checks that a service does real work, retrying until the
// timeout: an HTTP page is fetched (and contains --expect), or a Redis
// server answers PING and keeps a key it was given.
func cmdProbe(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: unc probe http URL | redis HOST:PORT")
	}
	kind, target := args[0], args[1]
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	expect := fs.String("expect", "", "text the HTTP answer must contain")
	timeout := fs.Duration("timeout", 60*time.Second, "how long to retry")
	_ = fs.Parse(args[2:])
	var check func() (string, error)
	switch kind {
	case "http":
		check = func() (string, error) { return probeHTTP(target, *expect) }
	case "redis":
		check = func() (string, error) { return probeRedis(target) }
	default:
		return fmt.Errorf("unknown probe %q", kind)
	}
	deadline := time.Now().Add(*timeout)
	t0 := time.Now()
	for {
		out, err := check()
		if err == nil {
			fmt.Printf("ok in %.1fs: %s\n", time.Since(t0).Seconds(), out)
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s %s: %w", kind, target, err)
		}
		time.Sleep(time.Second)
	}
}

func probeHTTP(url, expect string) (string, error) {
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %s", resp.Status)
	}
	if expect != "" && !strings.Contains(string(b), expect) {
		return "", fmt.Errorf("answer does not contain %q", expect)
	}
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return fmt.Sprintf("HTTP %d, %d bytes: %s", resp.StatusCode, len(b), s), nil
}

// probeRedis speaks RESP: PING, SET a key to a fresh value, GET it back.
func probeRedis(addr string) (string, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(conn)
	cmd := func(parts ...string) (string, error) {
		var b strings.Builder
		fmt.Fprintf(&b, "*%d\r\n", len(parts))
		for _, p := range parts {
			fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(p), p)
		}
		if _, err := io.WriteString(conn, b.String()); err != nil {
			return "", err
		}
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "-"):
			return "", errors.New(line[1:])
		case strings.HasPrefix(line, "$"):
			n, _ := strconv.Atoi(line[1:])
			if n < 0 {
				return "(nil)", nil
			}
			buf := make([]byte, n+2)
			if _, err := io.ReadFull(r, buf); err != nil {
				return "", err
			}
			return string(buf[:n]), nil
		}
		return line[1:], nil
	}
	pong, err := cmd("PING")
	if err != nil {
		return "", err
	}
	if pong != "PONG" {
		return "", fmt.Errorf("PING answered %q", pong)
	}
	val := "probe-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := cmd("SET", "unc:probe", val); err != nil {
		return "", err
	}
	got, err := cmd("GET", "unc:probe")
	if err != nil {
		return "", err
	}
	if got != val {
		return "", fmt.Errorf("GET returned %q, want %q", got, val)
	}
	info, _ := cmd("INFO", "server")
	ver := ""
	for _, l := range strings.Split(info, "\r\n") {
		if v, ok := strings.CutPrefix(l, "redis_version:"); ok {
			ver = " redis " + v
		}
		if v, ok := strings.CutPrefix(l, "os:"); ok {
			ver += " (" + v + ")"
		}
	}
	return "PING PONG, SET/GET " + val + ver, nil
}
