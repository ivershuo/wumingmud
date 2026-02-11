package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/engine"
	"github.com/ivershuo/wumingmud/internal/observability"
	"github.com/ivershuo/wumingmud/internal/storage"
	"github.com/ivershuo/wumingmud/internal/transport/websocket"
)

func main() {
	// 加载配置
	cfg, worldCfg, err := config.LoadAll("./config", "./world")
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	// 初始化数据库
	db, err := storage.InitDB(cfg.Database.Path)
	if err != nil {
		log.Fatalf("Failed to init database: %v", err)
	}

	// 执行数据库迁移
	if err := storage.Migrate(db); err != nil {
		log.Fatalf("Failed to migrate database: %v", err)
	}

	// 初始化游戏引擎
	gameEngine := engine.New(db, worldCfg)

	// 启动引擎
	go gameEngine.Run()

	// 启动WebSocket服务器
	wsServer := websocket.NewServer(gameEngine, cfg.Game.SessionTimeout)
	go wsServer.Start(cfg.Server.Port)

	observability.Info(context.Background(), "server.startup", observability.Fields{
		"component":       "main",
		"port":            cfg.Server.Port,
		"log_level":       cfg.Log.Level,
		"log_format":      cfg.Log.Format,
		"log_output":      cfg.Log.Output,
		"session_timeout": cfg.Game.SessionTimeout,
	})

	log.Printf("无名江湖服务器启动成功！端口: %d", cfg.Server.Port)

	// 等待中断信号
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("正在关闭服务器...")

	// 优雅关闭
	gameEngine.Stop()
	wsServer.Stop()

	log.Println("服务器已关闭")
}
