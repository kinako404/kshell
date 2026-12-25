# <img src="internal/app/web/favicon.svg" alt="" width="36" align="top"> kshell

[简体中文](README.md) | **English**

A self-hosted web SSH client laid out like FinalShell: system monitor on the left, tabbed terminals on top, files, quick commands and agents below. One Go binary and one SQLite file. The interface is in Chinese.

![Terminal, system monitor and files](docs/images/main.png)

## Install

Linux (amd64 / arm64). The script asks whether to use systemd or docker:

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo bash
```

Or choose up front with `| sudo bash -s -- docker` or `| sudo bash -s -- systemd`.

Both keep their data in `/var/lib/kshell`; run the script again with the other mode to switch. The docker image (`ghcr.io/kinako404/kshell`) has omp built in and uses the host network, so forwarded ports and LAN addresses work directly.

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh -o install.sh
sudo bash install.sh upgrade
sudo bash install.sh passwd
sudo bash install.sh uninstall [--purge]
```

For unattended installs set `KSHELL_MODE`, `KSHELL_ADDR`, `KSHELL_PASSWORD` (random when unset), `KSHELL_VERSION` and `KSHELL_USER` (the user the systemd service runs as).

## Features

- Server folders, drag and drop, search; password or key login; SOCKS5, HTTP or SSH jump
- Automatic proxy by the server's country or continent
- Tabbed terminals that survive page reloads and reconnect after drops
- Load, CPU, memory, processes, traffic, latency, disks and optional GPU
- File tree, upload, download, permissions, text editor, image and video preview
- Quick commands and port forwarding (local, remote, SOCKS5)
- Agents: a folder and any number of [omp](https://github.com/can1357/oh-my-pi) conversations per server, working in the terminal you are watching; one message to many servers
- MCP: let Kimi Code, Claude Code, Codex or omp on other machines list your servers, run commands and copy files

## Agents

Tick 开启绑定 Agent when editing a server. Set up a model for omp first: `docker exec -it kshell omp`, then `/login`. With systemd, install omp for the service user:

```bash
cd / && curl -fsSL https://omp.sh/install | sudo -u kshell -H sh
sudo -u kshell -H /var/lib/kshell/.local/bin/omp
```

omp can run commands on the bound server with the rights of the SSH account you entered.

## MCP

Settings → MCP turns on `http://<kshell>/mcp` and shows ready-made configuration for Kimi Code, Claude Code, Codex and omp. Tools: `list_servers`, `run`, `terminal_read`, `terminal_type`, `upload` and `download` (the last two return a `curl` command valid for 10 minutes). Agents never see server passwords or keys, but they can run commands on **every** server with the saved accounts, so guard the token like a password.

## Security

- Server passwords and private keys are encrypted with AES-256-GCM in `kshell.db`; the key is `secret.key` next to it. Back up both, and keep both private.
- kshell speaks plain http. On public networks listen on `127.0.0.1:8096` behind an HTTPS reverse proxy that passes `Host` and WebSocket upgrades (nginx example in the [Chinese README](README.md#安全)).
- Automatic proxy selection sends server IPs to ip.sb or country.is.

## Build

```bash
go build -o kshell ./cmd/kshell
./kshell passwd
./kshell -addr 127.0.0.1:8096
```

## License

[MIT](LICENSE). Bundled: [omp](https://github.com/can1357/oh-my-pi) (docker image), [xterm.js](https://github.com/xtermjs/xterm.js) and [CodeMirror](https://codemirror.net/), all MIT.
