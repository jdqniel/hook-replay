package export

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/jdqniel/hook-replay/internal/store"
)

// The exported command is run by a real shell and curl, and must deliver the
// recorded bytes.
func TestCurlDeliversTheSameRequest(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "base64"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	type seen struct {
		method, uri string
		header      http.Header
		body        string
	}
	requests := make(chan seen, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		requests <- seen{r.Method, r.RequestURI, r.Header.Clone(), string(b)}
	}))
	defer srv.Close()
	base, _ := url.Parse(srv.URL)

	for name, body := range map[string]string{
		"quotes":     `{"msg":"it's $HOME \"!\" ` + "`id`" + `"}` + "\n",
		"at sign":    "@/etc/hosts",
		"binary":     "\x00\x01\xff",
		"very large": strings.Repeat("x", 300<<10),
		"empty":      "",
	} {
		t.Run(name, func(t *testing.T) {
			r := &store.Request{
				Method: "POST", Path: "/a/../b", Query: "f[0]=1&g={x,y}", Body: []byte(body),
				Headers: http.Header{"X-Sig": {"t=1,v1='abc'"}, "X-Empty": {""}, "Content-Length": {"999"}},
			}
			command, err := Curl(r, base)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-s")
			cmd.Stdin = strings.NewReader(command)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got := <-requests
			if got.method != "POST" || got.uri != r.URI() || got.body != body {
				t.Errorf("delivered %s %s with %d bytes", got.method, got.uri, len(got.body))
			}
			if got.header.Get("X-Sig") != "t=1,v1='abc'" || got.header["X-Empty"] == nil || got.header["Content-Type"] != nil {
				t.Errorf("headers: %v", got.header)
			}
		})
	}
}

func TestHTTP(t *testing.T) {
	r := &store.Request{
		Method: "POST", Host: "example.test", Path: "/hooks", Query: "a=1", Body: []byte("{}\n"),
		Headers: http.Header{"X-A": {"1", "2"}, "Content-Length": {"999"}, "Transfer-Encoding": {"chunked"}},
	}
	got, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(HTTP(r))))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(got.Body)
	if err != nil || string(body) != "{}\n" || got.Host != "example.test" || got.RequestURI != "/hooks?a=1" ||
		!reflect.DeepEqual(got.Header["X-A"], []string{"1", "2"}) {
		t.Errorf("%+v %q %v", got, body, err)
	}
}
