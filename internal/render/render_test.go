package render

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"testing"
	"time"

	"github.com/jdqniel/hook-replay/internal/store"
)

func TestBody(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(`{"a":1}`))
	_ = zw.Close()
	for _, tc := range []struct {
		name, encoding, body, want string
	}{
		{"json", "", `{"n":12345678901234567890}`, "{\n  \"n\": 12345678901234567890\n}"},
		{"gzip", "gzip", gz.String(), "{\n  \"a\": 1\n}"},
		{"false gzip", "gzip", "plain", "plain"},
		{"binary", "", "\x00\x01", "<2B of binary data>"},
		{"terminal escapes", "", "a\x1b[2Jb\u009bc\n", `a\x1b[2Jb\x9bc`},
	} {
		h := http.Header{"Content-Encoding": {tc.encoding}}
		if got := string(Body(h, []byte(tc.body))); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLine(t *testing.T) {
	r := &store.Request{ID: 12, Method: "POST", Path: "/webhooks/stripe"}
	if got := Palette(false).Line(r, 200, 42*time.Millisecond, ""); got != "#12 POST /webhooks/stripe -> 200 (42ms)" {
		t.Error(got)
	}
	if got := Palette(true).Line(r, 200, 0, ""); !bytes.Contains([]byte(got), []byte("\x1b[32m200\x1b[0m")) {
		t.Errorf("no color: %q", got)
	}
}
