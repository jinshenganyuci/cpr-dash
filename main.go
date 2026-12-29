package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		c := http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get("http://127.0.0.1:8080/healthz")
		if err != nil || resp.StatusCode != 200 {
			os.Exit(1)
		}
		resp.Body.Close()
		return
	}
	if zone := os.Getenv("TZ"); zone != "" {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			log.Fatal("TZ 无效，请指定 IANA 时区")
		}
		time.Local = loc
	}
	dir := os.Getenv("DASH_DATA_DIR")
	if dir == "" {
		dir = "./data"
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		log.Fatal(err)
	}
	// Docker creates a missing bind-mount as root. Take ownership of this
	// directory alone, then permanently drop privileges before opening any files.
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 65532, 65532); err != nil {
			log.Fatal(err)
		}
		if err := syscall.Setgroups(nil); err != nil {
			log.Fatal(err)
		}
		if err := syscall.Setgid(65532); err != nil {
			log.Fatal(err)
		}
		if err := syscall.Setuid(65532); err != nil {
			log.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0700); err != nil {
		log.Fatal(err)
	}
	a, err := openApp(dir, os.Getenv("DASH_ADMIN_PASSWORD"))
	os.Unsetenv("DASH_ADMIN_PASSWORD")
	if err != nil {
		log.Fatal(err)
	}
	defer a.store.lock.Close()
	if a.cfg.Password.Hash == "" {
		log.Print("管理入口已锁定，请在启动环境设置 DASH_ADMIN_PASSWORD 后重新启动")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	go func() { a.run(ctx); close(done) }()
	srv := &http.Server{Addr: ":8080", Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() { <-ctx.Done(); shutdown(srv) }()
	log.Print("CPR Dash 已启动，监听 8080")
	err = srv.ListenAndServe()
	if !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	stop()
	<-done
}
