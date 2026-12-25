package replay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jdqniel/hook-replay/internal/store"
)

func TestJoin(t *testing.T) {
	for _, tc := range []struct{ base, path, query, want string }{
		{"http://localhost:3000", "/hooks", "", "http://localhost:3000/hooks"},
		{"http://localhost:3000/", "/hooks", "a=1&b=%20", "http://localhost:3000/hooks?a=1&b=%20"},
		{"http://localhost:3000/api/", "/hooks/", "", "http://localhost:3000/api/hooks/"},
		{"http://localhost:3000", "/a%2Fb/%C3%B1", "", "http://localhost:3000/a%2Fb/%C3%B1"},
		{"http://localhost:3000", "//evil.test/x", "", "http://localhost:3000//evil.test/x"},
	} {
		base, err := ParseTarget(tc.base)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Join(base, tc.path, tc.query)
		if err != nil || got.String() != tc.want {
			t.Errorf("Join(%q, %q, %q) = %v, %v; want %s", tc.base, tc.path, tc.query, got, err, tc.want)
		}
	}
}

func TestParseTargetRejects(t *testing.T) {
	for _, raw := range []string{"", "localhost:3000", "ftp://host", "http://", "http://host?a=1", "http://host#x"} {
		if u, err := ParseTarget(raw); err == nil {
			t.Errorf("ParseTarget(%q) = %v, want an error", raw, u)
		}
	}
}

func TestSetJSON(t *testing.T) {
	const body = `{"id":12345678901234567890,"data":{"items":[{"sku":"a"}]},"html":"<b>"}`
	for _, tc := range []struct {
		name string
		set  []string
		want string
	}{
		{"string", []string{"id=evt_1"}, `{"data":{"items":[{"sku":"a"}]},"html":"<b>","id":"evt_1"}`},
		{"typed and nested", []string{"data.items.0.sku=null", "data.live=true"}, `{"data":{"items":[{"sku":null}],"live":true},"html":"<b>","id":12345678901234567890}`},
		{"creates parents", []string{"a.b=x=y"}, `{"a":{"b":"x=y"},"data":{"items":[{"sku":"a"}]},"html":"<b>","id":12345678901234567890}`},
	} {
		got, err := SetJSON([]byte(body), tc.set)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: got %s, %v\nwant %s", tc.name, got, err, tc.want)
		}
	}
	for _, bad := range []string{"novalue", "=x", "data.items.9.sku=x", "data.items.x=1", "html.x=1"} {
		if got, err := SetJSON([]byte(body), []string{bad}); err == nil {
			t.Errorf("SetJSON(%q) = %s, want an error", bad, got)
		}
	}
	if _, err := SetJSON([]byte("a=1"), []string{"a=2"}); err == nil {
		t.Error("a form body was accepted as JSON")
	}
}

func TestSetHeaders(t *testing.T) {
	h := http.Header{"X-A": {"1"}, "X-B": {"1"}, "X-C": {"1"}}
	if err := SetHeaders(h, []string{"x-a: 2", "X-A:3", "x-b:"}); err != nil {
		t.Fatal(err)
	}
	if want := (http.Header{"X-A": {"2", "3"}, "X-C": {"1"}}); !reflect.DeepEqual(h, want) {
		t.Errorf("got %v, want %v", h, want)
	}
	if err := SetHeaders(h, []string{"nocolon"}); err == nil {
		t.Error("a header without a colon was accepted")
	}
}

func TestSendAddsNothing(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	base, _ := ParseTarget(srv.URL)
	r := &store.Request{Method: "GET", Path: "/", Headers: http.Header{
		"X-One": {"a", "b"}, "Connection": {"X-Hop"}, "X-Hop": {"1"}, "Expect": {"100-continue"},
	}}
	a := Send(context.Background(), base, r, store.Replay)
	if a.Status != http.StatusFound {
		t.Errorf("redirect was followed: %d %s", a.Status, a.Error)
	}
	if want := (http.Header{"X-One": {"a", "b"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("target received %v, want %v", got, want)
	}
}

func TestSendTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	base, _ := ParseTarget(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if a := Send(ctx, base, &store.Request{Method: "GET", Path: "/"}, store.Replay); a.Status != 0 || a.Error != "timed out" {
		t.Errorf("got status %d, error %q", a.Status, a.Error)
	}
}

func TestDiff(t *testing.T) {
	resp := func(status int, body string) *store.Attempt {
		return &store.Attempt{Status: status, Body: []byte(body)}
	}
	if d := Diff(resp(200, `{"a":1,"b":2}`), resp(200, `{ "b": 2, "a": 1 }`)); d != nil {
		t.Errorf("equivalent JSON differs: %q", d)
	}
	want := []string{"- status 200", "+ status 500", "  {", `-   "a": 1,`, `+   "a": 9,`, `    "b": 2`, "  }"}
	if d := Diff(resp(200, `{"a":1,"b":2}`), resp(500, `{"a":9,"b":2}`)); !reflect.DeepEqual(d, want) {
		t.Errorf("got  %q\nwant %q", d, want)
	}
	if d := Diff(resp(200, "\x00\x01"), resp(200, "\x00\x02")); len(d) != 2 {
		t.Errorf("binary bodies of equal size: %q", d)
	}
	long := strings.Repeat("same\n", 50)
	want = []string{"  ...", "  same", "  same", "- x", "+ y", "  same", "  same", "  ..."}
	if d := Diff(resp(200, long+"x\n"+long+"end"), resp(200, long+"y\n"+long+"end")); !reflect.DeepEqual(d, want) {
		t.Errorf("got  %q\nwant %q", d, want)
	}
}
