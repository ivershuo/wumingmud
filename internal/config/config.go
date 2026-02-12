package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	applyEnvOverrides(cfg)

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
		content := strings.TrimSuffix(strings.TrimPrefix(s, "${"), "}")
		parts := strings.SplitN(content, ":", 2)
		if len(parts) == 2 {
			if v := os.Getenv(parts[0]); v != "" {
				return v
			}
			return parts[1]
		}
		if v := os.Getenv(content); v != "" {
			return v
		}
	}
	return os.ExpandEnv(s)
}

func applyEnvOverrides(cfg *Config) {
	applyIntEnv("SERVER_PORT", &cfg.Server.Port)
	applyStringEnv("SERVER_HOST", &cfg.Server.Host)

	applyStringEnv("DATABASE_PATH", &cfg.Database.Path)

	applyBoolEnv("LLM_ENABLED", &cfg.LLM.Enabled)
	applyStringEnv("LLM_PROVIDER", &cfg.LLM.Provider)
	applyStringEnv("LLM_API_KEY", &cfg.LLM.APIKey)
	applyStringEnv("LLM_BASE_URL", &cfg.LLM.BaseURL)
	applyStringEnv("LLM_MODEL", &cfg.LLM.Model)
	applyIntEnv("LLM_TIMEOUT", &cfg.LLM.Timeout)
	applyIntEnv("LLM_MAX_TOKENS", &cfg.LLM.MaxTokens)
	applyFloatEnv("LLM_TEMPERATURE", &cfg.LLM.Temperature)

	applyStringEnv("LOG_LEVEL", &cfg.Log.Level)
	applyStringEnv("LOG_FORMAT", &cfg.Log.Format)
	applyStringEnv("LOG_OUTPUT", &cfg.Log.Output)

	applyIntEnv("GAME_TICK_INTERVAL", &cfg.Game.TickInterval)
	applyIntEnv("GAME_BACKUP_INTERVAL", &cfg.Game.BackupInterval)
	applyIntEnv("GAME_MAX_PLAYERS", &cfg.Game.MaxPlayers)
	applyIntEnv("GAME_SESSION_TIMEOUT", &cfg.Game.SessionTimeout)
}

func applyStringEnv(key string, dest *string) {
	if v := os.Getenv(key); v != "" {
		*dest = v
	}
}

func applyIntEnv(key string, dest *int) {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			*dest = n
		}
	}
}

func applyBoolEnv(key string, dest *bool) {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			*dest = b
		}
	}
}

func applyFloatEnv(key string, dest *float64) {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			*dest = f
		}
	}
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

func LoadDotEnvIfExists(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])
		if key == "" {
			continue
		}

		value = strings.Trim(value, "\"'")
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}

	return scanner.Err()
}
