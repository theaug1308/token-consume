# Ubuntu VPS

The Go CLI runs on Ubuntu with the same configuration and systemd unit as Debian. Follow the [Debian installation guide](../debian/README.md) for cloning, building, running, and updating the application.

On Ubuntu 24.04 LTS or later, install the tools and check that Go is at least version 1.22:

```bash
sudo apt update
sudo apt install -y git golang-go curl jq ca-certificates tmux nano
go version
```

Older Ubuntu releases may need a newer Go toolchain; the Debian guide includes a user-local installation method.

The [example configuration](config.example.json) and [systemd unit](token-consume.service) in this directory match the Debian examples and remain available for existing installations. Keep both sets of templates consistent when changing deployment settings.
