// Package kube is a minimal Kubernetes REST client on net/http and
// encoding/json. It exists because client-go does not build for Plan 9
// (k8s.io/apimachinery/pkg/util/net: undefined: syscall.Errno), and the
// agent has to run there.
package kube

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Client talks to one API server with a bearer token.
type Client struct {
	Server string
	Token  string
	HTTP   *http.Client
	// Watch is the client for long-lived watch requests (no overall timeout).
	Watch *http.Client
	// TLS is the client's TLS configuration, for connections made outside
	// net/http (the agent's tunnel).
	TLS *tls.Config
	// UserAgent is sent with every request.
	UserAgent string
	// TokenFile, when set, is read again every TokenReload so that a
	// short-lived token (a projected ServiceAccount token, a CI OIDC
	// token) can be replaced on disk while the agent runs.
	TokenFile   string
	TokenReload time.Duration

	tokMu   sync.Mutex
	tokRead time.Time
}

// Config describes how to reach the API server.
type Config struct {
	Server             string
	Token              string
	TokenFile          string
	CAData             []byte
	InsecureSkipVerify bool
}

// New builds a Client. With no CA data the system roots are used, which is
// what a control plane behind a public TLS endpoint needs.
func New(c Config) (*Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: c.InsecureSkipVerify}
	if len(c.CAData) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(c.CAData) {
			return nil, errors.New("no certificates found in CA data")
		}
		tlsConfig.RootCAs = pool
	}
	transport := &http.Transport{
		TLSClientConfig:     tlsConfig,
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 15 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConnsPerHost: 4,
		ForceAttemptHTTP2:   true,
	}
	return &Client{
		Server:      strings.TrimRight(c.Server, "/"),
		Token:       c.Token,
		HTTP:        &http.Client{Transport: transport, Timeout: 30 * time.Second},
		Watch:       &http.Client{Transport: transport},
		TLS:         tlsConfig,
		TokenFile:   c.TokenFile,
		TokenReload: 30 * time.Second,
		tokRead:     time.Now(),
	}, nil
}

// LoadConfig reads the token and CA from files, as an agent started by a
// service manager would get them.
func LoadConfig(server, token, tokenFile, caFile string, insecure bool) (Config, error) {
	c := Config{Server: server, Token: strings.TrimSpace(token), InsecureSkipVerify: insecure}
	if c.Token == "" && tokenFile != "" {
		c.TokenFile = tokenFile
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return c, err
		}
		c.Token = strings.TrimSpace(string(b))
	}
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return c, err
		}
		c.CAData = b
	}
	return c, nil
}

// StatusError is a non-2xx answer from the API server.
type StatusError struct {
	Code    int
	Reason  string
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%d %s: %s", e.Code, e.Reason, e.Message)
}

// IsNotFound and the like inspect a StatusError.
func IsNotFound(err error) bool { return code(err) == http.StatusNotFound }
func IsConflict(err error) bool { return code(err) == http.StatusConflict }
func IsAlreadyExists(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == http.StatusConflict && se.Reason == "AlreadyExists"
}
func IsGone(err error) bool { return code(err) == http.StatusGone }

// IsStatus reports whether the API server answered with an error, as opposed
// to a connection that failed.
func IsStatus(err error) bool { return code(err) != 0 }

func code(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	return 0
}

