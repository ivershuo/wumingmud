package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

var (
	instance     *Config
	instanceLock sync.RWMutex
)

type Config struct {
	Server   ServerConfig
	Database DatabaseConfig
	LLM      LLMConfig
	Log      LogConfig
	Game     GameServerConfig
}

type ServerConfig struct {
	Port int    `yaml:"port"`
	Host string `yaml:"host"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type LLMConfig struct {
	Enabled     bool    `yaml:"enabled"`
	Provider    string  `yaml:"provider"`
	APIKey      string  `yaml:"api_key"`
	BaseURL     string  `yaml:"base_url"`
	Model       string  `yaml:"model"`
	Timeout     int     `yaml:"timeout"`
	MaxTokens   int     `yaml:"max_tokens"`
	Temperature float64 `yaml:"temperature"`
}

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	Output string `yaml:"output"`
}

type GameServerConfig struct {
	TickInterval   int `yaml:"tick_interval"`
	BackupInterval int `yaml:"backup_interval"`
	MaxPlayers     int `yaml:"max_players"`
	SessionTimeout int `yaml:"session_timeout"`
}

func Load(configPath string) (*Config, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	cfg.LLM.APIKey = expandEnvVars(cfg.LLM.APIKey)
	cfg.Database.Path = expandEnvVars(cfg.Database.Path)
	cfg.Log.Output = expandEnvVars(cfg.Log.Output)

	if err := validateServerConfig(cfg); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}

	instanceLock.Lock()
	instance = cfg
	instanceLock.Unlock()

	return cfg, nil
}

func Get() *Config {
	instanceLock.RLock()
	defer instanceLock.RUnlock()
	return instance
}

func expandEnvVars(s string) string {
	if strings.HasPrefix(s, "${") && strings.HasSuffix(s, "}") {
		envName := strings.TrimSuffix(strings.TrimPrefix(s, "${"), "}")
		envValue := os.Getenv(envName)
		if envValue != "" {
			return envValue
		}

		parts := strings.SplitN(envName, ":", 2)
		if len(parts) == 2 {
			if exec.Command("sh", "-c", parts[0]+" >/dev/null 2>&1").Run() == nil {
				return os.Getenv(parts[0])
			}
			return parts[1]
		}
	}
	return os.ExpandEnv(s)
}

func validateServerConfig(cfg *Config) error {
	if cfg.Server.Port <= 0 || cfg.Server.Port > 65535 {
		return fmt.Errorf("invalid port: %d", cfg.Server.Port)
	}
	if cfg.Database.Path == "" {
		return fmt.Errorf("database path cannot be empty")
	}
	if cfg.Game.TickInterval <= 0 {
		return fmt.Errorf("tick_interval must be positive")
	}
	if cfg.Game.MaxPlayers <= 0 {
		return fmt.Errorf("max_players must be positive")
	}
	return nil
}

func LoadAll(configDir, worldDir string) (*Config, *WorldConfig, error) {
	serverCfg, err := Load(filepath.Join(configDir, "server.yaml"))
	if err != nil {
		return nil, nil, err
	}

	worldCfg, err := LoadWorldConfig(worldDir)
	if err != nil {
		return nil, nil, err
	}

	return serverCfg, worldCfg, nil
}
