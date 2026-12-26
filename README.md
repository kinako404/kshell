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
- **终端**：多标签、拖动换位置、复制标签；刷新页面或断网后接回原来的 shell；断线自动重连
- **系统监控**：负载、CPU、内存、进程、网速、延迟、磁盘，可选 GPU
- **文件**：目录树、上传下载、改权限、在线编辑、图片和视频预览
- **快捷命令**、**端口转发**（本地、远程、SOCKS5）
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
- kshell 自己只提供 http。放在公网时监听 `127.0.0.1:8096`，前面加 HTTPS 反向代理：

```nginx
location / {
    proxy_pass http://127.0.0.1:8096;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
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
