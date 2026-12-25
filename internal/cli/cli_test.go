package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jdqniel/hook-replay/internal/store"
)

// buffer is a bytes.Buffer that a running listener and the test can share.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type result struct {
	code           int
	stdout, stderr string
}

func exec(t *testing.T, db, stdin string, args ...string) result {
	t.Helper()
	var out, errOut buffer
	code := run(context.Background(), append([]string{"--db", db}, args...), strings.NewReader(stdin), &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

func (r result) want(t *testing.T, code int, parts ...string) {
	t.Helper()
	if r.code != code {
		t.Errorf("exit code %d, want %d\nstderr: %s", r.code, code, r.stderr)
	}
	for _, p := range parts {
		if !strings.Contains(r.stdout+r.stderr, p) {
			t.Errorf("output lacks %q:\n%s%s", p, r.stdout, r.stderr)
		}
	}
}

var listening = regexp.MustCompile(`listening on (http://[^\s,]+)`)

// startListener runs the real listen command on a free port. The returned
// function stops it and gives back its output.
func startListener(t *testing.T, db string, args ...string) (url string, stop func() string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut buffer
	done := make(chan int, 1)
	go func() {
		done <- run(ctx, append([]string{"listen", "--db", db, "--port", "0"}, args...), nil, &out, &errOut)
	}()
	stop = sync.OnceValue(func() string {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("listen exited with %d: %s", code, errOut.String())
		}
		return out.String()
	})
	t.Cleanup(func() { stop() })
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if m := listening.FindStringSubmatch(errOut.String()); m != nil {
			return m[1], stop
		}
	}
	t.Fatalf("listener did not start: %s", errOut.String())
	return "", nil
}

func post(t *testing.T, url, body string, headers ...string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b), res.Header
}

func dbPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "hooks.db")
}

func TestCaptureWithoutForward(t *testing.T) {
	db := dbPath(t)
	url, stop := startListener(t, db, "--tag", "stripe")
	const body = `{"id":"evt_1",  "amount":10}`
	if code, got, _ := post(t, url+"/webhooks/stripe?v=1", body, "Stripe-Signature", "t=1,v1=abc"); code != 200 || got != "" {
		t.Errorf("sender got %d %q", code, got)
	}
	if out := stop(); !regexp.MustCompile(`^#1 POST /webhooks/stripe -> 200 \(\d+ms\)\n$`).MatchString(out) {
		t.Errorf("log: %q", out)
	}

	exec(t, db, "", "show", "last").want(t, 0, "#1 POST /webhooks/stripe?v=1", "Tag       stripe",
		"Stripe-Signature: t=1,v1=abc", "{\n  \"id\": \"evt_1\",\n  \"amount\": 10\n}", "not forwarded or replayed yet")
	exec(t, db, "", "show", "1", "--body").want(t, 0)
	if r := exec(t, db, "", "show", "1", "--headers"); strings.Contains(r.stdout, "evt_1") || !strings.Contains(r.stdout, "Stripe-Signature") {
		t.Errorf("show --headers: %s", r.stdout)
	}
	if r := exec(t, db, "", "show", "--body", "#1"); r.stdout != "{\n  \"id\": \"evt_1\",\n  \"amount\": 10\n}\n" {
		t.Errorf("show --body: %q", r.stdout)
	}

	var fixture struct {
		Method, Path, Query, Body string
		Headers                   http.Header
		Response                  any
	}
	for _, args := range [][]string{{"show", "last", "--json"}, {"export", "last", "--format", "json"}} {
		r := exec(t, db, "", args...)
		if err := json.Unmarshal([]byte(r.stdout), &fixture); err != nil {
			t.Fatal(err)
		}
		if fixture.Body != body || fixture.Path != "/webhooks/stripe" || fixture.Query != "v=1" || fixture.Response != nil {
			t.Errorf("%v: %+v", args, fixture)
		}
	}
	exec(t, db, "", "export", "last", "--format", "curl", "--to", "http://localhost:3000").want(t, 0,
		"curl -X POST 'http://localhost:3000/webhooks/stripe?v=1'", "-H 'Stripe-Signature: t=1,v1=abc'", "--data-raw '"+body+"'")
	exec(t, db, "", "export", "last", "--format", "http").want(t, 0, "POST /webhooks/stripe?v=1 HTTP/1.1\r\n", "\r\n\r\n"+body)
}

func TestCaptureWithForward(t *testing.T) {
	db := dbPath(t)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("X-App", r.Header.Get("X-Sig"))
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(r.RequestURI + " " + string(b)))
	}))
	defer app.Close()
	url, stop := startListener(t, db, "--forward", app.URL+"/api")
	code, got, header := post(t, url+"/hook?a=1", "payload", "X-Sig", "s1")
	if code != http.StatusAccepted || got != "/api/hook?a=1 payload" || header.Get("X-App") != "s1" {
		t.Errorf("sender got %d %q %v", code, got, header)
	}
	app.Close()
	if code, _, _ := post(t, url+"/hook", "x"); code != http.StatusBadGateway {
		t.Errorf("with the app down the sender got %d", code)
	}
	if out := stop(); !strings.Contains(out, "#1 POST /hook -> 202") || !strings.Contains(out, "#2 POST /hook -> failed") {
		t.Errorf("log: %s", out)
	}
	exec(t, db, "", "show", "1").want(t, 0, "202 from "+app.URL+"/api/hook?a=1 (forward", "X-App: s1")
	exec(t, db, "", "show", "2").want(t, 0, "failed from "+app.URL+"/api/hook (forward")
}

