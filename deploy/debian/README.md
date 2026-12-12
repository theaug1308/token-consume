# Debian VPS installation

Run the Go CLI over SSH on **Debian 12 or 13**. The compiled binary is standalone and uses outbound HTTPS to your provider. The CLI opens no HTTP listener.

The commands below use Bash on the VPS and a user with `sudo`. If you log in as root, omit `sudo` or install it first with `apt update && apt install -y sudo`.

## 1. Prepare the server

Connect from your computer:

```bash
ssh USER@VPS_IP
```

Install the tools on the VPS:

```bash
sudo apt update
sudo apt install -y git golang-go curl jq ca-certificates tmux nano
go version
uname -m
```

Builds require **Go 1.22 or later**. Debian 12 commonly ships Go 1.19; check the installed version before building. If it is too old, the following function downloads the current stable Go release for amd64 or arm64, verifies its published SHA-256, and installs it under your home directory:

```bash
install_token_consume_go() (
    set -euo pipefail
    go_arch="$(dpkg --print-architecture)"
    case "$go_arch" in amd64|arm64) ;; *) printf 'Install Go manually for architecture %s\n' "$go_arch" >&2; exit 1 ;; esac
    go_release="$(curl -fsSL 'https://go.dev/dl/?mode=json' | jq -ce --arg arch "$go_arch" '
        [.[] | select(.stable == true)][0] as $r |
        $r.files[] | select(.os == "linux" and .arch == $arch and .kind == "archive") |
        {version: $r.version, filename: .filename, sha256: .sha256}')"
    go_version="$(printf '%s' "$go_release" | jq -er .version)"
    go_file="$(printf '%s' "$go_release" | jq -er .filename)"
    go_sha="$(printf '%s' "$go_release" | jq -er .sha256)"
    [[ "$go_version" =~ ^go1\.[0-9]+(\.[0-9]+)?$ ]]
    [[ "$go_file" == "$go_version.linux-$go_arch.tar.gz" ]]
    [[ "$go_sha" =~ ^[0-9a-f]{64}$ ]]
    go_cache="$HOME/.cache/token-consume-go"
    go_dir="$HOME/.local/share/token-consume-go/$go_version"
    mkdir -p "$go_cache" "$go_dir" "$HOME/.config/token-consume"
    curl -fL --retry 3 "https://go.dev/dl/$go_file" -o "$go_cache/$go_file"
    (cd "$go_cache"; printf '%s  %s\n' "$go_sha" "$go_file" | sha256sum -c -)
    tar -xzf "$go_cache/$go_file" -C "$go_dir" --strip-components=1
    printf 'export PATH=%q/bin:$PATH\n' "$go_dir" > "$HOME/.config/token-consume/go-path.sh"
)
install_token_consume_go
go_install_status=$?
if [ "$go_install_status" -eq 0 ]; then
    source "$HOME/.config/token-consume/go-path.sh"
    hash -r
    go version
else
    printf 'Go installation failed. Resolve the error before continuing.\n' >&2
fi
```

Continue only when `go version` meets the requirement. For later SSH sessions, run `source "$HOME/.config/token-consume/go-path.sh"` before rebuilding if you used this installer. It keeps the system Go installation intact. Go is required at build time; the binary runs independently.

## 2. Clone and build

```bash
git clone https://github.com/theaug1308/token-consume.git
cd token-consume
mkdir -p dist
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
./dist/token-consume --help
```

`-tags cli` explicitly selects the CLI. Linux also selects it by default. The build uses the server's architecture: `x86_64` corresponds to amd64 and `aarch64` to arm64. The project uses only the Go standard library.

## 3. Configure and preview

Copy the example on a new installation:

```bash
cp deploy/debian/config.example.json config.json
chmod 600 config.json
nano config.json
./dist/token-consume preview --config ./config.json --workers 1 --no-auto-repeat
```

