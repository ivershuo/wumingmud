package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ivershuo/wumingmud/internal/config"
	"github.com/ivershuo/wumingmud/internal/worldedit"
)

func main() {
	var worldDir string
	var configDir string
	var envFile string
	var addr string

	flag.StringVar(&worldDir, "world-dir", firstNonEmpty(os.Getenv("WORLD_DIR"), "./world"), "world directory")
	flag.StringVar(&configDir, "config-dir", firstNonEmpty(os.Getenv("CONFIG_DIR"), "./config"), "config directory")
	flag.StringVar(&envFile, "env-file", firstNonEmpty(os.Getenv("ENV_FILE"), ".env"), "env file path")
	flag.StringVar(&addr, "addr", firstNonEmpty(os.Getenv("WORLD_EDITOR_ADDR"), "127.0.0.1:8091"), "listen address")
	flag.Parse()

	if err := config.LoadDotEnvIfExists(envFile); err != nil {
		log.Printf("load env failed: %v", err)
	}
	if _, err := config.Load(filepath.Join(configDir, "server.yaml")); err != nil {
		log.Printf("load server config failed, fallback to env-only: %v", err)
	}

	srv := worldedit.NewServer(worldDir)
	log.Printf("world editor listening on http://%s\n", addr)
	if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
		log.Fatalf("world editor failed: %v", err)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
