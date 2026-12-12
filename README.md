# Token Consume

Công cụ gửi workload qua **Responses API**, đếm token từ `usage` của provider và lưu kết quả theo từng API key. Mỗi key là một **team độc lập**, có đủ số worker được cấu hình cho team đó. Hỗ trợ SSE streaming, nhiều team chạy song song, giới hạn request/thời gian và dừng có chờ request đang xử lý.

| Môi trường | Bản nên dùng | Yêu cầu để build/chạy từ nguồn |
| --- | --- | --- |
| Debian VPS qua SSH | Go CLI | Go 1.22+ để build; binary chạy độc lập |
| Windows có giao diện | Go native Windows | Go 1.22+ để build |
| Windows với dashboard trình duyệt | Go browser | Go 1.22+ để build; Chrome/Edge hoặc trình duyệt |
| Dashboard bằng Python | Python + browser | Python 3.10+, chỉ dùng thư viện chuẩn |

- **Đưa dự án lên GitHub:** [hướng dẫn upload và cập nhật repo](docs/GITHUB.md).
- **Cài lên Debian VPS:** [hướng dẫn từ lúc SSH đến chạy nền bằng systemd](deploy/debian/README.md).

## Cài từ link GitHub

Mã nguồn tại [theaug1308/token-consume](https://github.com/theaug1308/token-consume). Các lệnh bên dưới dùng trực tiếp URL của repo này.

### Debian VPS — bắt đầu nhanh

Ví dụ dùng **Debian 12/13**, tài khoản có quyền `sudo`. Cài công cụ và kiểm tra phiên bản Go trước:

```bash
sudo apt update
sudo apt install -y git golang-go curl jq ca-certificates tmux nano
go version
```

**Cần Go 1.22+.** Debian 12 thường có Go 1.19 từ `apt`; nếu phiên bản thấp hơn yêu cầu, làm [bước cài Go cho Debian](deploy/debian/README.md#1-ssh-và-chuẩn-bị-công-cụ) trước khi chạy tiếp. Khi Go đã đủ phiên bản:

```bash
git clone https://github.com/theaug1308/token-consume.git
cd token-consume
mkdir -p dist
CGO_ENABLED=0 go build -tags cli -trimpath -ldflags='-s -w' -o dist/token-consume .
cp deploy/debian/config.example.json config.json
chmod 600 config.json

./dist/token-consume preview --config ./config.json --workers 1 --no-auto-repeat
```

`preview` chỉ tính tại chỗ, không gọi API và không cần key. Cấu hình mẫu là **1 worker, tối đa 1 request cho mỗi key, không tự lặp**.

Nhập key rồi kiểm tra model:

```bash
read -rsp 'API key: ' SOL_API_KEY
printf '\n'
export SOL_API_KEY
./dist/token-consume models --config ./config.json
```

Nếu model trong cấu hình có trong danh sách, chủ động bắt đầu một lần chạy:

```bash
./dist/token-consume run --config ./config.json --runs ./runs --workers 1 --no-auto-repeat
unset SOL_API_KEY
```

`run` bắt đầu gửi request ngay và có thể phát sinh phí từ provider. CLI chạy qua SSH; không cần mở cổng web hoặc cấu hình domain. Xem [hướng dẫn Debian](deploy/debian/README.md) để chạy bằng `tmux`, cài service, chỉnh số worker và cập nhật từ GitHub.

### Windows — build giao diện native

Cài [Git](https://git-scm.com/downloads) và [Go 1.22+](https://go.dev/dl/), sau đó mở PowerShell:

```powershell
git clone https://github.com/theaug1308/token-consume.git
Set-Location token-consume
$env:CGO_ENABLED = "0"
go build -tags native -trimpath -ldflags "-s -w -H windowsgui" -o TokenConsume-Native.exe .
.\TokenConsume-Native.exe
```

Nhập Base URL, model, API key và số worker trong giao diện, sau đó bấm **Bắt đầu**. Nhiều key trong giao diện native được ngăn cách bằng dấu phẩy. **Dừng** ngừng gửi request mới và chờ request đang xử lý để ghi usage; đóng cửa sổ đang chạy cũng cho phép chờ hoàn tất.

Cấu hình riêng có thể đặt trong `.local-settings.json` cạnh EXE; kết quả ở `runs/` cạnh EXE. Thay đổi trên giao diện chỉ áp dụng cho phiên hiện tại. Giao diện dùng Win32/GDI, không cần browser, WebView hoặc local web server. Tham khảo [thiết kế native](NATIVE_DESIGN.md).

Để build bản Go browser trên Windows:

```powershell
go build -trimpath -ldflags "-s -w -H windowsgui" -o TokenConsume.exe .
.\TokenConsume.exe
```

Dashboard mặc định ở `http://127.0.0.1:18765/`. Có thể thêm `--no-browser`, `--port`, `--config` và `--runs`. Bản build mặc định là browser Windows; trên VPS phải dùng **`-tags cli`**.

### Python + trình duyệt

Sau khi clone, dùng Python 3.10+:

```bash
python app.py
```

Trên Debian, tên lệnh thường là `python3 app.py`. Trên Windows có thể mở [start.bat](start.bat). Dashboard mặc định ở `http://127.0.0.1:8765/`; đổi cổng bằng `python app.py --port 8766`. Bản Python không cần `pip install` hay npm. Với VPS không có desktop, nên dùng Go CLI theo hướng dẫn ở trên.

## Cấu hình và khóa API

Bắt đầu CLI từ [config mẫu](deploy/debian/config.example.json). CLI yêu cầu `--config FILE` rõ ràng; trường JSON lạ hoặc cấu hình sai sẽ bị từ chối. Đường dẫn tương đối của CLI tính từ thư mục đang chạy lệnh, kể cả `--config` và `--runs`.

Thứ tự chọn khóa của CLI: `SOL_API_KEY` → `XINGCHI_API_KEY` → `api_keys`/`api_key` trong JSON. Giao diện ưu tiên key vừa nhập trước các nguồn này. Hỗ trợ nhiều key phân tách bằng dấu phẩy hoặc xuống dòng; `api_keys` trong JSON cũng nhận một danh sách. CLI không nhận key qua tham số dòng lệnh. Dùng env hoặc tệp riêng có quyền hạn chế; không đưa key vào GitHub, URL clone hay log.

Các giá trị mặc định trong mã nguồn phục vụ workload lớn. Nếu bỏ trường trong JSON, giá trị mặc định sẽ được dùng, nên giữ cấu hình mẫu đầy đủ cho lần cài đầu:

| Tham số | Cấu hình mẫu Debian | Mặc định trong Go runner |
| --- | --- | --- |
| Base URL | `https://api.xingchiapi.com` | cùng URL |
| Model | `gpt-6.1-sol` | cùng model |
| Worker mỗi team | 1 | 8 |
| Input ước tính/request | 256 token | 32.768 token |
| Max output/request | 16 token | 512 token |
| Số request mỗi team/chu kỳ | 1 | 1.000 |
| Thời gian dispatch/chu kỳ | 1 phút | 120 phút |
| RPM mỗi team | 1 | 300 |
| Request timeout | 60 giây | 900 giây |
| Tự lặp chu kỳ | tắt | bật |

Model mặc định chỉ dùng được nếu key có quyền truy cập model đó. Dùng `models` hoặc nút **Tìm model** trước; việc liệt kê model thành công chưa xác nhận số dư của tài khoản.

`--workers N` của CLI ghi đè `concurrency` trong JSON, phạm vi 1–64. Với 3 key và 8 worker/team, có thể có tối đa 24 request đồng thời. `max_requests`, `max_minutes` và RPM cũng được áp dụng riêng cho từng team. `--no-auto-repeat` buộc tắt chu kỳ tiếp theo. Tăng workload bằng cách chỉnh cấu hình; xem [cách chạy lâu trên VPS](deploy/debian/README.md#5-điều-chỉnh-workload).

## API, token và dừng chạy

Chỉ hỗ trợ **Responses API**. Base URL có thể là URL gốc, đuôi `/v1`, `/v1/responses`, `/v1/chat/completions` hoặc `/v1/models`; ứng dụng chuẩn hóa về endpoint cần dùng. Không có chuyển đổi sang Chat Completions khi provider không hỗ trợ Responses.

SSE streaming bật mặc định. Profile dùng `User-Agent: cursor/1.2`; header này không bảo đảm tương đương với mọi cơ chế nhận diện client của gateway. Input được ước tính theo độ dài văn bản, khoảng 4 ký tự/token; bộ đếm kết quả lấy từ `usage` thực tế. Cached tokens đã nằm trong input, reasoning tokens đã nằm trong output, không cộng hai lần. `max_output_tokens` là mức yêu cầu gửi đến provider; provider có thể không tuân thủ giới hạn này.

Mỗi request có ngữ cảnh độc lập, không dùng `previous_response_id`. Khi bấm Dừng hoặc gửi SIGINT/SIGTERM cho CLI, ứng dụng ngừng dispatch mới và chờ request đang chạy hoàn tất hoặc timeout trước khi lưu summary. Giới hạn phút chặn dispatch mới, không cắt ngay request đang chạy. Với CLI, dùng `Ctrl+C` hoặc `systemctl stop token-consume`.

Lỗi xác thực/cấu hình/số dư như 401, `model_not_found` hoặc `billing_error` dừng team. Lỗi tạm thời như 429, 5xx, timeout hoặc `upstream_error` được ghi nhận; ứng dụng backoff trước request tiếp theo. Request lỗi không được gửi lại nguyên request vì có thể đã bị tính phí. Khi thiếu usage, kết quả được đánh dấu để đối chiếu với dashboard provider. Chi tiết nằm trong log của phiên chạy.

## Kết quả và ước tính chi phí

Kết quả lưu trong `runs/team-N/<run-id>/`:

- `events.jsonl`: sự kiện, usage từng request, lỗi và chi phí ước tính.
- `response-000001.txt`, …: phản hồi của model.
- `summary.json`: cấu hình công khai và thống kê cuối chu kỳ/phiên.

Mặc định không dừng theo chi phí vì chưa có bảng giá. Muốn bật, đặt `input_price`, `cached_input_price`, `output_price` theo **mỗi một triệu token**, cùng đơn vị với dashboard provider; đặt `initial_spend`, `target_spend` và `stop_on_target: true`:

```text
Chi phí phiên = ((input - cached input) × giá input
                 + cached input × giá cached input
                 + output × giá output) / 1.000.000
Tiến độ = initial_spend + chi phí phiên
```

Giá bằng 0 làm chi phí ước tính bằng 0, dù API vẫn có thể thu phí. Các request đang chạy, số token ước tính và giá nhập tay có thể làm vượt mục tiêu; dashboard provider là nơi đối chiếu cuối cùng. Ứng dụng không tự đọc số dư hay khôi phục tiến độ chi phí qua các lần khởi động.

## Kiểm tra mã nguồn

Go CLI trên Debian hoặc Windows:

```bash
go test -tags cli ./...
go vet -tags cli ./...
```

Các bản Windows:

```powershell
go test ./...
go test -tags native ./...
```

Python và JavaScript:

```bash
python -m unittest discover -s tests -v
node --check web/app.js
node --check desktop/app.js
```

Các unit test dùng gateway giả trên loopback, không cần key thật. Kiểm tra GUI tùy chọn trong [tests](tests/) cần thêm công cụ kiểm thử tương ứng; chúng không phải dependency để cài/chạy ứng dụng. Các lệnh trong [probe.py](probe.py) gọi provider thật để thử một request, nên chỉ chạy khi muốn thực hiện phép thử đó.

## Nội dung đưa lên GitHub

Upload mã nguồn, test, assets giao diện, tài liệu và mẫu deploy. Quy tắc trong [.gitignore](.gitignore) loại cấu hình/key riêng, kết quả chạy, browser profile, artifact, bản build và ghi chú bàn giao nội bộ. Binary không có sẵn chỉ nhờ clone mã nguồn; nếu muốn phân phối EXE/binary dựng sẵn, đính kèm chúng trong **GitHub Releases**. Xem [hướng dẫn GitHub](docs/GITHUB.md) để tạo repo rỗng, commit và push.
