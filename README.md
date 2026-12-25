# hook-replay

[![CI](https://github.com/jdqniel/hook-replay/actions/workflows/ci.yml/badge.svg)](https://github.com/jdqniel/hook-replay/actions/workflows/ci.yml)

`hook-replay` is a local webhook recorder, inspector, and replayer backed by a single SQLite file. Capture a webhook once from Stripe, GitHub, MercadoPago, Clerk, WhatsApp, or any other HTTP sender, and replay it against localhost as many times as you need while debugging. No cloud account or SaaS tunnel dashboard required.

## Install

Requires Go 1.25 or newer. It uses pure-Go SQLite with no CGO, so you can cross-compile with plain `GOOS` and `GOARCH`.

```sh
go install github.com/jdqniel/hook-replay/cmd/hook-replay@latest
```

From a local clone, `make build` writes the binary to `bin/hook-replay`.

## Quickstart

Put `hook-replay` in front of your local app:

```console
$ hook-replay listen --port 4040 --forward http://localhost:3000 --tag stripe
hook-replay: listening on http://127.0.0.1:4040, forwarding to http://localhost:3000
#1 POST /webhooks/stripe -> 500 (12ms)
```

Your handler returned `500`. Fix the bug, then replay the recorded request and diff the response against the original failure:

```console
$ hook-replay replay last --to http://localhost:3000 --diff
#1 POST /webhooks/stripe -> 200 (9ms)
Differs from the forward of 2026-12-25 14:14:40:
- status 500
+ status 200
  {
-   "error": "customer is null"
+   "received": true
  }
```

If you omit `--forward`, `listen` stores each incoming webhook and responds with `200 OK`.

## Working with Stripe and GitHub

### Stripe

Point the Stripe CLI at `hook-replay` instead of your app directly:

```sh
hook-replay listen --forward http://localhost:3000 --tag stripe
stripe listen --forward-to localhost:4040/webhooks/stripe
stripe trigger invoice.paid
```

### GitHub

Expose port 4040 with any tunnel and paste the public URL into your GitHub webhook settings:

```sh
hook-replay listen --forward http://localhost:3000 --tag github
cloudflared tunnel --url http://127.0.0.1:4040
```

Once events are stored, inspect, modify, replay, or export them offline:

```sh
hook-replay list --tag github
hook-replay show last
hook-replay replay 12 --to http://localhost:3000 --set-json action=closed
hook-replay export 12 --format json > testdata/push.json
```

### Signatures

An unmodified replay sends the exact original body bytes and signature headers, so HMAC verification keeps passing. Two caveats apply:

- **Timestamp windows.** Stripe SDKs reject signatures older than 5 minutes by default, and Svix (used by Clerk) does the same. Increase the tolerance in local development if you replay older recordings.
- **Edited payloads.** Using `--set-json` changes the body bytes and invalidates the original signature. `hook-replay` prints a warning and does not re-sign the request.

## Commands

| Command | Description |
| --- | --- |
| `listen [--port 4040] [--host 127.0.0.1] [--forward URL] [--timeout 30s] [--tag TAG]` | Record incoming HTTP requests. With `--forward`, proxy them and return your app's response. |
| `list [--limit 20] [--tag TAG] [--method POST] [--path TEXT] [--json]` | List recorded webhooks, newest first. `--path` matches any substring of the path. |
| `show <id\|last> [--headers] [--body] [--json]` | Print request metadata, headers, formatted body, and latest response. |
| `replay <id\|last> --to URL [--header K:V] [--set-json key=val] [--timeout 30s] [--diff]` | Re-send a recorded request and store the new response. |
| `export <id\|last> --format curl\|json\|http [--to URL]` | Export a recording as a `curl` command, JSON test fixture, or raw HTTP message. |
| `clear [--before 7d] [--yes]` | Delete stored recordings. Deletes all recordings unless you pass `--before`. |

A few details on flags and exit codes:

- Pass a base URL to `--to` and `--forward`. `hook-replay` appends the recorded path and query string automatically.
- You can repeat `--header` and `--set-json`. Pass `--header K:` to remove a header. `--set-json` accepts dotted paths such as `data.items.0.sku=abc` and leaves the stored recording unchanged.
- `--diff` compares the new status and body against the first response recorded for that webhook (the live forward, or the first replay if you captured without forwarding) and ignores JSON key order.
- Exit codes are `0` on success, `1` on runtime failure, `2` on invalid usage, and `3` when `--diff` finds differences.

## Storage and privacy

Recordings are stored in `~/.local/share/hook-replay/hooks.db`, which you can override with `--db` or `HOOK_REPLAY_DB`. Nothing leaves your machine except requests you explicitly forward or replay.

Because webhooks often contain signatures and customer data, `hook-replay` creates the SQLite file with `0600` permissions and binds `listen` to `127.0.0.1` by default. Review exported fixtures before committing them to git. Request bodies are capped at 32 MB.

## Development

```sh
make check   # runs fmt, vet, lint, race tests, and build
```

License: [MIT](LICENSE).
