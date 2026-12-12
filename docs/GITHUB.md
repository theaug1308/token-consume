# Đưa Token Consume lên GitHub

Hướng dẫn này dành cho thư mục mã nguồn đang có trên Windows. GitHub lưu mã nguồn và tài liệu; người dùng khác có thể `git clone` rồi build/cài theo [README](../README.md). Repo chính là [theaug1308/token-consume](https://github.com/theaug1308/token-consume); nếu tạo một bản fork, thay URL trong ví dụ bằng repo của bạn.

## 1. Tạo repo rỗng trên GitHub

1. Đăng nhập GitHub và mở <https://github.com/new>.
2. Đặt tên, ví dụ **token-consume**. Chọn **Public** nếu muốn mọi người cài trực tiếp từ link; chọn **Private** nếu chỉ chia sẻ cho tài khoản được cấp quyền.
3. Để trống các lựa chọn tạo README, `.gitignore` và license vì thư mục hiện tại đã có mã nguồn và tài liệu.
4. Bấm **Create repository**, lưu URL dạng `https://github.com/theaug1308/token-consume.git`.

Cài [Git for Windows](https://git-scm.com/downloads/win) nếu máy chưa có, rồi mở lại PowerShell. Các bước dưới dùng Git CLI; không cần cài GitHub CLI.

## 2. Chuẩn bị thư mục trên máy

Mở PowerShell ngay trong thư mục gốc dự án, nơi có [go.mod](../go.mod) và [README](../README.md). Kiểm tra Git:

```powershell
git --version
git init -b main
```

Nếu Git yêu cầu danh tính khi commit, cấu hình riêng cho repo. Có thể lấy email `noreply` từ <https://github.com/settings/emails> để không công khai email cá nhân:

```powershell
git config user.name "Ten cua ban"
git config user.email "EMAIL_NO_REPLY_TREN_GITHUB"
```

Quy tắc trong [.gitignore](../.gitignore) đã bỏ qua:

- `.local-settings.json`, `.env`, `*.env`, `config.json` ở gốc: cấu hình/key riêng.
- `runs/`, browser profile, cache, log và thư mục test artifact.
- `dist/`, EXE, bản EXE sao lưu và binary build ở gốc.
- `HANDOFF.md`: ghi chú phiên phát triển trên máy cá nhân.

Mã nguồn, tests, assets, [config mẫu Debian](../deploy/debian/config.example.json) và [service mẫu](../deploy/debian/token-consume.service) được đưa lên repo. Config mẫu không chứa API key. Nếu tạo tệp chứa key ở tên khác, thêm tên đó vào ignore trước khi stage.

## 3. Xem nội dung sắp upload rồi commit

```powershell
git add .
git status --short
git diff --cached --stat
git diff --cached --name-only
```

Danh sách không được có key/config thật, kết quả chạy, browser profile hay binary. Có thể xác nhận các đường dẫn riêng đã được bỏ qua:

```powershell
git check-ignore .local-settings.json config.json .env runs/ dist/ .tokenconsume-browser/ HANDOFF.md TokenConsume-Native.exe
```

Ignore chỉ áp dụng cho tệp chưa được Git theo dõi. Nếu một tệp riêng đã bị stage nhầm trong repo này, bỏ riêng tệp đó khỏi index bằng `git rm --cached -- TEN_TEP` trước khi commit; lệnh này giữ tệp trên máy. Nếu key đã từng được push lên GitHub, cần thu hồi/đổi key ở provider vì thêm ignore không xóa lịch sử.

Commit sau khi kiểm tra danh sách:

```powershell
git commit -m "Initial source and installation guides"
```

## 4. Gắn URL và push

Thay URL mẫu bằng URL repo vừa tạo:

```powershell
git remote add origin https://github.com/theaug1308/token-consume.git
git remote -v
git push -u origin main
```

Git for Windows thường mở đăng nhập trình duyệt qua Git Credential Manager. Nếu Git yêu cầu mật khẩu cho HTTPS, dùng Personal Access Token có quyền ghi repo hoặc đăng nhập qua Credential Manager; mật khẩu tài khoản GitHub không dùng cho Git HTTPS. Không ghép token hay API key của ứng dụng vào URL remote.

Nếu gặp `remote origin already exists`, kiểm tra `git remote -v`, rồi chỉ đổi URL khi origin hiện tại không đúng:

```powershell
git remote set-url origin https://github.com/theaug1308/token-consume.git
```

Nếu bị `non-fast-forward` do đã tạo sẵn README trên GitHub, cách dễ kiểm soát với repo mới là clone repo đó sang một thư mục mới, chép **mã nguồn được phép upload** từ thư mục hiện tại, rồi add/commit/push trong bản clone. Không dùng force push để xử lý bước khởi tạo.

Sau khi push, mở trang repo và kiểm tra README cùng thư mục `deploy/debian`. Các lệnh cài trong [README](../README.md) và [hướng dẫn Debian](../deploy/debian/README.md) đã dùng URL chính thức. Nếu phát hành từ một bản fork, đổi chúng sang URL fork của bạn trước khi chia sẻ.

## 5. Cập nhật những lần sau

Từ gốc repo:

```powershell
git status --short
git add .
git diff --cached --stat
git commit -m "Update source and documentation"
git push
```

Nếu không có thay đổi thì không cần commit. Trên VPS, dùng phần [cập nhật ứng dụng](../deploy/debian/README.md#7-cập-nhật-từ-github) để pull và build lại.

## Link gửi cho người cài

Với repo Public, gửi:

```text
https://github.com/theaug1308/token-consume
```

Người cài dùng:

```bash
git clone https://github.com/theaug1308/token-consume.git
cd token-consume
```

Sau đó làm theo [README](../README.md) hoặc [hướng dẫn Debian VPS](../deploy/debian/README.md). Repo Private cần quyền đọc; nên dùng SSH key của người được cấp quyền hoặc deploy key chỉ đọc trên VPS, không nhúng token vào URL clone.

Clone repo tải mã nguồn. Nếu muốn người dùng tải EXE/binary và chạy ngay, chủ repo build riêng rồi tạo **GitHub Release** tại mục Releases → Draft a new release và đính kèm binary tương ứng. Không đính kèm config/key thật hay dữ liệu `runs/` vào release.
