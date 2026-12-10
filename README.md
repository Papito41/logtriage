# logtriage

**Find what's broken, fast.** `logtriage` is a small, dependency-free Go web app and command-line tool for support and backend engineers. It does two jobs:

1. **Log triage** reads logs (plain text, logfmt or JSON) and groups similar errors together. "User 42 not found" and "user 97 not found" count as one problem, and groups are ranked by how often they happen.
2. **API health** checks many endpoints at the same time and reports status codes, latency and failures.

You can use both from the **web interface** (paste or drag in a log, enter URLs) or from the **terminal**.

I built it from my experience in L1 technical support. Most of my time on a ticket went into searching thousands of log lines and checking whether an API was up. This tool does both in one place.

## Web interface

```bash
go run . serve
# then open http://localhost:8080
```

- **Log Triage tab:** paste a log, drag a file onto the page, or click *Load sample log*, then click *Analyze log*. Click any row to see a real example line.
- **API Health tab:** enter one URL per line (up to 25) and click *Check endpoints*.

The HTML, CSS and JavaScript are compiled into the Go binary with `embed`, so the whole site is **one executable file** with nothing else to deploy.

### JSON API

| Endpoint | Body | Returns |
|---|---|---|
| `POST /api/triage` | `{"log": "...", "min_level": "warn", "top": 20}` | Level counts and ranked issue groups |
| `POST /api/health` | `{"urls": ["https://go.dev"], "slow_ms": 1000, "timeout_ms": 5000}` | Status, latency and result per URL |
| `GET /healthz` | | `{"status":"ok"}` for uptime checks |

Requests are limited to 10 MB and 25 URLs, and invalid input returns `400` with a clear error message.

### Deploy (Render)

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/Papito41/logtriage)

The included `render.yaml` builds the app and starts it with `./logtriage serve -block-private`. The server listens on the `PORT` environment variable automatically.

### Security

On a public deployment, `-block-private` stops the API health checker from reaching loopback, private-network and cloud-metadata addresses, which prevents server-side request forgery (SSRF). The check runs on the **resolved IP right before connecting**, so DNS tricks and redirects can't get around it. Without the flag (the default for local use) you can check `localhost` services while developing.

## Command line

## Example output

```text
$ logtriage triage testdata/app.log
Scanned 21 lines:  FATAL 1  ERROR 9  WARN 4  INFO 5  DEBUG 0  OTHER 2

Top 7 issue groups (level >= WARN):

#  COUNT  LEVEL  FIRST SEEN           LAST SEEN            PATTERN
1  4      ERROR  2026-03-01 10:00:04  2026-03-01 10:00:14  database timeout after <n> connecting to <ip>
2  3      ERROR  2026-03-01 10:00:02  2026-03-01 10:00:21  payment declined for customer <email> (order <n>)
3  2      ERROR  2026-03-01 10:00:07  2026-03-01 10:00:10  upstream call failed: GET <url> returned <n>
4  2      WARN   2026-03-01 10:00:09  2026-03-01 10:00:12  retrying request <uuid> (attempt <n>/<n>)
5  1      FATAL  2026-03-01 10:00:15  2026-03-01 10:00:15  out of memory: cannot allocate <n>
6  1      WARN   2026-03-01 10:00:13  2026-03-01 10:00:13  cache miss rate high
7  1      WARN   2026-03-01 10:00:03  2026-03-01 10:00:03  slow query took <n>: SELECT * FROM orders WHERE id = <n>

Examples:
  #1  database timeout after 5000ms connecting to 10.0.3.12:5432
  #2  payment declined for customer amy@example.com (order 7781)
  ...
```

```text
$ logtriage health https://go.dev https://example.com/does-not-exist
RESULT  STATUS  LATENCY  URL                                 DETAIL
OK      200     769ms    https://go.dev
FAIL    404     870ms    https://example.com/does-not-exist  404 Not Found

1/2 healthy, 0 slow
```

Four log lines about the same database timeout (with different IPs) become one row, so you can see the main problem straight away.

## Install

```bash
go install github.com/Papito41/logtriage@latest
# or build from source
go build -o logtriage .
```

## Usage

### triage

```bash
logtriage triage app.log                       # warnings and above, top 10
logtriage triage -min-level error -top 5 *.log
logtriage triage -json app.log > report.json   # machine-readable output
kubectl logs my-pod | logtriage triage         # reads stdin
```

| Flag | Default | Meaning |
|---|---|---|
| `-min-level` | `warn` | Lowest level to group: `debug`, `info`, `warn`, `error`, `fatal`, `all` |
| `-top` | `10` | How many groups to show |
| `-json` | `false` | Output JSON instead of a table |

The tool replaces these values with placeholders so that similar messages group together: numbers and durations (`<n>`), IP addresses (`<ip>`), UUIDs (`<uuid>`), emails (`<email>`), URLs (`<url>`), hex IDs and hashes (`<hex>`), and quoted strings (`<str>`).

### health

```bash
logtriage health https://api.example.com/health https://example.com
logtriage health -file urls.txt -concurrency 20 -timeout 3s -slow 500ms
logtriage health -json -file urls.txt
```

| Flag | Default | Meaning |
|---|---|---|
| `-file` | | File with one URL per line (`#` for comments) |
| `-timeout` | `5s` | Timeout per request |
| `-concurrency` | `8` | Number of checks to run at the same time |
| `-slow` | `1s` | Mark responses slower than this as `SLOW` |
| `-json` | `false` | Output JSON instead of a table |

## How it works (Go concepts shown)

- **An HTTP server and JSON API** built on `net/http` with Go 1.22 method routing (`POST /api/triage`), request-size limits, input validation and request logging middleware.
- **An embedded front end** using `embed.FS`, so the UI ships inside the binary.
- **Streaming input** with `bufio.Scanner`, so files larger than memory work.
- **A worker pool** of goroutines with a `sync.WaitGroup` and a jobs channel for concurrent health checks.
- **`context` and `http.Client` timeouts** so a dead server can't hang the tool.
- **Regex-based normalization** to group log lines into patterns.
- **Table-driven tests** and `net/http/httptest` for testing HTTP code without a network.
- **Only the standard library**, with no third-party dependencies.

## Run the tests

```bash
go test ./...
```

## Ideas for next steps

- `-follow` mode that tails a live log and alerts when an error group spikes
- Export results to Slack or a ticketing system (Zendesk/Jira) through a webhook
- A Dockerfile and a GitHub Actions workflow that runs `health` on a schedule
