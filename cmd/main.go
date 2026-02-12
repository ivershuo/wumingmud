package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/engine"
	"github.com/ivershuo/wumingmud/internal/observability"
	"github.com/ivershuo/wumingmud/internal/storage"
	"github.com/ivershuo/wumingmud/internal/transport/websocket"
)

func main() {
	configDirFlag := flag.String("config-dir", "", "directory containing server.yaml")
	worldDirFlag := flag.String("world-dir", "", "directory containing world configuration")
	envFileFlag := flag.String("env-file", "", "path to .env file (optional)")
	flag.Parse()

	configDir := firstNonEmpty(*configDirFlag, os.Getenv("CONFIG_DIR"), "./config")
	worldDir := firstNonEmpty(*worldDirFlag, os.Getenv("WORLD_DIR"), "./world")
	envFile := firstNonEmpty(*envFileFlag, os.Getenv("ENV_FILE"), ".env")

	if err := config.LoadDotEnvIfExists(envFile); err != nil {
		log.Fatalf("Failed to load env file %s: %v", envFile, err)
	}

	absConfigDir, err := filepath.Abs(configDir)
	if err != nil {
		log.Fatalf("Failed to resolve config dir: %v", err)
	}
	absWorldDir, err := filepath.Abs(worldDir)
	if err != nil {
		log.Fatalf("Failed to resolve world dir: %v", err)
	}

	// 加载配置
	cfg, worldCfg, err := config.LoadAll(absConfigDir, absWorldDir)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	if err := setupLogOutput(cfg.Log.Output); err != nil {
		log.Fatalf("Failed to setup log output: %v", err)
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

	observability.Info(context.Background(), "server.startup", observability.Fields{
		"component":       "main",
		"port":            cfg.Server.Port,
		"host":            cfg.Server.Host,
		"log_level":       cfg.Log.Level,
		"log_format":      cfg.Log.Format,
		"log_output":      cfg.Log.Output,
		"llm_enabled":     cfg.LLM.Enabled,
		"llm_provider":    cfg.LLM.Provider,
		"llm_model":       cfg.LLM.Model,
		"llm_base_url":    cfg.LLM.BaseURL,
		"llm_has_api_key": cfg.LLM.APIKey != "",
		"session_timeout": cfg.Game.SessionTimeout,
		"config_dir":      absConfigDir,
		"world_dir":       absWorldDir,
	})

	go func() {
		// 等待中断信号
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		<-quit

		log.Println("正在关闭服务器...")
		gameEngine.Stop()
		if err := wsServer.Stop(); err != nil {
			log.Printf("WebSocket server shutdown error: %v", err)
		}
		log.Println("服务器已关闭")
	}()

	if err := wsServer.Start(cfg.Server.Host, cfg.Server.Port); err != nil && err != http.ErrServerClosed {
		log.Fatalf("WebSocket server failed: %v", err)
	}

	log.Printf("无名江湖服务器已停止")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func setupLogOutput(output string) error {
	if output == "" || output == "stdout" || output == "-" {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return err
	}

	f, err := os.OpenFile(output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}

	log.SetOutput(f)
	return nil
}
