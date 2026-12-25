// Package cli implements the hook-replay command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/jdqniel/hook-replay/internal/render"
	"github.com/jdqniel/hook-replay/internal/store"
)

// Version is set at release time with -ldflags.
var Version = ""

const (
	exitFailure = 1
	exitUsage   = 2
	exitDiffers = 3
)

const usage = `hook-replay records webhooks locally so you can inspect and replay them
without going back to the provider's dashboard.

Usage:
  hook-replay listen [--port 4040] [--host 127.0.0.1] [--forward <url>] [--timeout 30s] [--tag <tag>]
  hook-replay list   [--limit 20] [--tag <tag>] [--method <method>] [--path <text>] [--json]
  hook-replay show   <id|last> [--headers] [--body] [--json]
  hook-replay replay <id|last> --to <url> [--header K:V]... [--set-json key=val]... [--timeout 30s] [--diff]
  hook-replay export <id|last> --format <curl|json|http> [--to <url>]
  hook-replay clear  [--before 7d] [--yes]
  hook-replay --version

The recorded path and query are appended to --forward and --to URLs.
--header with an empty value removes the header. --set-json takes dotted paths
such as data.object.id=evt_1 and re-encodes the body.

Every command accepts --db <file>. The default is $HOOK_REPLAY_DB, then
~/.local/share/hook-replay/hooks.db.

Exit codes: 0 ok, 1 failure, 2 usage error, 3 replay --diff found differences.
`

// usageError is a mistake in how the command was invoked.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func usagef(format string, args ...any) error {
	return usageError{fmt.Sprintf(format, args...)}
}

var errDiffers = errors.New("responses differ")

type app struct {
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
	palette render.Palette
	dbPath  string
}

// Main runs hook-replay and returns the process exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, args, stdin, stdout, stderr)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr, palette: render.PaletteFor(stdout), dbPath: os.Getenv("HOOK_REPLAY_DB")}
	err := a.dispatch(ctx, args)
	var ue usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		_, _ = io.WriteString(stdout, usage)
		return 0
	case errors.Is(err, errDiffers):
		return exitDiffers
	case errors.As(err, &ue):
		a.logf("%v", err)
		_, _ = fmt.Fprintln(stderr, `Run "hook-replay --help" for usage.`)
		return exitUsage
	default:
		a.logf("%v", err)
		return exitFailure
	}
}

func (a *app) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(a.stderr, "hook-replay: "+format+"\n", args...)
}

func (a *app) dispatch(ctx context.Context, args []string) error {
	fs := a.flags("hook-replay")
	showVersion := fs.Bool("version", false, "")
	if err := fs.Parse(args); err != nil {
		return flagError(err)
	}
	if *showVersion {
		_, err := fmt.Fprintln(a.stdout, "hook-replay", version())
		return err
	}
	if fs.NArg() == 0 {
		return usagef("no command given")
	}
	commands := map[string]func(context.Context, []string) error{
		"listen": a.listen,
		"list":   a.list,
		"show":   a.show,
		"replay": a.replay,
		"export": a.export,
		"clear":  a.clear,
	}
	name := fs.Arg(0)
	command, ok := commands[name]
	switch {
	case ok:
		return command(ctx, fs.Args()[1:])
	case name == "help":
		return flag.ErrHelp
	default:
		return usagef("unknown command %q", name)
	}
}

// flags returns a flag set with the options every command shares.
func (a *app) flags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // run prints errors and usage
	fs.StringVar(&a.dbPath, "db", a.dbPath, "")
	return fs
}

func flagError(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return err
	}
	return usageError{err.Error()}
}

// parse accepts flags before and after positional arguments, which package
// flag alone does not, and checks how many positionals were given.
func parse(fs *flag.FlagSet, args []string, positionals ...string) ([]string, error) {
	var got []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, flagError(err)
		}
		if fs.NArg() == 0 {
			break
		}
		got = append(got, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(got) < len(positionals) {
		return nil, usagef("%s: missing %s", fs.Name(), positionals[len(got)])
	}
	if len(got) > len(positionals) {
		return nil, usagef("%s: unexpected argument %q", fs.Name(), got[len(positionals)])
	}
	return got, nil
}

// repeated is a flag that can be given several times.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, ", ") }

func (r *repeated) Set(v string) error {
	*r = append(*r, v)
	return nil
}

func (a *app) open() (*store.Store, error) {
	path := a.dbPath
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, ".local", "share", "hook-replay", "hooks.db")
	}
	s, err := store.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open database: %w", err)
	}
	return s, nil
}

// find loads the webhook named by an <id|last> argument.
func find(ctx context.Context, s *store.Store, ref string) (*store.Request, error) {
	if ref == "last" {
		r, err := s.LastRequest(ctx)
		if errors.Is(err, store.ErrNotFound) {
			return nil, errors.New("no webhooks recorded yet")
		}
		return r, err
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(ref, "#"), 10, 64)
	if err != nil {
		return nil, usagef("%q is not a webhook id or \"last\"", ref)
	}
	r, err := s.Request(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("webhook #%d not found", id)
	}
	return r, err
}

func version() string {
	if Version != "" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
