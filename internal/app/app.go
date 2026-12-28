// Package app 是 kshell 本体：网页版 SSH 客户端。前端在 web/，打包进二进制。
package app

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// setPassword 从标准输入读登录密码（输入两次），设好后所有已登录会话失效。
func setPassword(a *Auth) error {
	in := bufio.NewReader(os.Stdin)
	read := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := read("新密码（输入会显示在屏幕上）: ")
	if err != nil {
		return err
	}
	if len([]rune(pw)) < 8 {
		return errors.New("密码至少 8 个字符")
	}
	again, err := read("再输入一次: ")
	if err != nil {
		return err
	}
	if pw != again {
		return errors.New("两次输入不一样")
	}
	if err := a.SetPassword(pw); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "密码已设置，之前登录的会话都已失效。")
	return nil
}

// Main 解析命令行并运行服务或管理子命令。
func Main(version string) {
	addr := flag.String("addr", "127.0.0.1:8096", "监听地址")
	dataDir := flag.String("data", "data", "数据目录（数据库和加密密钥）")
	trustProxy := flag.String("trust-proxy", "", "不在本机的反向代理的 IP 或网段，逗号隔开；前面有 Cloudflare 时加上 cloudflare")
	flag.Parse()
	if flag.Arg(0) == "version" {
		fmt.Println("kshell", version)
		return
	}

	var err error
	if trusted, err = parseProxyTrust(*trustProxy); err != nil {
		log.Fatal(err)
	}

	// 数据目录里有服务器密码和私钥，新建的文件一律只给自己读写。
	syscall.Umask(0o077)
	dbPath := filepath.Join(*dataDir, "kshell.db")
	switch flag.Arg(0) {
	case "unlock", "reset-access", "reset-2fa":
		if f, err := os.Stat(dbPath); err != nil || !f.Mode().IsRegular() || f.Size() == 0 {
			log.Fatalf("找不到已有数据库 %s，请检查 -data", dbPath)
		}
	default:
		if err := os.MkdirAll(*dataDir, 0o700); err != nil {
			log.Fatal(err)
		}
	}
	st, err := OpenStore(dbPath)
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	auth := newAuth(st)
	switch flag.Arg(0) {
	case "":
	case "passwd":
		if err := setPassword(auth); err != nil {
			log.Fatal(err)
		}
		return
	case "password-set": // 安装脚本用：设过密码就正常退出，没设过退出码 1
		if h, err := auth.passwordHash(); err != nil {
			log.Fatal(err)
		} else if h == "" {
			os.Exit(1)
		}
		return
	case "unlock", "reset-access", "reset-2fa":
		if err := auth.recoverAccess(flag.Arg(0)); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(os.Stderr, "已执行 %s（%s），请重新登录。\n", flag.Arg(0), dbPath)
		return
	default:
		log.Fatalf("不认识的子命令 %q（可用：passwd、password-set、unlock、reset-access、reset-2fa、version）", flag.Arg(0))
	}
	box, err := openSecretBox(filepath.Join(*dataDir, "secret.key"), st)
	if err != nil {
		log.Fatal(err)
	}
	st.box = box

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	s := newServer(ctx, *addr, dir, st, auth)
	s.renameAgentDirs()
	go s.sftpReap()
	go auth.watchSessions(ctx)
	if err := s.startForwards(); err != nil {
		log.Fatalf("启动端口转发失败: %v", err)
	}
	srv := &http.Server{Addr: *addr, Handler: s.routes(), ReadHeaderTimeout: 20 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	if h, err := auth.passwordHash(); err == nil && h == "" {
		log.Printf("还没有设置登录密码，先运行: kshell -data %s passwd", *dataDir)
	}
	log.Printf("kshell %s: http://%s", version, *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
