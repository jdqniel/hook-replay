# hook-replay

[![CI](https://github.com/jdqniel/hook-replay/actions/workflows/ci.yml/badge.svg)](https://github.com/jdqniel/hook-replay/actions/workflows/ci.yml)

Record a webhook once, replay it as often as you need. A local recorder, inspector, and replayer for Stripe, GitHub, MercadoPago, Clerk, WhatsApp, or anything else that sends HTTP. One binary, one SQLite file, no account.

```sh
go install github.com/jdqniel/hook-replay/cmd/hook-replay@latest
```

Needs Go 1.25+. There is no CGO, so it cross-compiles with plain `GOOS`/`GOARCH`. From a clone, `make build` writes `bin/hook-replay`.

## Quickstart

Put `hook-replay` between the sender and your app:

```console
$ hook-replay listen --port 4040 --forward http://localhost:3000 --tag stripe
hook-replay: listening on http://127.0.0.1:4040, forwarding to http://localhost:3000
#1 POST /webhooks/stripe -> 500 (12ms)
```

Your handler failed. Fix it, then send the same webhook again and compare:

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

Without `--forward`, `listen` records the webhook and answers `200`.

## Stripe and GitHub

**Stripe:** point the Stripe CLI at the recorder.

```sh
hook-replay listen --forward http://localhost:3000 --tag stripe
stripe listen --forward-to localhost:4040/webhooks/stripe
stripe trigger invoice.paid
```

**GitHub:** expose port 4040 with any tunnel and use its URL as the webhook URL.

```sh
hook-replay listen --forward http://localhost:3000 --tag github
cloudflared tunnel --url http://127.0.0.1:4040
```

Then work from the recordings:

```sh
hook-replay list --tag github
hook-replay show last
hook-replay replay 12 --to http://localhost:3000 --set-json action=closed
hook-replay export 12 --format json > testdata/push.json
```

### Signatures

An unmodified replay sends the original body bytes and signature headers, so HMAC checks still pass. Two exceptions:

- **Old timestamps.** Stripe's libraries reject signatures older than 5 minutes by default, and Svix (Clerk) does the same. Raise the tolerance in development to replay older events.
- **`--set-json`.** Changing the body invalidates its signature. `hook-replay` warns you, but does not re-sign.

## Commands

| Command | What it does |
| --- | --- |
| `listen [--port 4040] [--host 127.0.0.1] [--forward URL] [--timeout 30s] [--tag TAG]` | Record requests; with `--forward`, relay them and return the app's response |
| `list [--limit 20] [--tag TAG] [--method POST] [--path TEXT] [--json]` | List recordings, newest first; `--path` matches any part of the path |
| `show <id\|last> [--headers] [--body] [--json]` | Show the request and its latest response |
| `replay <id\|last> --to URL [--header K:V] [--set-json key=val] [--timeout 30s] [--diff]` | Send it again and record the result |
| `export <id\|last> --format curl\|json\|http [--to URL]` | Print a `curl` command, JSON fixture, or raw HTTP request; `--to` sets the curl target |
| `clear [--before 7d] [--yes]` | Delete recordings, all of them unless `--before` is given |

- The recorded path and query are appended to `--to` and `--forward`, so pass a base URL.
- `--header` and `--set-json` can be repeated. `--header K:` removes a header. `--set-json` takes dotted paths (`data.items.0.sku=abc`) and never changes the recording.
- `--diff` compares status and body with the first response recorded for that webhook: the live forward, or the first replay if there was none. JSON key order is ignored.
- Exit codes: `0` ok, `1` failure, `2` usage error, `3` `--diff` found differences.

## Data

Recordings live in `~/.local/share/hook-replay/hooks.db`. Override it with `--db` or `HOOK_REPLAY_DB`. Nothing leaves your machine except what you forward or replay.

Webhooks and exports contain signatures and customer data. The database is readable only by you (`0600`); review exported fixtures before committing them. Bodies are limited to 32 MB.

## Development

```sh
make check   # fmt, vet, lint, race tests, build
```

License: [MIT](LICENSE).
