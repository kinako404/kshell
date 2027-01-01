# <img src="internal/app/web/favicon.svg" alt="" width="36" align="top"> kshell

**简体中文** | [English](README.en-US.md)

自己部署的网页版 SSH 客户端，布局参考 FinalShell：左边系统监控，上面多标签终端，下面文件、快捷命令和 Agent。一个 Go 程序加一个 SQLite 文件，浏览器打开就能用。

![终端、系统监控和文件管理](docs/images/main.png)

## 安装

Linux（amd64 / arm64），一条命令，运行后选 systemd 或 docker：

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo bash
```

也可以直接指定：

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo bash -s -- docker
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo bash -s -- systemd
```

| | systemd | docker |
|---|---|---|
| 程序 | `/opt/kshell/kshell` | `ghcr.io/kinako404/kshell` |
| omp（Agent 用） | 自己装 | 镜像自带 |
| 数据 | `/var/lib/kshell` | `/var/lib/kshell`（挂到容器的 `/data`） |
| 日志 | `journalctl -u kshell -f` | `docker logs -f kshell` |

两种方式用同一个数据目录，再运行一次选另一种就能切换，服务器列表和密码都在。

其它命令：

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh -o install.sh
sudo bash install.sh upgrade              # 升级
sudo bash install.sh passwd               # 改登录密码
sudo bash install.sh uninstall            # 卸载，保留数据
sudo bash install.sh uninstall --purge    # 连数据一起删
```

无人值守时用环境变量，没给密码会随机生成并显示出来：

```bash
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh \
  | sudo KSHELL_MODE=docker KSHELL_ADDR=127.0.0.1:8096 KSHELL_PASSWORD='至少八位' bash
