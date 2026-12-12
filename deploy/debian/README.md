# Cài Token Consume lên Debian VPS từ GitHub

Dùng **Go CLI** khi chạy qua SSH trên VPS. Binary không cần GUI, browser, WebView, Python hay Node.js. Ứng dụng gọi Responses API ra ngoài, không lắng nghe cổng HTTP; không cần mở cổng ứng dụng hoặc cấu hình domain.

Hướng dẫn dùng Debian **12 hoặc 13**, tài khoản có `sudo` và repo tên `token-consume`. Nếu đăng nhập bằng `root` và máy chưa có `sudo`, chạy `apt update && apt install -y sudo` trước, hoặc bỏ `sudo` ở đầu các lệnh quản trị. Mã nguồn được clone từ [theaug1308/token-consume](https://github.com/theaug1308/token-consume).

## 1. SSH và chuẩn bị công cụ

Từ PowerShell trên máy của bạn:

```powershell
ssh USER@VPS_IP
```

Các lệnh còn lại trong hướng dẫn này chạy trong shell Bash **trên VPS**:

```bash
sudo apt update
sudo apt install -y git golang-go curl jq ca-certificates tmux nano
cat /etc/debian_version
go version
uname -m
```

Cần **Go 1.22 trở lên** theo [go.mod](../../go.mod). Kiểm tra kết quả `go version`: ví dụ `go1.22.x`, `go1.23.x` hoặc mới hơn dùng được. Gói mặc định của Debian 12 thường là Go 1.19, không đủ để build repo; Debian 13 có gói mới hơn. Nếu đã có Go đủ phiên bản, bỏ qua khối bên dưới.

Nếu Go dưới 1.22, dùng khối Bash này để tải bản stable từ [Go chính thức](https://go.dev/dl/), kiểm tra SHA-256 rồi giải nén vào một thư mục riêng của user. Nó không xóa hay ghi đè Go của hệ thống:

```bash
install_token_consume_go() (
    set -euo pipefail
    go_arch="$(dpkg --print-architecture)"
    case "$go_arch" in amd64|arm64) ;; *) printf 'Can cai Go thu cong cho kien truc %s\n' "$go_arch" >&2; exit 1 ;; esac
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
    printf 'Cai Go chua thanh cong; dung tai day va kiem tra loi.\n' >&2
fi
```

Chỉ build sau khi `go version` đạt yêu cầu. Khối trên lấy URL/tổng kiểm từ metadata phát hành Go qua HTTPS; nếu tải lỗi thì dừng, không dùng file chưa xác minh. Với phiên SSH mới sau khi cài Go theo cách này, chạy `source "$HOME/.config/token-consume/go-path.sh"` trước khi build lại. Go chỉ cần lúc build; service chạy binary không phụ thuộc PATH của Go.

Build trực tiếp trên VPS tự dùng đúng kiến trúc: `x86_64` tương ứng amd64, `aarch64` tương ứng arm64. Cần mạng tới GitHub khi clone và tới gateway API khi chạy.

## 2. Clone và build CLI

```bash
git clone https://github.com/theaug1308/token-consume.git
cd token-consume
mkdir -p dist
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
./dist/token-consume --help
```

Bắt buộc có **`-tags cli`**. Build mặc định là giao diện browser Windows; `-tags native` dành cho giao diện native Windows. Module hiện chỉ dùng thư viện chuẩn Go, không cần `go install` dependency bên ngoài hay `pip`/npm.

Nếu repo Private, dùng URL SSH `git@github.com:theaug1308/token-consume.git` sau khi cấp SSH key/deploy key quyền đọc. Không đặt token trong URL clone.

## 3. Tạo cấu hình và thử tại chỗ

Chỉ chép mẫu khi cài mới; các lần cập nhật giữ nguyên config của bạn:

```bash
cp deploy/debian/config.example.json config.json
chmod 600 config.json
./dist/token-consume preview --config ./config.json --workers 1 --no-auto-repeat
```

[Config mẫu](config.example.json) không có key: 1 worker, 256 input token ước tính, tối đa **1 request cho mỗi key**, 1 phút dispatch, timeout 60 giây, `auto_repeat: false`. Mẫu đã khai báo đầy đủ các giới hạn; không thay bằng `{}` vì các trường bị bỏ sẽ nhận profile mặc định lớn hơn.

Đổi `base_url` và `model` trong `config.json` nếu provider/key của bạn khác mẫu:

```bash
nano config.json
```

`preview` và `run --dry-run` chỉ tính cục bộ, không có network I/O, không cần key và không tạo thư mục kết quả. Đường dẫn tương đối tính từ **thư mục shell đang đứng**, không tính từ chỗ đặt executable hay config.

## 4. Nhập key và chạy lần đầu

Nhập key có che ký tự, không đưa key vào command history:

```bash
read -rsp 'API key: ' SOL_API_KEY
printf '\n'
export SOL_API_KEY
./dist/token-consume models --config ./config.json
```

`models` chỉ gọi `GET /v1/models`, một lần cho mỗi team. Kiểm tra `model` trong cấu hình có trong danh sách. Khi sẵn sàng gửi một generation request cho mỗi key:

```bash
./dist/token-consume run --config ./config.json --runs ./runs --workers 1 --no-auto-repeat
unset SOL_API_KEY
```

`run` gửi ngay, không hỏi xác nhận và có thể phát sinh phí. `--workers` áp dụng cho **từng team**. Nhiều key trong biến env có thể phân tách bằng dấu phẩy; 3 key với `--workers 8` có thể chạy 24 request đồng thời. Thứ tự nguồn key là `SOL_API_KEY` → `XINGCHI_API_KEY` → `api_keys`/`api_key` trong JSON. CLI không có tham số key trên command line.

Dừng bằng **Ctrl+C**: ngừng dispatch mới, chờ request đang chạy hoàn tất hoặc đến `request_timeout`, sau đó ghi summary. SSH ngắt có thể làm mất tiến trình foreground; dùng `tmux` hoặc systemd khi chạy lâu.

Kết quả nằm ở `runs/team-N/<run-id>/`: `events.jsonl`, `response-NNNNNN.txt`, `summary.json`. Log có `started`, `completed`, `failed`, `active`, `unknown_usage`, input/output/tổng token và trạng thái từng team. Cached/reasoning đã nằm trong input/output, không cộng hai lần. Trạng thái `finished` với `completed=1`, `failed=0`, `unknown_usage=0` cho biết lần thử mẫu đã hoàn tất có usage; dashboard provider là nơi đối chiếu tính phí.

## 5. Điều chỉnh workload

Dừng phiên hiện tại trước khi sửa config. Bản mẫu chỉ chạy một request; muốn chạy lâu hơn, chỉnh JSON bằng `nano config.json` hoặc `sudoedit /etc/token-consume/config.json` nếu dùng service.

| Trường | Tác dụng |
| --- | --- |
| `concurrency` | Worker mỗi team, 1–64. `--workers` ghi đè trường này. |
| `input_tokens` | Input ước tính mỗi request, 256–200.000; giới hạn thật phụ thuộc gateway. |
| `output_tokens` | Cap yêu cầu gửi provider, 16–65.536. |
| `max_requests` | Request tối đa mỗi team/chu kỳ. |
| `max_minutes` | Giới hạn thời gian dispatch mỗi chu kỳ; request đang chạy vẫn được chờ. |
| `rpm_limit` | Dispatch/phút riêng từng team. |
| `request_timeout` | 10–900 giây cho một request. |
| `auto_repeat` | Bật chu kỳ mới sau giới hạn request/thời gian; `--no-auto-repeat` luôn ép tắt. |

Ví dụ nâng dần sau khi lần thử đầu thành công: `concurrency: 2`, `max_requests: 20`, `max_minutes: 30`, `rpm_limit: 10`, `request_timeout: 300`, giữ `auto_repeat: false`. Chạy với `--no-auto-repeat` và bỏ `--workers 1` để dùng số worker trong JSON:

```bash
./dist/token-consume preview --config ./config.json --no-auto-repeat
./dist/token-consume run --config ./config.json --runs ./runs --no-auto-repeat
```

Muốn chủ động chạy nhiều chu kỳ, đặt `auto_repeat: true` **và bỏ** `--no-auto-repeat` khỏi lệnh run hoặc `ExecStart`. Khi đó giới hạn request/thời gian là giới hạn của từng chu kỳ, không phải tổng số của cả phiên; dùng Ctrl+C hoặc `systemctl stop` để kết thúc.

Giá token trong mẫu bằng 0 và `stop_on_target: false`, nên số tiền ước tính không phải giới hạn chi phí thực. Model/provider có thể không tuân thủ cap output; số usage từ provider mới là bộ đếm kết quả. Xem [cấu hình và chi phí](../../README.md#kết-quả-và-ước-tính-chi-phí).

### Chạy bằng tmux

Từ thư mục repo, tạo phiên tmux:

```bash
tmux new -s token-consume
```

Bên trong phiên tmux, nhập lại key bằng `read` ở bước 4 nếu cần, rồi chạy:

```bash
./dist/token-consume run --config ./config.json --runs ./runs --no-auto-repeat
```

Nhấn **Ctrl+B**, thả ra, rồi nhấn **D** để detach. Phiên tiếp tục chạy khi thoát SSH. Quay lại bằng:

```bash
tmux attach -t token-consume
```

Ctrl+C dừng workload có chờ request. Sau khi chương trình thoát, dùng `unset SOL_API_KEY`, rồi `exit` để đóng shell tmux.

## 6. Chạy nền bằng systemd

Dùng systemd nếu muốn quản lý tiến trình bằng `systemctl` và xem log bằng journald. Lệnh dưới thực hiện từ gốc repo, sau khi build xong `dist/token-consume`. Không chạy foreground/tmux và service cùng lúc với cùng key nếu bạn chỉ muốn một phiên workload.

### Cài binary, config và unit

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

Service dùng config riêng tại `/etc/token-consume/config.json`. Nếu đã chỉnh `config.json` của foreground, áp dụng các giá trị mong muốn vào config service bằng `sudoedit`; lệnh trên chỉ cài cấu hình mẫu khi chưa có tệp. Không ghi đè config/key đang dùng khi cập nhật.

Thêm key vào env file bằng editor:

```bash
sudoedit /etc/token-consume/token-consume.env
```

Nội dung, thay placeholder bằng key thật:

```text
SOL_API_KEY=YOUR_API_KEY
```

Nếu nhiều key, dùng `SOL_API_KEY=KEY_1,KEY_2`; không dùng `export` trong env file systemd. Tệp thuộc `root:root`, quyền `0600`; systemd đọc trước khi chuyển tiến trình sang user `tokenconsume`. Không cần chép key vào repo hay `ExecStart`.

### Kiểm tra rồi bắt đầu

```bash
sudo -u tokenconsume /opt/token-consume/token-consume preview --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs --no-auto-repeat
sudo systemctl daemon-reload
sudo systemctl start token-consume
sudo systemctl status token-consume --no-pager
sudo journalctl -u token-consume -n 50 --no-pager
```

`start` bắt đầu gửi generation request. Với config mẫu, service hoàn thành sau một request mỗi key rồi trở về **inactive (dead)** với exit `0`: đây là trạng thái bình thường của workload đã chạy xong. Xem log trực tiếp:

```bash
sudo journalctl -u token-consume -f
```

Ctrl+C ở `journalctl -f` chỉ thoát xem log, service vẫn chạy. Dừng service:

```bash
sudo systemctl stop token-consume
```

[Unit mẫu](token-consume.service) chạy dưới user thường, không tự restart (`Restart=no`), dùng worker từ JSON và ép `--no-auto-repeat`. SIGTERM chặn dispatch mới rồi drain; unit chờ tối đa 930 giây, cao hơn timeout request tối đa 900 giây. Exit `130`/`143` sau dừng chủ động được coi là thành công trong systemd. Kết quả chỉ ghi vào `/var/lib/token-consume/runs`; xem danh sách:

```bash
sudo ls -R /var/lib/token-consume/runs
```

### Tùy chọn chạy nhiều chu kỳ và tự khởi động sau reboot

Chỉ bật khi muốn VPS tự gửi workload sau khi khởi động. Dừng trước, sửa `/etc/token-consume/config.json` thành `auto_repeat: true`, rồi tạo override bỏ `--no-auto-repeat`:

```bash
sudo systemctl stop token-consume
sudoedit /etc/token-consume/config.json
sudo systemctl edit token-consume
```

Nội dung override:

```ini
[Service]
ExecStart=
ExecStart=/opt/token-consume/token-consume run --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs
```

Sau đó:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now token-consume
```

`enable` cho phép chạy sau reboot; `--now` bắt đầu ngay. `Restart=no` vẫn giữ nguyên: lỗi làm chương trình thoát sẽ không tự khởi chạy lại. Muốn dừng và bỏ tự khởi động:

```bash
sudo systemctl disable --now token-consume
```

## 7. Cập nhật từ GitHub

Từ đúng thư mục clone `token-consume`, dừng workload hiện tại trước. Với service:

```bash
sudo systemctl stop token-consume &&
git pull --ff-only &&
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
```

Chỉ tiếp tục khi `git pull` và build thành công:

```bash
sudo install -o root -g root -m 0755 dist/token-consume /opt/token-consume/token-consume &&
sudo -u tokenconsume /opt/token-consume/token-consume preview --config /etc/token-consume/config.json --runs /var/lib/token-consume/runs --no-auto-repeat &&
sudo systemctl start token-consume &&
sudo journalctl -u token-consume -n 30 --no-pager
```

Giữ nguyên `/etc/token-consume/config.json`, env file và `/var/lib/token-consume/runs`. Nếu release mới thay unit, xem diff rồi cài lại unit và `daemon-reload`; không cần chép đè mẫu config. Override systemd đã tạo ở bước 6 vẫn có hiệu lực. Với foreground/tmux, Ctrl+C và chờ xong trước `git pull`/build, rồi chạy lại bằng config cũ.

## 8. Lỗi thường gặp và mã thoát

| Hiện tượng | Cách xử lý |
| --- | --- |
| `undefined: openInterface` / `showError` khi build Linux | Build lại với `-tags cli`. |
| `go.mod requires go >= 1.22` hoặc thiếu `math/rand/v2` | Cài Go 1.22+ rồi kiểm tra `go version`. |
| Không có API key | Kiểm tra đã `export SOL_API_KEY` trong shell hoặc điền env file systemd. |
| `model_not_found`, HTTP 404 | Chạy `models` bằng cùng key; chọn model được cấp quyền. |
| HTTP 401 / `billing_error` | Kiểm tra key, số dư và group ở provider. |
| HTTP 429 | Giảm `concurrency`/`rpm_limit`; log cho biết backoff. |
| Timeout / `upstream_error` | Kiểm tra gateway, giữ `stream: true`; tăng timeout trong phạm vi 10–900 giây nếu cần. |
| `Exec format error` | Binary sai kiến trúc; build trực tiếp trên VPS hoặc đúng `GOARCH`. |
| Service `inactive (dead)` | Với cấu hình một request, xem log/exit code để phân biệt hoàn tất và lỗi. |
| Service không đổi số worker theo config | Kiểm tra `systemctl cat token-consume` có override `--workers` từ bản cài cũ. |

Mã thoát CLI: `0` hoàn tất/preview/models thành công; `1` lỗi vận hành hoặc request lỗi/usage chưa biết; `2` tham số/config/key sai trước generation; `130` drain sau SIGINT; `143` drain sau SIGTERM. Lỗi vận hành được ưu tiên hơn mã signal.

Cú pháp đầy đủ:

```text
token-consume run     --config FILE [--runs DIR] [--workers N] [--no-auto-repeat]
token-consume preview --config FILE [--workers N] [--no-auto-repeat]
token-consume models  --config FILE
token-consume run     --config FILE --dry-run
```

`--log-interval 10s` điều chỉnh chu kỳ log (1s–1h). Không gửi lại nguyên request lỗi vì provider có thể đã tính phí; đối chiếu `unknown_usage` với dashboard provider.

## Build Linux từ máy Windows (tùy chọn)

Nếu VPS không cài Go, có thể build trên Windows rồi chép binary. Ví dụ VPS `x86_64`:

```powershell
$env:GOOS = "linux"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
New-Item -ItemType Directory -Force dist/linux-amd64 | Out-Null
go build -tags cli -trimpath -ldflags "-s -w" -o dist/linux-amd64/token-consume .
Remove-Item Env:GOOS, Env:GOARCH
scp .\dist\linux-amd64\token-consume USER@VPS_IP:~/token-consume-cli
```

VPS arm64 thì dùng `GOARCH=arm64`. Trên VPS đặt quyền executable bằng `chmod +x ~/token-consume-cli` và dùng một thư mục riêng cho config/kết quả. Cách clone và build ở bước 2 thuận tiện hơn nếu muốn cập nhật bằng `git pull`.
