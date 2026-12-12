# Token Consume

Run independent workload teams against a **Responses API** provider and record the token usage returned by the provider. Each API key gets its own team, worker pool, request limits, and results.

The supported editions are the **Go CLI** for Linux servers and the **native Windows desktop app**. Both share the same provider and runner, use only the Go standard library, and produce standalone binaries. Build from source with **Go 1.22 or later**.

| Platform | Edition | Installation |
| --- | --- | --- |
| Debian 12/13 VPS | CLI over SSH or systemd | [Debian guide](deploy/debian/README.md) |
| Ubuntu VPS | CLI over SSH or systemd | [Ubuntu notes](deploy/ubuntu/README.md) |
| Windows | Native Win32 desktop app | [Windows build](#windows-desktop) |

## Linux quick start

Install Git and Go 1.22+, then check `go version`. Debian 12's default Go package may be too old; the [Debian guide](deploy/debian/README.md#1-prepare-the-server) includes an installation method for a current Go release.

```bash
git clone https://github.com/theaug1308/token-consume.git
cd token-consume
mkdir -p dist
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
cp deploy/debian/config.example.json config.json
chmod 600 config.json

./dist/token-consume preview --config ./config.json --workers 1 --no-auto-repeat
```

`preview` runs locally without an API key or network requests. The example configuration uses one worker, one request per key, a one-minute dispatch limit, and no automatic repeat.

Enter a key and list the available models:

```bash
read -rsp 'API key: ' SOL_API_KEY
printf '\n'
export SOL_API_KEY
./dist/token-consume models --config ./config.json
```

Set `base_url` and `model` in your configuration to match your provider and account. Start the workload when ready:

```bash
./dist/token-consume run --config ./config.json --runs ./runs --workers 1 --no-auto-repeat
unset SOL_API_KEY
```

`run` starts sending requests immediately and may incur provider charges. Press **Ctrl+C** to stop new requests and wait for active requests to finish or time out. The CLI needs outbound access to the provider; it does not open a web port. See the [Debian guide](deploy/debian/README.md) for tmux, systemd, updates, and troubleshooting.

## Windows desktop

Install [Git](https://git-scm.com/downloads/win) and [Go 1.22+](https://go.dev/dl/), then open PowerShell:

```powershell
git clone https://github.com/theaug1308/token-consume.git
Set-Location token-consume
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w -H windowsgui" -o TokenConsume.exe .
if (-not (Test-Path .local-settings.json)) {
    Copy-Item deploy/debian/config.example.json .local-settings.json
}
.\TokenConsume.exe
```

Windows builds select the native desktop app by default. The explicit `-tags native` build also works. The interface uses Win32/GDI and needs no browser, WebView, Python, or Node.js.

Enter the API URL, model, API keys, and workers per team, then select **Start**. Separate multiple keys with commas. **Estimate context** estimates the input locally; **Find models** lists models without sending a generation request. **Stop** stops new dispatch and waits for active requests so their usage can be recorded. Closing an active window asks whether to drain requests before exiting.

The app reads `.local-settings.json` and writes `runs/` beside the executable by default. UI edits apply to the current session. The first-install commands above copy the bounded example settings before launch and preserve an existing settings file. Override the paths with `--config FILE` and `--runs DIR` if needed. Relative paths supplied through these flags resolve from the shell's working directory.

To build the CLI on Windows, use `go build -tags cli -o token-consume.exe .` and the same commands as the Linux edition.

## Configuration

Use the [example configuration](deploy/debian/config.example.json) for a first run. The CLI requires an explicit `--config FILE` and rejects unknown fields, invalid types, and invalid values. Relative CLI paths resolve from the shell's working directory.

API key precedence:

1. Keys entered in the desktop interface, when present.
2. `SOL_API_KEY`.
3. `XINGCHI_API_KEY`.
4. `api_keys` or `api_key` in the configuration.

Environment variables and configuration strings accept comma- or newline-separated keys. The JSON `api_keys` field also accepts a list. Duplicate keys are removed. The CLI accepts credentials through the environment or a private configuration file.

Omitted settings use the runner defaults below. Keep the complete example configuration for an initial bounded run.

| Setting | Example configuration | Runner default |
| --- | --- | --- |
| `base_url` | `https://api.xingchiapi.com` | Same |
| `model` | `gpt-6.1-sol` | Same |
| `concurrency` | 1 worker per team | 8 workers per team |
| `input_tokens` | 256 estimated tokens | 32,768 estimated tokens |
| `output_tokens` | 16 | 512 |
| `max_requests` | 1 per team per cycle | 1,000 per team per cycle |
| `max_minutes` | 1 minute | 120 minutes |
| `rpm_limit` | 1 per team | 300 per team |
| `request_timeout` | 60 seconds | 900 seconds |
| `max_errors` | 1 consecutive error | 10 consecutive errors |
| `auto_repeat` | `false` | `true` |

The example model requires access from your provider account. Use `models` or **Find models** to check availability.

`--workers N` overrides `concurrency` for every team, within 1–64. Three keys with eight workers each can run up to 24 requests concurrently. Request, time, and RPM limits also apply independently to each team. `--no-auto-repeat` prevents another cycle from starting after a limit is reached.

### Multiple API keys in the CLI

Read comma-separated keys into the environment without displaying them:

```bash
read -rsp 'API keys (comma-separated): ' SOL_API_KEY
printf '\n'
export SOL_API_KEY
./dist/token-consume run --config ./config.json --runs ./runs --workers 2 --no-auto-repeat
unset SOL_API_KEY
```

Enter `KEY_1,KEY_2,KEY_3` at the prompt, using your own keys. The CLI creates three teams with two workers each. With `max_requests: 10`, each team sends at most ten requests per cycle, for thirty requests across all three teams.

Alternatively, add an `api_keys` list to your private configuration:

```json
"api_keys": ["KEY_1", "KEY_2", "KEY_3"]
```

Unset `SOL_API_KEY` and `XINGCHI_API_KEY` to use keys from the configuration, and restrict the file's permissions with `chmod 600 config.json`.

## API behavior and usage

Generation uses the **Responses API**, with SSE streaming enabled by default. The app normalizes base URLs ending in `/v1`, `/v1/responses`, `/v1/chat/completions`, or `/v1/models` to the appropriate endpoint. The provider must support Responses API generation.

The default profile sends `User-Agent: cursor/1.2`. Each request has an independent context. Input length is estimated at roughly four characters per token; recorded counters come from the provider's `usage`. Cached tokens are already part of input, and reasoning tokens are already part of output, so neither is added twice.

Stopping, a dispatch time limit, SIGINT, or SIGTERM stops new requests and lets active requests finish or reach their timeout. Authentication, model, billing, and configuration failures stop the affected team. Temporary errors such as 429, 5xx, timeouts, and upstream errors trigger a delay before the next request. Failed requests are not resent because the provider may already have billed them. Missing or unreliable usage is marked for reconciliation.

An HTTP 400 with code `request_loop_detected`, or whose message starts with `loop detected: request looped back from upstream` and has no error code or has `upstream_error`, is treated as an upstream routing failure. Explicit configuration and authentication codes still stop dispatch. Below `max_errors` consecutive failures, the team waits 2, 4, 8, 16, then 30 seconds (or the provider's `Retry-After`) before starting new work. Reaching `max_errors` on a routing-loop failure stops that team and drains active requests. A success resets the consecutive error count; opening another cycle does not. The example's `max_errors: 1` stops on the first routing loop; set a higher value, such as `10`, to tolerate intermittent failures. Other recognized temporary errors retain their delay policy and are governed by request, time, and spend limits or user stop rather than `max_errors`.

A structured `type: upstream_error` is also recognized when the response omits `code`. A failed upstream request without reliable usage increments the unknown-usage count; it is not assumed to cost zero. Continuing with new work cannot repair the provider's route, and CLI exit status remains nonzero if any request failed during the session.

## Results and estimated cost

Each team and cycle writes results to `runs/team-N/<run-id>/`:

- `events.jsonl`: request events, usage, errors, and estimated cost.
- `response-000001.txt`, and subsequent files: response text.
- `summary.json`: final statistics and public configuration.

To estimate cost, set `input_price`, `cached_input_price`, and `output_price` per **one million tokens**, using the same currency as your provider. To stop at an estimated target, also set `initial_spend`, `target_spend`, and `stop_on_target: true`.

```text
Session cost = ((input - cached input) × input price
                + cached input × cached input price
                + output × output price) / 1,000,000
Progress = initial_spend + session cost
```

Zero prices produce a zero estimate even when the provider charges for requests. Active requests, approximate input sizes, and provider output behavior can overshoot a target. Check the provider dashboard for final billing. The app does not read the account balance or restore spend progress across restarts.

## Development and verification

The default build is the CLI on Linux and the native app on Windows. To validate the shared engine and CLI:

```bash
go test -tags cli ./...
go vet -tags cli ./...
```

On Windows, also validate the native app:

```powershell
go test ./...
go vet ./...
```

Go tests use local fixtures and fake keys. The optional native GUI smoke test requires an interactive Windows desktop, Python, pywin32, and Pillow. These tools are needed only for testing:

```powershell
New-Item -ItemType Directory -Force .test-artifacts/native-work | Out-Null
python -B tests/native_design_smoke.py --exe TokenConsume.exe --work-dir .test-artifacts/native-work --artifacts-dir .test-artifacts/native-images --check-close-active
```

The GUI test checks idle and preview behavior, model discovery, multiple teams, an independent authentication failure, stop and close while requests are active, usage accounting, and saved results against a loopback SSE fixture.

This repository contains the supported Go editions, their tests, and deployment examples. Private settings, run data, build outputs, browser profiles, and local development notes are excluded. Clone the source and build it with the commands above; prebuilt binaries, when available, belong in GitHub Releases.