```

`KSHELL_VERSION=v0.1.0` 装指定版本，`KSHELL_USER=root` 让 systemd 服务用现有的用户运行。

## 功能

- **连接管理**：文件夹分组、拖动；打标签，搜 `#香港` 或点标签就能过滤；密码或密钥登录；跳板可选 SOCKS5、HTTP、另一台 SSH 服务器
- **傻瓜跳板**：按服务器所在国家 / 大洲自动选代理，每次连接时判断
- **触控**：手机、平板能用。点一下打开，长按出菜单；终端能滑动、双指缩放字号，多一排 Esc、Tab、Ctrl、方向键；可以全屏
- **终端**：多标签、拖动换位置、复制标签、关闭其他 / 全部；刷新页面或断网后接回原来的 shell；断线自动重连；文件、命令和 Agent 面板可以放在终端下面或右边
- **系统监控**：负载、CPU、内存、进程、网速、延迟、磁盘，可选 GPU
- **文件**：目录树、收藏文件夹、上传下载、多选后拖进文件夹移动（跨磁盘有进度条，能取消）、改权限、在线编辑、图片和视频预览
- **快捷命令**、**端口转发**（端口转发、SOCKS5，入口和出口可以是 kshell 本机、服务器或装了客户端的电脑）
- **Agent**：每台服务器一个独立文件夹和多个 [omp](https://github.com/can1357/oh-my-pi) 对话，命令可以直接在你眼前的终端里执行；📣 一条消息群发给多台服务器
- **MCP**：让别的机器上的 Kimi Code、Claude Code、Codex、omp 操作你的服务器。贴一串口令就行，不用给地址和密码

![连接管理器](docs/images/manager.png)

## 使用 Agent

编辑服务器，勾上“开启绑定 Agent”，终端下面的 Agent 标签里就能新建对话。第一次用要先给 omp 配好模型：

```bash
docker exec -it kshell omp     # docker：镜像自带 omp，在里面输入 /login
```

systemd 方式要先给运行 kshell 的用户装 omp：

```bash
cd / && curl -fsSL https://omp.sh/install | sudo -u kshell -H sh
sudo -u kshell -H /var/lib/kshell/.local/bin/omp
```

已经在本机配好 omp 的，把 `~/.omp/agent` 里的 `config.yml`、`models.yml`、`agent.db` 复制到 `/var/lib/kshell/.omp/agent/`，再运行一次 `install.sh upgrade`。

omp 能在绑定的服务器上执行命令，权限等于你填的那个 SSH 账号。

## 组网客户端

在自己的电脑上运行一个小程序，就能把服务器内网的端口开到电脑上。它只用一条 WebSocket 连面板，电脑不用公网 IP，服务器也不用多开端口。

1. 打开 端口转发 → 添加客户端，起个名字，选电脑的系统，下载后双击打开，把面板给的整条命令贴进“令牌”框，点“连接”。
2. 点“添加转发”：入口选这台电脑、填本地端口，出口选服务器、填内网地址，比如 `127.0.0.1:3306`。
3. 在电脑上连 `127.0.0.1:本地端口`。

窗口里能看到连接状态、打开了哪些端口和日志。关掉窗口后它继续在后台运行，点托盘图标或再打开一次程序就能回到窗口，“退出程序”才会断开。右键托盘图标能连接、断开，也能打开“开机自动启动”。Linux 桌面要支持托盘图标（GNOME 需要 AppIndicator 扩展），不支持时别的功能照常。窗口是用 Edge 或 Chrome 打开的本机页面，只有你自己能用；令牌和代理密码存在用户配置目录的 `kshell-client/config.json`。

没有桌面的机器在终端里运行：

```bash
kshell-client https://shell.example.com KSlink-xxxx
kshell-client -proxy socks5://127.0.0.1:1080 https://shell.example.com KSlink-xxxx
```

令牌和代理也可以放在环境变量 `KSHELL_TOKEN`、`KSHELL_PROXY` 里。代理支持 SOCKS5 和 HTTP，带密码写成 `socks5://用户:密码@地址:端口`。命令行不写代理时用系统的 `HTTPS_PROXY`，窗口里选“不用代理”就是直连。

- 有 Windows（x64、ARM64）和 Linux（x64、ARM64、ARMv7）版，在 [发布页](https://github.com/kinako404/kshell/releases/latest) 下载。断线会自动重连。
- 只转发 TCP，按端口映射，不会新建虚拟网卡。
- 出口选客户端时，可以从别处访问那台电脑的内网，要在它的窗口里勾上“允许面板访问…”，或者启动时加 `-lan`。
- 开哪些端口由面板决定，能登录面板的人就能在客户端上开端口，只在信任这个面板的机器上运行。
- 在面板里删除客户端，令牌马上作废。紧急锁定会断开所有客户端。网页的 IP 白名单不限制客户端，“仅允许 HTTPS”对它有效。

## 给别的 agent 用（MCP）

1. 设置 → MCP，打开“让其它 agent 使用这里的服务器”，选你用的 agent，把显示的配置复制过去。每个 agent 只用配一次。
2. 在连接管理器里右键一台服务器或一个文件夹（右键最上面的“连接”是全部），点“复制 MCP 口令”，选有效期。
3. 把口令贴进对话，比如 `MCPssh-xxxxxxxx 看看磁盘为什么满了`。

agent 只能操作口令管着的那几台，没有口令时什么都看不到。它拿到的只有名称和备注，没有地址、端口、用户名、密码和密钥，报错里的地址也会去掉。命令的输出不改动，里面有 IP 的话它看得到。

口令要和 MCP 令牌一起才有用。在 设置 → MCP 里能看到所有口令、上次什么时候用的，可以随时作废。

| 工具 | 作用 |
|---|---|
| `list_servers` | 列出口令管着的服务器 |
| `run` | 执行命令，返回输出和退出码。开着终端时在终端里执行，看得到过程（设置里可以关） |
| `terminal_read` / `terminal_type` | 看、操作你正开着的终端 |
| `upload` / `download` | 返回一条 10 分钟有效的 `curl` 命令，agent 在自己的机器上执行它来传文件 |

## 安全

- 服务器密码和私钥用 AES-256-GCM 加密后存进 `kshell.db`，密钥是同目录的 `secret.key`。备份时两个都要带上，两个一起泄露就等于密码泄露。
- 首次升级到带设备管理的版本会退出旧会话。新安装默认监听 `127.0.0.1:8096`；升级沿用原监听地址，已有服务可用 `sudo KSHELL_ADDR=127.0.0.1:8096 bash install.sh upgrade` 改回回环监听。
- kshell 提供 HTTP。同机 Caddy 在公网终止 HTTPS，下面的 Caddyfile 就能转发网页和 WebSocket：

```caddyfile
shell.example.com {
    reverse_proxy 127.0.0.1:8096
}
```

kshell 默认仅信任从回环地址传来的 `X-Forwarded-Proto` 和 `X-Forwarded-For` 的最后一个地址。反向代理在另一台机器上，或前面还有 Cloudflare 时，要写明信任谁，不然会登录不了或 IP 不对：

```bash
sudo KSHELL_ADDR=0.0.0.0:8096 KSHELL_TRUST_PROXY=10.0.0.1,cloudflare bash install.sh upgrade
```

`10.0.0.1` 换成代理的地址，没用 Cloudflare 就去掉 `cloudflare`。这时别让 8096 端口直接暴露在公网。通过 HTTPS 访问并核对 IP 后，再开启「仅允许 HTTPS」和白名单。白名单只限制网页管理，HTTPS 要求也适用于外部 MCP；本机绑定 Agent 仍可通过回环使用内部接口。

- 「登录安全」可绑定 TOTP 验证器，8 个一次性恢复码只显示一次。登录、改密码和修改安全策略时，动态码每次只能使用一次。默认空闲 30 分钟退出，最长登录 24 小时。
- 「登录设备」可查看最近的安全记录和退出设备。新登录、连续失败触发限流时会在已登录页面内提醒。撤销会话会断开对应浏览器的 SSH/Agent 连接，后台任务继续运行。
- 紧急锁定退出全部设备，暂停登录及 MCP/Agent 接口，结束未完成的群发跟踪。已开始的任务可能仍在执行，解锁后请核对对话。用安装脚本在服务器本机恢复：`sudo bash install.sh unlock` 解锁，`reset-2fa` 清除验证器和恢复码，`reset-access` 清除白名单和 HTTPS 限制。每个命令各自生效，都会退出全部设备。手动安装可用 `./kshell -data /实际数据目录 unlock` 等。

同机 nginx 示例（在 HTTPS 站点内）：

```nginx
location / {
    proxy_pass http://127.0.0.1:8096;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 1d;
    client_max_body_size 0;
}
```

- docker 方式用宿主机网络，这样端口转发开的端口和内网地址都能直接用。
- 开启傻瓜跳板后，会把服务器 IP 发给 ip.sb 或 country.is 查询地区。

## 从源码编译

```bash
go build -o kshell ./cmd/kshell
./kshell passwd
./kshell -addr 127.0.0.1:8096
```

数据默认放在当前目录的 `data/`。以前用 root 手动运行的，要改成服务：先停掉它，然后

```bash
sudo mkdir -p /var/lib/kshell && sudo cp -a data/. /var/lib/kshell/
curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo KSHELL_USER=root bash -s -- systemd
```

自己构建镜像：`docker build -t kshell .`，用 `--build-arg OMP_VERSION=v19.8.12` 指定 omp 版本。

## 许可证

[MIT](LICENSE)。镜像里的 omp 是 [can1357/oh-my-pi](https://github.com/can1357/oh-my-pi)（MIT）；网页里用了 [xterm.js](https://github.com/xtermjs/xterm.js) 和 [CodeMirror](https://codemirror.net/)（MIT）。
