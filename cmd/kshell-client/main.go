// Command kshell-client joins this machine to a kshell panel over one
// WebSocket. The panel decides which ports it opens; see 端口转发 there.
//
//	kshell-client [-lan] <panel address> <token>
//	kshell-client version
//
// The address and token can come from KSHELL_URL and KSHELL_TOKEN instead,
// which keeps the token out of the process list.
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"kshell/internal/link"
)

// version is set at release time with -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	lan := flag.Bool("lan", false, "允许面板通过这台机器访问它能连到的地址（本机和内网）")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: kshell-client [-lan] <面板地址> <令牌>\n令牌在面板的 端口转发 → 添加客户端 里生成。也可以用环境变量 KSHELL_URL、KSHELL_TOKEN。")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.Arg(0) == "version" {
		fmt.Println("kshell-client", version)
		return
	}
	addr, secret := cmp.Or(flag.Arg(0), os.Getenv("KSHELL_URL")), cmp.Or(flag.Arg(1), os.Getenv("KSHELL_TOKEN"))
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
	host, _ := os.Hostname()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := link.Client{URL: u, Token: token, Logf: log.Printf,
		Info: link.Info{Host: host, OS: runtime.GOOS + "/" + runtime.GOARCH, Version: version, LAN: *lan}}
	c.Run(ctx)
}
