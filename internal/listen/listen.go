// Package listen captures incoming webhooks and optionally forwards them.
package listen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/jdqniel/hook-replay/internal/render"
	"github.com/jdqniel/hook-replay/internal/replay"
	"github.com/jdqniel/hook-replay/internal/store"
)

// MaxBody caps a captured body. GitHub, the largest common sender, stops at 25 MB.
const MaxBody = 32 << 20

// Handler records every request it receives.
type Handler struct {
	Store   *store.Store
	Tag     string
	Forward *url.URL // nil answers 200 without forwarding
	Timeout time.Duration
	Log     io.Writer
	Palette render.Palette

	mu sync.Mutex // serializes Log
}

func (h *Handler) logf(format string, args ...any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, _ = fmt.Fprintf(h.Log, format+"\n", args...)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		code := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		h.logf("%s %s not recorded: %v", r.Method, r.URL.EscapedPath(), err)
		http.Error(w, "hook-replay: "+err.Error(), code)
		return
	}
	req := &store.Request{
		ReceivedAt:  start,
		Method:      r.Method,
		Host:        r.Host,
		Path:        r.URL.EscapedPath(),
		Query:       r.URL.RawQuery,
		Headers:     r.Header.Clone(),
		Body:        body,
		ContentType: r.Header.Get("Content-Type"),
		Tag:         h.Tag,
	}
	// Senders hang up early. The capture and the delivery must finish anyway.
	ctx := context.WithoutCancel(r.Context())
	if err := h.Store.AddRequest(ctx, req); err != nil {
		h.logf("%s %s not recorded: %v", r.Method, req.Path, err)
		http.Error(w, "hook-replay: could not record the request", http.StatusInternalServerError)
		return
	}
	if h.Forward == nil {
		w.WriteHeader(http.StatusOK)
		h.logf("%s", h.Palette.Line(req, http.StatusOK, time.Since(start), ""))
		return
	}

	sendCtx, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()
	a := replay.Send(sendCtx, h.Forward, req, store.Forward)
	if err := h.Store.AddAttempt(ctx, a); err != nil {
		h.logf("#%d response not recorded: %v", req.ID, err)
	}
	h.logf("%s", h.Palette.Line(req, a.Status, a.Duration, a.Error))
	if a.Status == 0 {
		http.Error(w, "hook-replay: forward failed: "+a.Error, http.StatusBadGateway)
		return
	}
	for name, values := range replay.EndToEnd(a.Headers) {
		w.Header()[name] = values
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}
