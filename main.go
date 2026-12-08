package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/engine"
	"github.com/guihuatu2022/2027-openlist-helper/internal/notify"
	"github.com/guihuatu2022/2027-openlist-helper/internal/openlist"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
	"github.com/guihuatu2022/2027-openlist-helper/internal/web"
)

var AppVersion = "dev"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:18080", "Web 控制台监听地址（默认仅本地回环）")
	dataDir := flag.String("data", "./data", "数据库与加密密钥存放目录")
	cacheDir := flag.String("cache", "./cache", "本地蓄水池中转缓存目录")
	flag.Parse()

	secretBox, err := config.NewSecretBox(*dataDir)
	if err != nil {
		log.Fatalf("初始化加密密钥失败: %v", err)
	}

	st, err := store.Open(*dataDir, secretBox)
	if err != nil {
		log.Fatalf("初始化 SQLite 数据库失败: %v", err)
	}
	defer st.Close()

	cfg, err := st.LoadSettings()
	if err != nil {
		log.Fatalf("加载系统配置失败: %v", err)
	}

	olClient := openlist.NewClient(cfg.OpenListURL, cfg.OpenListUsername, cfg.OpenListPassword, cfg.OpenListToken)
	notifier := notify.NewNotifier()
	eng := engine.NewEngine(st, olClient, notifier, *cacheDir)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sched := engine.NewScheduler(eng, *dataDir)
	go sched.Start(ctx)

	srv := web.NewServer(eng, AppVersion)
	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       120 * time.Second,
		IdleTimeout:       120 * time.Second,
		// 不设置 WriteTimeout：SSE 日志流是长连接，写超时会把它掐断
	}

	eng.Log("INFO", "系统", "OpenList Helper (%s) 已启动，监听 http://%s", AppVersion, *listenAddr)
	log.Printf("OpenList Helper (%s) listening on http://%s", AppVersion, *listenAddr)

	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	log.Println("收到退出信号，正在优雅停机...")
	eng.StopGracefully()
	// 等当前单集校验落盘后再关库，避免流水线协程在 Store 关闭后继续写库
	if !eng.WaitForIdle(20 * time.Second) {
		log.Println("等待流水线收工超时（20s），强制继续退出。")
	}
	cancel()

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutCancel()
	_ = httpSrv.Shutdown(shutCtx)
	log.Println("服务已安全退出。")
}
