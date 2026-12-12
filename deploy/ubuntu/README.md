# Ubuntu VPS

Người dùng chính của repo triển khai trên **Debian**. Hướng dẫn đầy đủ về clone GitHub, build CLI, cấu hình và systemd nằm tại [hướng dẫn Debian VPS](../debian/README.md).

Ubuntu cũng chạy được cùng binary Go CLI và systemd unit. Với Ubuntu 24.04 LTS, có thể dùng `sudo apt install git golang-go ca-certificates tmux nano` rồi kiểm tra `go version` đạt 1.22+; phần build/chạy còn lại giống hướng dẫn Debian. Các bản Ubuntu cũ có thể cần cài Go mới theo hướng dẫn đó.

[Config mẫu](config.example.json) và [service mẫu](token-consume.service) trong thư mục này được giữ để tương thích với các đường dẫn cũ. Chúng có cùng nội dung với [config Debian](../debian/config.example.json) và [service Debian](../debian/token-consume.service). Khi thêm tính năng deploy, cập nhật cả hai bản mẫu.
