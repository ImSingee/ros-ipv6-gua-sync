# ROS IPv6 GUA Sync

Go utility that keeps a RouterOS IPv6 firewall address-list in sync with the Global
Unicast (GUA) addresses currently configured on one of your local network
interfaces. The program is meant for setups where the ISP hands out dynamic
IPv6 prefixes and you want the router firewall/queues to always follow the
latest addresses used by the host.

## Features

- Polls a chosen local interface every minute (default) and collects all
  GUA IPv6 addresses (`2000::/3`, excluding link-local/loopback/ULA) in
  `ip/128` form.
- Connects to RouterOS using the API and keeps the configured address-list in
  sync: new addresses are added, stale entries are removed.
- Automatically appends the default API port (`8728`) when you only provide the
  RouterOS hostname/IP.
- Gracefully handles connection failures by attempting to re‑dial the RouterOS
  API before the next sync cycle.

## Requirements

- Go 1.25 or newer (see `go.mod`).
- RouterOS device with the API service enabled (`/ip service enable api` or
  `/ip service enable api-ssl`).
- RouterOS user with permission to read and write `/ipv6/firewall/address-list`
  entries.

## Build

```bash
go build -o ros-ipv6-gua-sync ./...
```

Cross-compiling is possible by setting `GOOS`/`GOARCH`, e.g.:

```bash
GOOS=linux GOARCH=amd64 go build -o ros-ipv6-gua-sync-linux ./...
```

## Usage

```
./ros-ipv6-gua-sync \
  --interface en0 \
  --ros-addr 192.168.88.1 \
  --ros-username apiuser \
  --ros-password apipass \
  --ros-address-list-name my-ipv6-list \
  --interval 1m
```

### Flags

| Flag | Description |
| --- | --- |
| `--interface` | Local network interface to watch for IPv6 addresses (required). |
| `--ros-addr` | RouterOS IP/host and optional port, e.g. `192.168.88.1:8728`. Port defaults to `8728` when omitted. |
| `--ros-username` / `--ros-password` | RouterOS credentials with access to the IPv6 firewall address-list (required). |
| `--ros-address-list-name` | Name of the RouterOS IPv6 firewall address-list to sync (required). |
| `--interval` | Sync interval, accepts Go duration strings (`30s`, `2m`, …). Defaults to 1 minute. |

Exit code `2` is returned when a required flag is missing. Other errors are
logged but do not stop the program; it keeps retrying every interval unless you
send `SIGINT`/`SIGTERM`.

## RouterOS preparation

1. Ensure the IPv6 package is enabled and create the address-list that the
   program will manage:
   ```
   /ipv6/firewall/address-list add list=my-ipv6-list address=::/0 comment="placeholder"
   ```
   (The placeholder entry can be removed after the first sync.)
2. Create/assign an API user with permissions to read/write that list.
3. Allow API access from the machine where this program will run.

## How it works

1. The program queries the selected interface for all configured IPv6 addresses
   and filters out anything that is not a GUA.
2. It fetches the current entries of the RouterOS address-list (only `.id` and
   `address` fields to reduce bandwidth).
3. Missing addresses are added, and stale entries (not present locally anymore)
   are removed in RouterOS.
4. Statistics and errors are logged with timestamps for easy monitoring.

The logic lives entirely in `main.go` and can be imported into other projects if
you wish to customize the sync behavior.

## Running as a service

On systemd-based hosts you can wrap the binary with a unit file like:

```ini
[Unit]
Description=RouterOS IPv6 GUA Sync
After=network-online.target

[Service]
ExecStart=/usr/local/bin/ros-ipv6-gua-sync --interface enp6s0 --ros-addr 192.168.88.1 --ros-username apiuser --ros-password apipass --ros-address-list-name my-ipv6-list
Restart=always
RestartSec=10

[Install]
WantedBy=multi-user.target
```

Reload systemd and enable the service:

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now ros-ipv6-gua-sync.service
```

## Logging & troubleshooting

- Logs include timestamps with microsecond precision and are written to stdout;
  redirect them to your favorite log aggregator if needed.
- Use `--interval` with a short duration (e.g. `10s`) while testing.
- Run with `ROUTEROS_DEBUG=1` (environment variable provided by the upstream
  RouterOS client) for verbose API traces.

## License

This project does not currently ship with an explicit license. Please add one
if you plan to distribute binaries.
