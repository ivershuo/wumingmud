#!/bin/bash

# 无名江湖后端 - 代码检查脚本

set -e

echo "Running code checks..."

# 格式化代码
echo "Formatting code..."
go fmt ./...

# 静态检查
echo "Running go vet..."
go vet ./...

echo "Checks completed!"
