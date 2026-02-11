#!/bin/bash

# 无名江湖后端 - 测试脚本

set -e

echo "Running tests..."

# 运行测试并生成覆盖率报告
echo "Running unit tests..."
go test -v -race -coverprofile=coverage.out ./...

# 生成HTML覆盖率报告
if [ -f coverage.out ]; then
    echo "Generating coverage report..."
    go tool cover -html=coverage.out -o coverage.html
    echo "Coverage report: coverage.html"
fi

echo "Tests completed!"
