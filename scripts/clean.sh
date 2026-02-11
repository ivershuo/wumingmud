#!/bin/bash

# 无名江湖后端 - 清理脚本

set -e

echo "Cleaning build artifacts..."

# 删除构建产物
rm -rf bin/

# 删除测试结果
rm -f coverage.out coverage.html

echo "Clean completed!"
