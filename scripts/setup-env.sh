#!/bin/bash

# 无名江湖后端 - 环境配置脚本

set -e

ENV_FILE=".env"

echo "Creating ${ENV_FILE}..."

# 检查.env是否已存在
if [ -f "${ENV_FILE}" ]; then
    echo "Warning: ${ENV_FILE} already exists."
    read -p "Overwrite? (y/N) " -n 1 -r
    echo
    if [[ ! $REPLY =~ ^[Yy]$ ]]; then
        echo "Cancelled."
        exit 0
    fi
fi

# 创建.env文件
cat > ${ENV_FILE} << 'EOF'
# 服务器配置
SERVER_PORT=8080
SERVER_HOST=0.0.0.0

# 数据库配置
DATABASE_PATH=data/game.db

# LLM配置
LLM_ENABLED=true
LLM_API_KEY=
LLM_MODEL=gpt-3.5-turbo
LLM_BASE_URL=https://api.openai.com/v1
LLM_TIMEOUT=5
LLM_MAX_TOKENS=150
LLM_TEMPERATURE=0.7

# 日志配置
LOG_LEVEL=info
LOG_FORMAT=json
LOG_OUTPUT=logs/server.log

# 游戏配置
GAME_TICK_INTERVAL=60
GAME_BACKUP_INTERVAL=3600
GAME_MAX_PLAYERS=100
GAME_SESSION_TIMEOUT=604800
EOF

echo "Created ${ENV_FILE}"
echo ""
echo "Please edit ${ENV_FILE} and set your LLM_API_KEY if you want to use LLM features."
echo ""
echo "Example:"
echo "  vim ${ENV_FILE}"
