package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jdqniel/hook-replay/internal/export"
	"github.com/jdqniel/hook-replay/internal/listen"
	"github.com/jdqniel/hook-replay/internal/render"
	"github.com/jdqniel/hook-replay/internal/replay"
	"github.com/jdqniel/hook-replay/internal/store"
)

const timeLayout = "2006-01-02 15:04:05"

func (a *app) listen(ctx context.Context, args []string) error {
	fs := a.flags("listen")
	port := fs.Int("port", 4040, "")
	host := fs.String("host", "127.0.0.1", "")
	forward := fs.String("forward", "", "")
	timeout := fs.Duration("timeout", 30*time.Second, "")
	tag := fs.String("tag", "", "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	h := &listen.Handler{Tag: *tag, Timeout: *timeout, Log: a.stdout, Palette: a.palette}
	if *forward != "" {
		target, err := replay.ParseTarget(*forward)
		if err != nil {
			return usagef("--forward: %v", err)
		}
		if *port != 0 && target.Port() == strconv.Itoa(*port) && isLoopback(target.Hostname()) {
			return usagef("--forward points back at hook-replay itself")
		}
		h.Forward = target
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	h.Store = s

	ln, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	banner := "listening on http://" + ln.Addr().String()
	if h.Forward != nil {
		banner += ", forwarding to " + h.Forward.Redacted()
	}
	a.logf("%s", banner)

	server := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	// Let deliveries in progress finish and be recorded.
	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(grace); err != nil {
		return fmt.Errorf("stopped with requests in progress: %w", err)
	}
	return nil
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func (a *app) list(ctx context.Context, args []string) error {
	fs := a.flags("list")
	var f store.Filter
	fs.IntVar(&f.Limit, "limit", 20, "")
	fs.StringVar(&f.Tag, "tag", "", "")
	fs.StringVar(&f.Method, "method", "", "")
	fs.StringVar(&f.Path, "path", "", "")
	asJSON := fs.Bool("json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if f.Limit < 1 {
		return usagef("--limit must be at least 1")
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	list, err := s.List(ctx, f)
	if err != nil {
		return err
	}
	if *asJSON {
		return render.JSON(a.stdout, list)
	}
	if len(list) == 0 {
		a.logf("no matching webhooks")
		return nil
	}
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tRECEIVED\tMETHOD\tPATH\tTAG\tSIZE\tLAST STATUS")
	for _, m := range list {
		tag, status := "-", "-"
		if m.Tag != "" {
			tag = m.Tag
		}
		if m.Attempts > 0 {
			status = render.Palette(false).Status(m.LastStatus)
		}
		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.ReceivedAt.Format(timeLayout),
			m.Method, render.Safe([]byte(m.Path)), tag, render.Size(m.Size), status)
	}
	return tw.Flush()
}

func (a *app) show(ctx context.Context, args []string) error {
	fs := a.flags("show")
	onlyHeaders := fs.Bool("headers", false, "")
	onlyBody := fs.Bool("body", false, "")
	asJSON := fs.Bool("json", false, "")
	pos, err := parse(fs, args, "<id|last>")
	if err != nil {
		return err
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	r, err := find(ctx, s, pos[0])
	if err != nil {
		return err
	}
	last, err := s.LastAttempt(ctx, r.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}

	if *asJSON {
		out := struct {
			render.Request
			Response *render.Response `json:"response"`
		}{Request: render.NewRequest(r)}
		if last != nil {
			out.Response = render.NewResponse(last)
		}
		return render.JSON(a.stdout, out)
	}

	w := bufio.NewWriter(a.stdout)
	p := a.palette
	if *onlyHeaders || *onlyBody {
		if *onlyHeaders {
			writeHeaders(w, p, r.Headers)
		}
		if *onlyHeaders && *onlyBody {
			_, _ = fmt.Fprintln(w)
		}
		if *onlyBody {
			writeBody(w, r.Headers, r.Body)
		}
		return w.Flush()
	}

	_, _ = fmt.Fprintf(w, "%s %s %s\n", p.Dim(fmt.Sprintf("#%d", r.ID)), p.Bold(r.Method), render.Safe([]byte(r.URI())))
	_, _ = fmt.Fprintf(w, "Received  %s\nHost      %s\n", r.ReceivedAt.Format(timeLayout), r.Host)
	if r.Tag != "" {
		_, _ = fmt.Fprintf(w, "Tag       %s\n", r.Tag)
	}
	_, _ = fmt.Fprintf(w, "Size      %s\n", render.Size(int64(len(r.Body))))
	_, _ = fmt.Fprintf(w, "\n%s\n", p.Bold("Headers"))
	writeHeaders(w, p, r.Headers)
	_, _ = fmt.Fprintf(w, "\n%s\n", p.Bold("Body"))
	writeBody(w, r.Headers, r.Body)
	_, _ = fmt.Fprintf(w, "\n%s\n", p.Bold("Latest response"))
	if last == nil {
		_, _ = fmt.Fprintln(w, "(none: not forwarded or replayed yet)")
		return w.Flush()
	}
	_, _ = fmt.Fprintf(w, "%s from %s (%s, %dms, %s)\n", p.Status(last.Status), last.TargetURL, last.Kind,
		last.Duration.Milliseconds(), last.CreatedAt.Format(timeLayout))
	if last.Error != "" {
		_, _ = fmt.Fprintln(w, last.Error)
		return w.Flush()
	}
	writeHeaders(w, p, last.Headers)
	_, _ = fmt.Fprintln(w)
	writeBody(w, last.Headers, last.Body)
	return w.Flush()
}

func writeHeaders(w io.Writer, p render.Palette, h http.Header) {
	for _, name := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[name] {
			_, _ = fmt.Fprintf(w, "%s %s\n", p.Dim(name+":"), render.Safe([]byte(v)))
		}
	}
}

func writeBody(w io.Writer, h http.Header, body []byte) {
	if len(body) == 0 {
		_, _ = fmt.Fprintln(w, "(empty)")
		return
	}
	_, _ = fmt.Fprintf(w, "%s\n", render.Body(h, body))
}

// signatureHeaders authenticate the exact body, so editing it breaks them.
var signatureHeaders = []string{
	"Stripe-Signature", "X-Hub-Signature-256", "X-Hub-Signature", "Svix-Signature", "Webhook-Signature", "X-Shopify-Hmac-Sha256",
}

func (a *app) replay(ctx context.Context, args []string) error {
	fs := a.flags("replay")
	to := fs.String("to", "", "")
	timeout := fs.Duration("timeout", 30*time.Second, "")
	diff := fs.Bool("diff", false, "")
	var headers, sets repeated
	fs.Var(&headers, "header", "")
	fs.Var(&sets, "set-json", "")
	pos, err := parse(fs, args, "<id|last>")
	if err != nil {
		return err
	}
	if *to == "" {
		return usagef("replay: --to is required, e.g. --to http://localhost:3000")
	}
	target, err := replay.ParseTarget(*to)
	if err != nil {
		return usagef("--to: %v", err)
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	r, err := find(ctx, s, pos[0])
	if err != nil {
		return err
	}

	if len(sets) > 0 {
		if r.Body, err = replay.SetJSON(r.Body, sets); err != nil {
			return err
		}
		for _, name := range signatureHeaders {
			if r.Headers.Get(name) != "" {
				a.logf("warning: --set-json changed the body, so %s no longer matches it", name)
			}
		}
	}
	if r.Headers == nil {
		r.Headers = http.Header{}
	}
	if err := replay.SetHeaders(r.Headers, headers); err != nil {
		return usageError{err.Error()}
	}

	// Read before sending: the new attempt must not become its own baseline.
	original, err := s.OriginalResponse(ctx, r.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	got := replay.Send(sendCtx, target, r, store.Replay)
	if err := s.AddAttempt(context.WithoutCancel(ctx), got); err != nil {
		return fmt.Errorf("cannot record the replay: %w", err)
	}
	_, _ = fmt.Fprintln(a.stdout, a.palette.Line(r, got.Status, got.Duration, ""))
	if got.Status == 0 {
		return fmt.Errorf("no response from %s: %s", got.TargetURL, got.Error)
	}
	if !*diff {
		if len(got.Body) > 0 {
			writeBody(a.stdout, got.Headers, got.Body)
		}
		return nil
	}
	return a.printDiff(original, got)
}

func (a *app) printDiff(original, got *store.Attempt) error {
	if original == nil {
		_, _ = fmt.Fprintln(a.stdout, "No earlier response to compare with. This one is now the baseline.")
		return nil
	}
	from := fmt.Sprintf("%s of %s", original.Kind, original.CreatedAt.Format(timeLayout))
	lines := replay.Diff(original, got)
	if len(lines) == 0 {
		_, _ = fmt.Fprintf(a.stdout, "Same status and body as the %s.\n", from)
		return nil
	}
	_, _ = fmt.Fprintf(a.stdout, "Differs from the %s:\n", from)
	for _, l := range lines {
		switch l[0] {
		case '-':
			l = a.palette.Red(l)
		case '+':
			l = a.palette.Green(l)
		}
		_, _ = fmt.Fprintln(a.stdout, l)
	}
	return errDiffers
}

func (a *app) export(ctx context.Context, args []string) error {
	fs := a.flags("export")
	format := fs.String("format", "", "")
	to := fs.String("to", "", "")
	pos, err := parse(fs, args, "<id|last>")
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"curl", "json", "http"}, *format) {
		return usagef("export: --format must be curl, json, or http")
	}
	if *to != "" && *format != "curl" {
		return usagef("export: --to only applies to --format curl")
	}
	var base *url.URL
	if *to != "" {
		if base, err = replay.ParseTarget(*to); err != nil {
			return usagef("--to: %v", err)
		}
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	r, err := find(ctx, s, pos[0])
	if err != nil {
		return err
	}
	switch *format {
	case "curl":
		if base == nil {
			base = &url.URL{Scheme: "http", Host: r.Host}
		}
		command, err := export.Curl(r, base)
		if err != nil {
			return err
		}
		_, err = io.WriteString(a.stdout, command)
		return err
	case "json":
		return render.JSON(a.stdout, render.NewRequest(r))
	default:
		_, err = a.stdout.Write(export.HTTP(r))
		return err
	}
}

func (a *app) clear(ctx context.Context, args []string) error {
	fs := a.flags("clear")
	before := fs.String("before", "", "")
	yes := fs.Bool("yes", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	cutoff, scope := time.Now().Add(time.Millisecond), ""
	if *before != "" {
		age, err := parseAge(*before)
		if err != nil {
			return usagef("--before: %v", err)
		}
		cutoff, scope = time.Now().Add(-age), " older than "+*before
	}
	s, err := a.open()
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	n, err := s.CountBefore(ctx, cutoff)
	if err != nil {
		return err
	}
	if n == 0 {
		_, _ = fmt.Fprintf(a.stdout, "No webhooks%s to delete.\n", scope)
		return nil
	}
	if !*yes {
		_, _ = fmt.Fprintf(a.stdout, "Delete %s%s? [y/N] ", count(n), scope)
		answer, _ := bufio.NewReader(a.stdin).ReadString('\n') // EOF means no
		if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
			return errors.New("nothing deleted (use --yes to skip the question)")
		}
	}
	if n, err = s.DeleteBefore(ctx, cutoff); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(a.stdout, "Deleted %s%s.\n", count(n), scope)
	return nil
}

func count(n int64) string {
	if n == 1 {
		return "1 webhook"
	}
	return fmt.Sprintf("%d webhooks", n)
}

// parseAge parses Go durations plus whole days ("7d") and weeks ("2w").
func parseAge(s string) (time.Duration, error) {
	units := map[byte]time.Duration{'d': 24 * time.Hour, 'w': 7 * 24 * time.Hour}
	if s != "" {
		if unit, ok := units[s[len(s)-1]]; ok {
			n, err := strconv.ParseUint(s[:len(s)-1], 10, 16)
			if err != nil || time.Duration(n) > 100*365*24*time.Hour/unit {
				return 0, fmt.Errorf("%q is not an age like 7d, 2w, or 12h", s)
			}
			return time.Duration(n) * unit, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is not an age like 7d, 2w, or 12h", s)
	}
	return d, nil
}