func TestListFilters(t *testing.T) {
	db := dbPath(t)
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []store.Request{
		{Method: "POST", Path: "/webhooks/stripe", Tag: "stripe"},
		{Method: "POST", Path: "/webhooks/github", Tag: "github"},
		{Method: "GET", Path: "/health"},
	} {
		if err := s.AddRequest(context.Background(), &r); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	for _, tc := range []struct {
		args string
		want []int64
	}{
		{"", []int64{3, 2, 1}},
		{"--limit 2", []int64{3, 2}},
		{"--tag stripe", []int64{1}},
		{"--method post", []int64{2, 1}},
		{"--path /webhooks", []int64{2, 1}},
		{"--path /webhooks --tag github --method POST", []int64{2}},
		{"--tag nope", nil},
	} {
		r := exec(t, db, "", append([]string{"list", "--json"}, strings.Fields(tc.args)...)...)
		var got []store.Summary
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got == nil {
			t.Fatalf("%s: %v %q", tc.args, err, r.stdout)
		}
		var ids []int64
		for _, m := range got {
			ids = append(ids, m.ID)
		}
		if len(ids) != len(tc.want) {
			t.Errorf("%q: got %v, want %v", tc.args, ids, tc.want)
			continue
		}
		for i := range ids {
			if ids[i] != tc.want[i] {
				t.Errorf("%q: got %v, want %v", tc.args, ids, tc.want)
			}
		}
	}
	exec(t, db, "", "list").want(t, 0, "ID  RECEIVED", "/webhooks/github  github")
	exec(t, db, "", "list", "--limit", "0").want(t, 2)
}

func TestReplay(t *testing.T) {
	db := dbPath(t)
	var fixed bool
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if !fixed {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"uri": r.RequestURI, "sig": r.Header.Get("Stripe-Signature"), "env": r.Header.Get("X-Env"), "body": string(b),
		})
	}))
	defer app.Close()
	url, stop := startListener(t, db, "--forward", app.URL)
	const body = `{"id": "evt_1", "data": {"n": 1}}`
	post(t, url+"/hook?a=1", body, "Stripe-Signature", "abc")
	stop()

	exec(t, db, "", "replay", "last", "--to", app.URL, "--diff").want(t, 0, "#1 POST /hook -> 500", "Same status and body as the forward")
	fixed = true

	// Unmodified: the exact bytes, not re-encoded JSON.
	r := exec(t, db, "", "replay", "1", "--to", app.URL)
	r.want(t, 0, "-> 200", `"uri": "/hook?a=1"`, `"sig": "abc"`, `"body": "{\"id\": \"evt_1\", \"data\": {\"n\": 1}}"`)

	r = exec(t, db, "", "replay", "1", "--to", app.URL, "--header", "X-Env: test", "--set-json", "data.n=2", "--set-json", "id=evt_2")
	r.want(t, 0, `"env": "test"`, `"body": "{\"data\":{\"n\":2},\"id\":\"evt_2\"}"`, "Stripe-Signature no longer matches")

	exec(t, db, "", "replay", "1", "--to", app.URL, "--diff").want(t, exitDiffers, "- status 500", "+ status 200", `-   "error": "boom"`)
	exec(t, db, "", "show", "1").want(t, 0, "200 from "+app.URL+"/hook?a=1 (replay")

	var shown struct{ Body string }
	if err := json.Unmarshal([]byte(exec(t, db, "", "show", "1", "--json").stdout), &shown); err != nil || shown.Body != body {
		t.Errorf("overrides changed the recording: %q %v", shown.Body, err)
	}

	app.Close()
	exec(t, db, "", "replay", "1", "--to", app.URL).want(t, exitFailure, "-> failed", "no response from "+app.URL)
}

func TestReplayDiffWithoutBaseline(t *testing.T) {
	db := dbPath(t)
	app := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer app.Close()
	url, stop := startListener(t, db)
	post(t, url, "x")
	stop()
	exec(t, db, "", "replay", "last", "--to", app.URL, "--diff").want(t, 0, "now the baseline")
	exec(t, db, "", "replay", "last", "--to", app.URL, "--diff").want(t, 0, "Same status and body as the replay")
}

func TestClear(t *testing.T) {
	db := dbPath(t)
	s, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{0, 24 * time.Hour, 10 * 24 * time.Hour} {
		if err := s.AddRequest(context.Background(), &store.Request{ReceivedAt: time.Now().Add(-age), Method: "POST", Path: "/"}); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	exec(t, db, "", "clear", "--before", "7d").want(t, 1, "Delete 1 webhook older than 7d?", "nothing deleted")
	exec(t, db, "y\n", "clear", "--before", "7d").want(t, 0, "Deleted 1 webhook older than 7d.")
	exec(t, db, "", "clear", "--before", "7d", "--yes").want(t, 0, "No webhooks older than 7d")
	exec(t, db, "", "clear", "--yes").want(t, 0, "Deleted 2 webhooks.")
	for _, bad := range []string{"7", "-3h", "xd", "99999d", "d"} {
		exec(t, db, "", "clear", "--yes", "--before", bad).want(t, 2, "not an age")
	}
}

func TestUsageErrors(t *testing.T) {
	db := dbPath(t)
	for _, args := range []string{
		"", "bogus", "show", "show 1 2", "show abc", "list extra", "list --bogus", "replay 1", "replay 1 --to localhost:3000",
		"export 1", "export 1 --format yaml", "export 1 --format json --to http://x", "listen --forward nope",
		"listen --forward http://localhost:4040",
	} {
		exec(t, db, "", strings.Fields(args)...).want(t, 2, "--help")
	}
	exec(t, db, "", "show", "last").want(t, 1, "no webhooks recorded yet")
	exec(t, db, "", "show", "7").want(t, 1, "webhook #7 not found")
	exec(t, db, "", "replay", "--help").want(t, 0, "Usage:")
	exec(t, db, "", "--version").want(t, 0, "hook-replay")
}
