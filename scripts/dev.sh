#!/bin/bash

# 无名江湖后端 - 开发模式（热重载）

set -e

echo "Running in development mode..."

# 检查air是否安装
if ! command -v air &> /dev/null; then
    echo "Installing air..."
    go install github.com/air-verse/air@latest
fi

# 运行air
air
