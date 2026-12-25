// Package render formats captured data for people and for JSON output.
package render

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jdqniel/hook-replay/internal/store"
)

const maxDecoded = 64 << 20

// Decoded undoes gzip content encoding, returning body unchanged when it is
// not (valid) gzip.
func Decoded(h http.Header, body []byte) []byte {
	if !strings.EqualFold(h.Get("Content-Encoding"), "gzip") {
		return body
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return body
	}
	out, err := io.ReadAll(io.LimitReader(zr, maxDecoded))
	if err != nil {
		return body
	}
	return out
}

// Body returns a body ready for a terminal: decompressed, indented when it is
// JSON, and summarized when it is binary.
func Body(h http.Header, body []byte) []byte {
	body = Decoded(h, body)
	var buf bytes.Buffer
	if json.Indent(&buf, bytes.TrimSpace(body), "", "  ") == nil {
		return Safe(buf.Bytes())
	}
	if !IsText(body) {
		return fmt.Appendf(nil, "<%s of binary data>", Size(int64(len(body))))
	}
	return Safe(bytes.TrimRight(body, "\r\n"))
}

// IsText reports whether body can be shown or embedded as a string.
func IsText(body []byte) bool {
	return utf8.Valid(body) && bytes.IndexByte(body, 0) < 0
}

// Safe escapes control characters so that a payload cannot drive the terminal.
func Safe(b []byte) []byte {
	return bytes.Join(slices.Collect(func(yield func([]byte) bool) {
		for len(b) > 0 {
			r, n := utf8.DecodeRune(b)
			part := b[:n]
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				part = fmt.Appendf(nil, `\x%02x`, r)
			}
			if !yield(part) {
				return
			}
			b = b[n:]
		}
	}), nil)
}

// Hash returns a short SHA-256 of b.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Size formats a byte count.
func Size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%dB", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	}
}

// Request is the JSON form of a captured webhook. Body holds the exact bytes
// received, as text or base64 according to BodyEncoding.
type Request struct {
	ID           int64       `json:"id"`
	ReceivedAt   time.Time   `json:"received_at"`
	Tag          string      `json:"tag,omitempty"`
	Method       string      `json:"method"`
	Host         string      `json:"host"`
	Path         string      `json:"path"`
	Query        string      `json:"query,omitempty"`
	Headers      http.Header `json:"headers"`
	ContentType  string      `json:"content_type,omitempty"`
	Body         string      `json:"body"`
	BodyEncoding string      `json:"body_encoding"`
}

// Response is the JSON form of a delivery.
type Response struct {
	Kind         store.Kind  `json:"kind"`
	At           time.Time   `json:"at"`
	TargetURL    string      `json:"target_url"`
	Status       int         `json:"status,omitempty"`
	Headers      http.Header `json:"headers,omitempty"`
	Body         string      `json:"body"`
	BodyEncoding string      `json:"body_encoding"`
	DurationMS   int64       `json:"duration_ms"`
	Error        string      `json:"error,omitempty"`
}

// NewRequest converts r.
func NewRequest(r *store.Request) Request {
	body, encoding := encode(r.Body)
	return Request{
		ID: r.ID, ReceivedAt: r.ReceivedAt, Tag: r.Tag, Method: r.Method, Host: r.Host,
		Path: r.Path, Query: r.Query, Headers: r.Headers, ContentType: r.ContentType,
		Body: body, BodyEncoding: encoding,
	}
}

// NewResponse converts a.
func NewResponse(a *store.Attempt) *Response {
	body, encoding := encode(a.Body)
	return &Response{
		Kind: a.Kind, At: a.CreatedAt, TargetURL: a.TargetURL, Status: a.Status, Headers: a.Headers,
		Body: body, BodyEncoding: encoding, DurationMS: a.Duration.Milliseconds(), Error: a.Error,
	}
}

func encode(b []byte) (body, encoding string) {
	if IsText(b) {
		return string(b), "utf-8"
	}
	return base64.StdEncoding.EncodeToString(b), "base64"
}

// JSON writes v indented.
func JSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// Palette colors text, or leaves it alone when off.
type Palette bool

// PaletteFor enables color when w is a terminal and NO_COLOR is unset.
func PaletteFor(w io.Writer) Palette {
	f, ok := w.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	info, err := f.Stat()
	return Palette(err == nil && info.Mode()&os.ModeCharDevice != 0)
}

func (p Palette) wrap(code, s string) string {
	if !p {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// Bold styles s.
func (p Palette) Bold(s string) string { return p.wrap("1", s) }

// Dim styles s.
func (p Palette) Dim(s string) string { return p.wrap("2", s) }

// Red styles s.
func (p Palette) Red(s string) string { return p.wrap("31", s) }

// Green styles s.
func (p Palette) Green(s string) string { return p.wrap("32", s) }

// Yellow styles s.
func (p Palette) Yellow(s string) string { return p.wrap("33", s) }

// Status colors an HTTP status by class; 0 means no response.
func (p Palette) Status(code int) string {
	switch s := fmt.Sprint(code); {
	case code == 0:
		return p.Red("failed")
	case code < 300:
		return p.Green(s)
	case code < 500:
		return p.Yellow(s)
	default:
		return p.Red(s)
	}
}

// Line formats the one-line log of a delivery:
//
//	#12 POST /webhooks/stripe -> 200 (42ms)
func (p Palette) Line(r *store.Request, status int, d time.Duration, errText string) string {
	s := fmt.Sprintf("%s %s %s -> %s %s", p.Dim(fmt.Sprintf("#%d", r.ID)), p.Bold(r.Method),
		Safe([]byte(r.Path)), p.Status(status), p.Dim(fmt.Sprintf("(%dms)", d.Milliseconds())))
	if errText != "" {
		s += " " + p.Red(string(Safe([]byte(errText))))
	}
	return s
}
