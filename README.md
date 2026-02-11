# 无名江湖服务端（`wumingmud`）

无名江湖服务端是一个基于 Go 的 MUD 游戏后端，提供 WebSocket 会话、核心玩法逻辑、持久化与可选 LLM 能力。

## 技术栈
- Go 1.21+
- SQLite 3 + GORM
- WebSocket
- OpenAI 兼容 LLM 接口（可选）

## 目录结构

```text
.
├── cmd/                 # 程序入口
├── internal/            # 核心实现（engine/transport/storage/...）
├── config/              # 服务配置
├── world/               # 世界定义与规则配置
├── scripts/             # 开发/构建脚本
├── data/                # SQLite 数据文件
├── bin/                 # 构建产物
├── Makefile
├── go.mod
└── .env.example
```

## 环境要求

- Go 1.21+
- SQLite 3（用于备份脚本）

## 快速开始

```bash
cp .env.example .env
go mod tidy
go run cmd/main.go
```

或使用脚本：

```bash
./scripts/setup-env.sh
./scripts/deps.sh
./scripts/run.sh
```

## 环境变量

请参考 `.env.example`，常用项如下：

| 变量名 | 默认值 | 说明 |
|---|---|---|
| `SERVER_PORT` | `8080` | 服务监听端口 |
| `SERVER_HOST` | `0.0.0.0` | 服务监听地址 |
| `DATABASE_PATH` | `data/game.db` | SQLite 文件路径 |
| `LLM_ENABLED` | `true` | 是否开启 LLM 能力 |
| `LLM_API_KEY` | 空 | LLM API Key |
| `LLM_BASE_URL` | `https://api.openai.com/v1` | LLM 基地址 |
| `LLM_MODEL` | `gpt-5.2` | LLM 模型名称 |
| `LOG_OUTPUT` | `logs/server.log` | 日志输出文件 |

## 常用命令

```bash
./scripts/run.sh      # 运行服务
./scripts/dev.sh      # 开发模式
./scripts/build.sh    # 构建二进制（bin/wumingmud）
./scripts/test.sh     # 测试
./scripts/lint.sh     # 格式化 + 静态检查
./scripts/migrate.sh  # 数据迁移
./scripts/backup.sh   # 备份数据库
```

## 配置说明

- 服务配置：`config/server.yaml`
- 世界配置：`world/config/game.yaml`
- `.env` 中的变量会覆盖配置文件中的占位项