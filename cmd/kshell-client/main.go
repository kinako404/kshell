// Command kshell-client joins this machine to a kshell panel over one
// WebSocket. The panel decides which ports it opens; see 端口转发 there.
//
//	kshell-client [-background]                              open the window, or only the tray icon
//	kshell-client [-lan] [-proxy URL] <panel address> <token>
//	kshell-client version
//
// The address, token and proxy can come from KSHELL_URL, KSHELL_TOKEN and
// KSHELL_PROXY instead, which keeps secrets out of the process list.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"kshell/internal/link"
)

// version is set at release time with -ldflags "-X main.version=v0.1.0".
var version = "dev"

func newClient(u *url.URL, token link.Token, lan bool, proxy link.Proxy) *link.Client {
	host, _ := os.Hostname()
	return &link.Client{URL: u, Token: token, Proxy: proxy, Logf: log.Printf,
		Info: link.Info{Host: host, OS: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: lan}}
}

// appArgs 让 Edge、Chrome 开一个没有地址栏的窗口。
func appArgs(url string) []string { return []string{"--app=" + url, "--window-size=560,760"} }

func main() {
	lan := flag.Bool("lan", false, "允许面板通过这台机器访问它能连到的地址（本机和内网）")
	via := flag.String("proxy", os.Getenv("KSHELL_PROXY"), "经过代理连面板：socks5://[用户:密码@]地址:端口 或 http://…；none = 直连；不写就看环境变量 HTTPS_PROXY")
	noBrowser := flag.Bool("no-browser", false, "打开界面时只显示地址，不启动浏览器")
	background := flag.Bool("background", false, "在后台运行，不打开窗口；开机自动启动用它")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, `用法:
  kshell-client                                        打开界面
  kshell-client [-lan] [-proxy 代理] <面板地址> <令牌>   在终端里运行
令牌在面板的 端口转发 → 添加客户端 里生成。也可以用环境变量 KSHELL_URL、KSHELL_TOKEN、KSHELL_PROXY。`)
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.Arg(0) == "version" {
		fmt.Println("kshell-client", version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr, secret := cmp.Or(flag.Arg(0), os.Getenv("KSHELL_URL")), cmp.Or(flag.Arg(1), os.Getenv("KSHELL_TOKEN"))
	if addr == "" && secret == "" && (*noBrowser || *background || hasDesktop()) {
		open := openWindow
		if *noBrowser {
			open = func(url string) error {
				_, err := fmt.Println(url)
				return err
			}
		} else {
			leaveConsole()
		}
		if err := runUI(ctx, open, *background, !*noBrowser && hasDesktop()); err != nil {
			showError(err.Error())
			log.Fatal(err)
		}
		return
	}
	if addr == "" || secret == "" || flag.NArg() > 2 {
		flag.Usage()
		os.Exit(2)
	}
	u, err := link.ParseURL(addr)
	if err != nil {
		log.Fatal(err)
	}
	token, err := link.ParseToken(secret)
	if err != nil {
		log.Fatal(err)
	}
	proxy, err := link.ParseProxy(*via)
	if err != nil {
		log.Fatal(err)
	}
	newClient(u, token, *lan, proxy).Run(ctx)
}