// Do sends a request with an optional JSON body and decodes a JSON answer
// into out (if not nil).
func (c *Client) Do(ctx context.Context, method, path, contentType string, body, out any) error {
	var rd io.Reader
	if body != nil {
		switch b := body.(type) {
		case []byte:
			rd = bytes.NewReader(b)
		default:
			buf, err := json.Marshal(body)
			if err != nil {
				return err
			}
			rd = bytes.NewReader(buf)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Server+path, rd)
	if err != nil {
		return err
	}
	c.header(req)
	if body != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return decodeStatus(resp.StatusCode, data)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *Client) token() string {
	c.tokMu.Lock()
	defer c.tokMu.Unlock()
	if c.TokenFile != "" && time.Since(c.tokRead) > c.TokenReload {
		c.tokRead = time.Now()
		if b, err := os.ReadFile(c.TokenFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			c.Token = strings.TrimSpace(string(b))
		}
	}
	return c.Token
}

// Header returns the headers of an authenticated request: the bearer
// token and the user agent.
func (c *Client) Header() http.Header {
	h := http.Header{}
	if t := c.token(); t != "" {
		h.Set("Authorization", "Bearer "+t)
	}
	if c.UserAgent != "" {
		h.Set("User-Agent", c.UserAgent)
	}
	return h
}

func (c *Client) header(req *http.Request) {
	if t := c.token(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	req.Header.Set("Accept", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
}

func decodeStatus(code int, data []byte) error {
	var st struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &st) != nil || st.Message == "" {
		st.Message = strings.TrimSpace(string(data))
		if len(st.Message) > 300 {
			st.Message = st.Message[:300]
		}
	}
	return &StatusError{Code: code, Reason: st.Reason, Message: st.Message}
}

func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.Do(ctx, http.MethodGet, path, "", nil, out)
}
func (c *Client) Create(ctx context.Context, path string, obj, out any) error {
	return c.Do(ctx, http.MethodPost, path, "", obj, out)
}
func (c *Client) Update(ctx context.Context, path string, obj, out any) error {
	return c.Do(ctx, http.MethodPut, path, "", obj, out)
}
func (c *Client) MergePatch(ctx context.Context, path string, patch, out any) error {
	return c.Do(ctx, http.MethodPatch, path, "application/merge-patch+json", patch, out)
}
func (c *Client) Delete(ctx context.Context, path string) error {
	return c.Do(ctx, http.MethodDelete, path, "", nil, nil)
}

// Event is one watch event with the raw object.
type Event struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

// WatchOnce opens a watch at path (which must carry its query, without
// watch=), starting from resourceVersion, and calls fn for every event
// until the stream ends, ctx is done or fn fails. It asks for bookmarks so
// that a resumed watch on a slow link starts close to where it stopped.
// It returns the last resourceVersion seen.
func (c *Client) WatchOnce(ctx context.Context, path, resourceVersion string, timeout time.Duration, fn func(Event) error) (string, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	q := url.Values{}
	q.Set("watch", "1")
	q.Set("allowWatchBookmarks", "true")
	q.Set("resourceVersion", resourceVersion)
	q.Set("timeoutSeconds", fmt.Sprint(int(timeout.Seconds())))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Server+path+sep+q.Encode(), nil)
	if err != nil {
		return resourceVersion, err
	}
	c.header(req)
	resp, err := c.Watch.Do(req)
	if err != nil {
		return resourceVersion, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resourceVersion, decodeStatus(resp.StatusCode, data)
	}
	dec := json.NewDecoder(bufio.NewReader(resp.Body))
	for {
		var ev Event
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return resourceVersion, nil
			}
			return resourceVersion, err
		}
		if ev.Type == "ERROR" {
			return resourceVersion, decodeStatus(http.StatusGone, ev.Object)
		}
		var m struct {
			Metadata struct {
				ResourceVersion string `json:"resourceVersion"`
			} `json:"metadata"`
		}
		if json.Unmarshal(ev.Object, &m) == nil && m.Metadata.ResourceVersion != "" {
			resourceVersion = m.Metadata.ResourceVersion
		}
		if ev.Type == "BOOKMARK" {
			continue
		}
		if err := fn(ev); err != nil {
			return resourceVersion, err
		}
	}
}

// Backoff is an exponential delay with a ceiling, for reconnects.
type Backoff struct {
	Min, Max time.Duration
	cur      time.Duration
}

func (b *Backoff) Next() time.Duration {
	if b.cur == 0 {
		b.cur = b.Min
	} else {
		b.cur *= 2
		if b.cur > b.Max {
			b.cur = b.Max
		}
	}
	return b.cur
}

func (b *Backoff) Reset() { b.cur = 0 }

// Sleep waits d or until ctx is done.
func Sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
