#!/bin/bash

# 无名江湖后端 - 依赖安装脚本

set -e

echo "Installing Go dependencies..."

# 下载依赖
go mod download

# 整理依赖
go mod tidy

echo "Dependencies installed!"
