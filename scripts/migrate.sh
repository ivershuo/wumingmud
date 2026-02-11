#!/bin/bash

# 无名江湖后端 - 数据库迁移脚本

set -e

echo "Running database migrations..."

go run cmd/migrate/main.go

echo "Migration completed!"