Set `base_url` and `model` for your provider. The [example configuration](config.example.json) contains no API key and limits each team to one worker and one request, with automatic repeat disabled. Keep all its fields for the first run: omitted fields inherit the larger runner defaults documented in the [README](../../README.md#configuration).

`preview` and `run --dry-run` calculate locally, need no key, and create no results. Relative paths resolve from the current shell directory, including `--config` and `--runs`.

## 4. Enter a key and run

Read the key without displaying it or placing it in shell history:

```bash
read -rsp 'API key: ' SOL_API_KEY
printf '\n'
export SOL_API_KEY
./dist/token-consume models --config ./config.json
```

`models` calls `GET /v1/models` once per team. Confirm that your configured model is available, then start:

```bash
./dist/token-consume run --config ./config.json --runs ./runs --workers 1 --no-auto-repeat
unset SOL_API_KEY
```

`run` sends generation requests immediately and may incur charges. API key precedence is `SOL_API_KEY`, then `XINGCHI_API_KEY`, then `api_keys`/`api_key` in the JSON configuration. Multiple keys can be comma-separated. Each key gets the full worker count: three keys with `--workers 8` can run 24 requests concurrently.

Press **Ctrl+C** to stop new dispatch and wait for active requests to complete or reach `request_timeout`. Results are written under `runs/team-N/<run-id>/`: events, response text, and a summary. Cached and reasoning tokens are already included in input and output. Logs report unknown usage separately so it can be checked against the provider dashboard.

## 5. Adjust the workload

Stop the current run before editing its configuration. Use `nano config.json` for foreground runs or `sudoedit /etc/token-consume/config.json` for the service.

| Field | Meaning |
| --- | --- |
| `concurrency` | Workers per team, 1–64; overridden by `--workers`. |
| `input_tokens` | Estimated input per request, 256–200,000 tokens. |
| `output_tokens` | Requested output cap, 16–65,536 tokens. |
| `max_requests` | Maximum requests per team per cycle. |
| `max_minutes` | Dispatch time limit per cycle; active requests still drain. |
| `rpm_limit` | Dispatches per minute per team. |
| `request_timeout` | Request timeout, 10–900 seconds. |
| `auto_repeat` | Start another cycle after a request or time limit. |

For a larger bounded run, for example, set `concurrency: 2`, `max_requests: 20`, `max_minutes: 30`, `rpm_limit: 10`, `request_timeout: 300`, and keep `auto_repeat: false`. Omit `--workers 1` to use the JSON worker count:

```bash
./dist/token-consume preview --config ./config.json --no-auto-repeat
./dist/token-consume run --config ./config.json --runs ./runs --no-auto-repeat
```

To repeat cycles, set `auto_repeat: true` and remove `--no-auto-repeat` from the run command. Limits then apply per cycle. Use Ctrl+C or `systemctl stop` to end the session.

The example has zero token prices and `stop_on_target: false`. Configure prices and targets if you need estimated cost tracking; see [results and estimated cost](../../README.md#results-and-estimated-cost). Provider usage and billing remain the reference for actual charges.

### Keep a session running with tmux

```bash
tmux new -s token-consume
```

Inside tmux, export the key as above and start the CLI. Press **Ctrl+B**, release, then **D** to detach. Reconnect with:

```bash
tmux attach -t token-consume
```

Ctrl+C inside the session drains the workload. After it exits, unset the key and use `exit` to close the shell.

## 6. Install a systemd service

Run these commands from the repository after building. Stop any foreground run using the same keys before starting the service.

```bash
id tokenconsume >/dev/null 2>&1 || sudo useradd --system --user-group --home-dir /var/lib/token-consume --create-home --shell /usr/sbin/nologin tokenconsume
sudo install -d -o root -g root -m 0755 /opt/token-consume
sudo install -d -o root -g tokenconsume -m 0750 /etc/token-consume
sudo install -d -o tokenconsume -g tokenconsume -m 0700 /var/lib/token-consume
sudo install -o root -g root -m 0755 dist/token-consume /opt/token-consume/token-consume
if ! sudo test -e /etc/token-consume/config.json; then
    sudo install -o root -g tokenconsume -m 0640 deploy/debian/config.example.json /etc/token-consume/config.json
fi
if ! sudo test -e /etc/token-consume/token-consume.env; then
    sudo install -o root -g root -m 0600 /dev/null /etc/token-consume/token-consume.env
fi
sudo install -o root -g root -m 0644 deploy/debian/token-consume.service /etc/systemd/system/token-consume.service
```

Edit `/etc/token-consume/config.json` for the service. The commands above preserve an existing configuration and environment file. Add credentials with:

```bash
sudoedit /etc/token-consume/token-consume.env
```

Use the following content, replacing the placeholder:

```text
SOL_API_KEY=YOUR_API_KEY
```

For multiple keys, use `SOL_API_KEY=KEY_1,KEY_2`. A systemd environment file does not use `export`. The root-owned file has mode `0600`; systemd reads it before switching to the `tokenconsume` user.

Preview, load the unit, and start:

```bash
sudo -u tokenconsume /opt/token-consume/token-consume preview --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs --no-auto-repeat
sudo systemctl daemon-reload
sudo systemctl start token-consume
sudo systemctl status token-consume --no-pager
sudo journalctl -u token-consume -n 50 --no-pager
```

Starting the service sends generation requests. With the example configuration it finishes after one request per key and returns to **inactive (dead)** with exit code 0. View live logs with `sudo journalctl -u token-consume -f`. Ctrl+C exits the log viewer; stop the workload with:

```bash
sudo systemctl stop token-consume
```

The [unit](token-consume.service) runs as an unprivileged user with `Restart=no` and `--no-auto-repeat`. SIGTERM stops dispatch and drains requests. `TimeoutStopSec=930s` exceeds the maximum request timeout of 900 seconds. Exit codes 130 and 143 are accepted as successful intentional stops. Results are stored in `/var/lib/token-consume/runs`.

### Repeat cycles and start after reboot

When you want automatic workload execution after reboot, stop the service, set `auto_repeat: true` in its configuration, and remove `--no-auto-repeat` through an override:

```bash
sudo systemctl stop token-consume
sudoedit /etc/token-consume/config.json
sudo systemctl edit token-consume
```

Enter:

```ini
[Service]
ExecStart=
ExecStart=/opt/token-consume/token-consume run --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs
```

Then run:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now token-consume
```

`enable --now` starts immediately and enables startup after reboot. `Restart=no` still applies. To stop and disable startup, run `sudo systemctl disable --now token-consume`.

## 7. Update from GitHub

Stop the workload before updating. For the service:

```bash
sudo systemctl stop token-consume &&
git pull --ff-only &&
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
```

After a successful pull and build:

```bash
sudo install -o root -g root -m 0755 dist/token-consume /opt/token-consume/token-consume &&
sudo -u tokenconsume /opt/token-consume/token-consume preview --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs --no-auto-repeat &&
sudo systemctl start token-consume &&
sudo journalctl -u token-consume -n 30 --no-pager
```

Preserve the service configuration, environment file, and results. If an update changes the unit, review and install it, then run `systemctl daemon-reload`. Existing overrides remain effective. For foreground or tmux runs, press Ctrl+C and wait before pulling and rebuilding, then use the same private configuration.

## 8. Troubleshooting and exit codes

| Symptom | Action |
| --- | --- |
| Go version or `math/rand/v2` error | Install Go 1.22+ and check `go version`. |
| Missing API key | Export the key in the shell or populate the systemd environment file. |
| `model_not_found` or HTTP 404 | List models using the same key and select an available model. |
| HTTP 401 or `billing_error` | Check credentials, account balance, and provider permissions. |
| HTTP 429 | Reduce `concurrency` or `rpm_limit`; inspect backoff logs. |
| Timeout or `upstream_error` | Check the gateway and streaming support; adjust the timeout within 10–900 seconds. |
| `Exec format error` | Build for the server's architecture. |
| Service is `inactive (dead)` | Check logs and the exit status; a bounded run may have completed normally. |
| Worker count does not match JSON | Inspect `systemctl cat token-consume` for an older `--workers` override. |

CLI exit codes are 0 for success, 1 for operational/request failures or unknown usage, 2 for invalid arguments/configuration/credentials, 130 after a successful SIGINT drain, and 143 after a successful SIGTERM drain. Operational failures take precedence over signal exit codes.

```text
token-consume run     --config FILE [--runs DIR] [--workers N] [--no-auto-repeat]
token-consume preview --config FILE [--workers N] [--no-auto-repeat]
token-consume models  --config FILE
token-consume run     --config FILE --dry-run
```

Use `--log-interval 10s` to choose a progress interval between 1 second and 1 hour. Failed requests are not resent; reconcile unknown usage against the provider dashboard.

## Build Linux binaries on Windows

Cross-compile if the VPS has no Go installation:

```powershell
$env:GOOS = "linux"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
New-Item -ItemType Directory -Force dist/linux-amd64 | Out-Null
go build -tags cli -trimpath -ldflags "-s -w" -o dist/linux-amd64/token-consume .
Remove-Item Env:GOOS, Env:GOARCH
scp .\dist\linux-amd64\token-consume USER@VPS_IP:~/token-consume-cli
```

Use `GOARCH=arm64` for an arm64 VPS. On the VPS, run `chmod +x ~/token-consume-cli` and supply your private configuration and results directory.
