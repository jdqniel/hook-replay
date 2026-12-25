// Package replay delivers captured webhooks to a target URL.
package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jdqniel/hook-replay/internal/store"
)

// MaxResponse caps how much of a response is read and stored.
const MaxResponse = 32 << 20

var client = &http.Client{
	Transport: transport(),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // a redirect is the response under test
	},
}

func transport() http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true // do not add an Accept-Encoding the sender never sent
	return t
}

// These describe the original connection, not the webhook.
var connectionHeaders = []string{
	"Connection", "Content-Length", "Expect", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

// EndToEnd returns a copy of h without connection-level headers.
func EndToEnd(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		out = http.Header{}
	}
	for _, v := range h.Values("Connection") {
		for name := range strings.SplitSeq(v, ",") {
			out.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range connectionHeaders {
		out.Del(name)
	}
	return out
}

// ParseTarget validates a base URL such as http://localhost:3000.
func ParseTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%q is not an http(s) URL like http://localhost:3000", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%q must not have a query or fragment; the recorded ones are used", raw)
	}
	return u, nil
}

// Join appends a recorded path and query to a base URL, keeping the original
// percent-encoding.
func Join(base *url.URL, path, query string) (*url.URL, error) {
	escaped := strings.TrimRight(base.EscapedPath(), "/") + "/" + strings.TrimPrefix(path, "/")
	plain, err := url.PathUnescape(escaped)
	if err != nil {
		return nil, err
	}
	u := *base
	u.Path, u.RawPath, u.RawQuery = plain, escaped, query
	return &u, nil
}

// Send delivers r to base. Delivery failures are reported in the returned
// Attempt, which is not yet stored.
func Send(ctx context.Context, base *url.URL, r *store.Request, kind store.Kind) *store.Attempt {
	a := &store.Attempt{RequestID: r.ID, Kind: kind, CreatedAt: time.Now(), TargetURL: base.Redacted()}
	start := time.Now()
	if err := send(ctx, base, r, a); err != nil {
		a.Status, a.Headers, a.Body = 0, nil, nil
		a.Error = reason(err)
	}
	a.Duration = time.Since(start)
	return a
}

func send(ctx context.Context, base *url.URL, r *store.Request, a *store.Attempt) error {
	u, err := Join(base, r.Path, r.Query)
	if err != nil {
		return err
	}
	a.TargetURL = u.Redacted()
	req, err := http.NewRequestWithContext(ctx, r.Method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return err
	}
	req.URL = u
	req.Header = EndToEnd(r.Headers)
	if host := req.Header.Get("Host"); host != "" { // only present as an override
		req.Host = host
		req.Header.Del("Host")
	}
	if _, ok := req.Header["User-Agent"]; !ok {
		req.Header["User-Agent"] = nil // suppress Go's default
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxResponse+1))
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if len(body) > MaxResponse {
		return fmt.Errorf("response is larger than %d MB", MaxResponse>>20)
	}
	a.Status, a.Headers, a.Body = res.StatusCode, res.Header, body
	return nil
}

func reason(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // the URL is stored separately
	}
	return err.Error()
}
