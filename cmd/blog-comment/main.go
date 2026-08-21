package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

// version 由构建时 -ldflags "-X main.version=..." 注入。
var version = "dev"

type command struct {
	name string
	desc string
	run  func(ctx context.Context, args []string, stdout io.Writer) error
}

func commands() []command {
	return []command{
		{"serve", "启动 HTTP 服务", runServe},
		{"migrate", "执行数据库 migration 后退出", runMigrate},
		{"import-giscus", "从 GitHub Discussions 导入 giscus 历史数据", runImportGiscus},
		{"rerender", "用当前渲染规则重新生成全部评论的 body_html", runRerender},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		usage(stdout)
		return errors.New("缺少子命令")
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return nil
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	}
	for _, c := range commands() {
		if c.name == args[0] {
			return c.run(ctx, args[1:], stdout)
		}
	}
	usage(stdout)
	return fmt.Errorf("未知子命令 %q", args[0])
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "用法: blog-comment <子命令>")
	for _, c := range commands() {
		fmt.Fprintf(w, "  %-14s %s\n", c.name, c.desc)
	}
	fmt.Fprintf(w, "  %-14s %s\n", "version", "打印版本")
}
