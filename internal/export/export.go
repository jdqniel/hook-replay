// Package export turns a captured webhook into something reusable elsewhere.
package export

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jdqniel/hook-replay/internal/render"
	"github.com/jdqniel/hook-replay/internal/replay"
	"github.com/jdqniel/hook-replay/internal/store"
)

// maxArg stays under Linux's 128 KB limit for a single argument.
const maxArg = 100 << 10

// Curl returns a shell command that sends r to base.
func Curl(r *store.Request, base *url.URL) (string, error) {
	u, err := replay.Join(base, r.Path, r.Query)
	if err != nil {
		return "", err
	}
	first := "curl"
	if r.Method == http.MethodHead {
		first += " --head"
	} else {
		first += " -X " + r.Method
	}
	if strings.ContainsAny(u.String(), "[]{}") {
		first += " --globoff"
	}
	if strings.Contains(u.EscapedPath(), "/.") {
		first += " --path-as-is"
	}
	args := []string{first + " " + quote(u.String())}
	headers := replay.EndToEnd(r.Headers)
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		for _, v := range headers[name] {
			if v == "" {
				args = append(args, "-H "+quote(name+";")) // curl's syntax for an empty header
			} else {
				args = append(args, "-H "+quote(name+": "+v))
			}
		}
	}
	prefix := ""
	if len(r.Body) > 0 {
		if headers.Get("Content-Type") == "" {
			args = append(args, "-H 'Content-Type:'") // stop curl from adding its own
		}
		if render.IsText(r.Body) && len(r.Body) <= maxArg {
			args = append(args, "--data-raw "+quote(string(r.Body)))
		} else {
			prefix = "echo " + quote(base64.StdEncoding.EncodeToString(r.Body)) + " | base64 --decode | "
			args = append(args, "--data-binary @-")
		}
	}
	return prefix + strings.Join(args, " \\\n  ") + "\n", nil
}

// quote wraps s for a POSIX shell.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// HTTP returns r as a raw HTTP/1.1 message.
func HTTP(r *store.Request) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\n", r.Method, r.URI(), r.Host)
	headers := replay.EndToEnd(r.Headers)
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		for _, v := range headers[name] {
			fmt.Fprintf(&b, "%s: %s\r\n", name, v)
		}
	}
	if len(r.Body) > 0 || r.Headers.Get("Content-Length") != "" {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(r.Body))
	}
	b.WriteString("\r\n")
	b.Write(r.Body)
	return b.Bytes()
}
