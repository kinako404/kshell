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

For unattended installs set `KSHELL_MODE`, `KSHELL_ADDR`, `KSHELL_PASSWORD` (random when unset), `KSHELL_VERSION`, `KSHELL_TRUST_PROXY` and `KSHELL_USER` (the user the systemd service runs as).

## Features

- Server folders, drag and drop, tags (search `#tag` or click one to filter); password or key login; SOCKS5, HTTP or SSH jump
- Automatic proxy by the server's country or continent
- Touch layout for phones and tablets: tap to open, long press for menus, swipe and pinch in the terminal, a row of extra keys, full screen
- Tabbed terminals that survive page reloads and reconnect after drops, with the file, command and agent panel below or to the right
- Load, CPU, memory, processes, traffic, latency, disks and optional GPU
- File tree, favourite folders, upload, download, drag to move (with progress across disks), permissions, text editor, image and video preview
- Quick commands and port forwarding and SOCKS5 between the kshell host, servers and computers running the client
- Agents: a folder and any number of [omp](https://github.com/can1357/oh-my-pi) conversations per server, working in the terminal you are watching; one message to many servers
- MCP: let Kimi Code, Claude Code, Codex or omp work on your servers from a pasted code, without addresses or passwords

## Agents

Tick 开启绑定 Agent when editing a server. Set up a model for omp first: `docker exec -it kshell omp`, then `/login`. With systemd, install omp for the service user:

```bash
cd / && curl -fsSL https://omp.sh/install | sudo -u kshell -H sh
sudo -u kshell -H /var/lib/kshell/.local/bin/omp
```

omp can run commands on the bound server with the rights of the SSH account you entered.

## Network client

Run `kshell-client` on your own computer to open ports from a server's private network on it. It needs one outgoing WebSocket to the panel and no public IP. In 端口转发, choose 添加客户端 for a token and the command to run, then 添加转发 with the computer as 入口 (where the port opens) and the server as 出口 (where connections leave).

- Started without arguments it opens a window (a local page in Edge or Chrome) with the settings, status, open ports and log. Closing the window leaves it running with a tray icon; click the icon or start it again to get the window back. The icon's menu connects, disconnects and turns on starting at login. On Linux the desktop has to support StatusNotifierItem (GNOME needs the AppIndicator extension). With an address and token it runs in the terminal.
- It can reach the panel through a SOCKS5 or HTTP proxy: choose it in the window, or use `-proxy socks5://user:password@host:port` or `KSHELL_PROXY`.
- Builds for Windows (x64, ARM64) and Linux (x64, ARM64, ARMv7) are on the [releases page](https://github.com/kinako404/kshell/releases/latest). It reconnects by itself.
- TCP port mappings only, no virtual network adapter.
- To use a computer as 出口, allow it in the client's window or start the client with `-lan`.
- The panel decides which ports a client opens, so only run it for a panel you trust. Deleting the client revokes its token; emergency lockdown disconnects all clients. The IP allowlist does not apply to clients, HTTPS-only does.

## MCP

1. Turn it on in Settings → MCP and copy the ready-made configuration into Kimi Code, Claude Code, Codex or omp (once per agent).
2. In the connection manager, right-click a server or folder (or the top row for everything), choose 复制 MCP 口令 and pick how long it lasts.
3. Paste the code into the conversation: `MCPssh-xxxxxxxx why is the disk full?`

The agent can only use the servers behind that code, and sees nothing without one. It gets names and notes, never addresses, ports, users, passwords or keys; addresses are removed from errors too. Command output is passed through unchanged. A code only works together with the MCP token, and can be revoked in Settings → MCP.

Tools: `list_servers`, `run`, `terminal_read`, `terminal_type`, `upload` and `download` (the last two return a `curl` command valid for 10 minutes).

## Security

- Server passwords and private keys are encrypted with AES-256-GCM in `kshell.db`; the key is `secret.key` next to it. Back up both, and keep both private.
- Upgrading from the old session format signs out existing browsers once. The installer defaults to `127.0.0.1:8096` for new installations. Upgrades reuse the saved address; use `sudo KSHELL_ADDR=127.0.0.1:8096 bash install.sh upgrade` to switch to loopback.
- kshell serves HTTP. Terminate HTTPS on a local Caddy instance (or see the [nginx example](README.md#安全)):

```caddyfile
shell.example.com {
    reverse_proxy 127.0.0.1:8096
}
```

By default only loopback peers can supply `X-Forwarded-Proto` and the last IP in `X-Forwarded-For`. When the proxy runs on another host or sits behind Cloudflare, name it: `sudo KSHELL_ADDR=0.0.0.0:8096 KSHELL_TRUST_PROXY=10.0.0.1,cloudflare bash install.sh upgrade` (drop `cloudflare` if unused), and keep port 8096 off the public internet. Check the displayed IP and HTTPS status in Settings → 登录安全 before enabling the IP allowlist or HTTPS-only mode, especially behind a CDN. The allowlist covers web management. HTTPS-only also covers external MCP, with loopback access for internal agent calls.

- 登录安全: bind a TOTP app and save the eight single-use recovery codes shown once. Use a fresh code for login, password changes and security policy updates. Default idle timeout: 30 minutes; absolute lifetime: 24 hours.
- 登录设备: review recent events and revoke browser sessions. Signed-in pages show new login and rate limit notices. Revoking a session disconnects its SSH and Agent WebSockets; background jobs continue.
- Emergency lockdown signs everyone out, blocks login and MCP/Agent requests and ends tracking for pending batches. Already-started tasks may continue; check their conversations after unlocking. On the server run `sudo bash install.sh unlock`. Use `reset-2fa` to remove TOTP and recovery codes, or `reset-access` to clear IP and HTTPS restrictions. Each command acts independently and signs out all sessions. For manual installs run `./kshell -data /path/to/data unlock` etc.
- Automatic proxy selection sends server IPs to ip.sb or country.is.

## Build

```bash
go build -o kshell ./cmd/kshell
./kshell passwd
./kshell -addr 127.0.0.1:8096
```

## License

[MIT](LICENSE). Bundled: [omp](https://github.com/can1357/oh-my-pi) (docker image), [xterm.js](https://github.com/xtermjs/xterm.js) and [CodeMirror](https://codemirror.net/), all MIT.
