#!/bin/bash

# 无名江湖后端 - 编译脚本

set -e

VERSION=$(git describe --tags --always --dirty 2>/dev/null || echo "dev")
BINARY_NAME="wumingmud"
BUILD_DIR="bin"
LDFLAGS="-ldflags \"-X main.Version=${VERSION}\""

echo "Building ${BINARY_NAME} v${VERSION}..."

# 创建构建目录
mkdir -p ${BUILD_DIR}

# 编译
echo "Compiling..."
go build ${LDFLAGS} -o ${BUILD_DIR}/${BINARY_NAME} ./cmd/main.go

# 检查编译结果
if [ $? -eq 0 ]; then
    echo "Build successful: ${BUILD_DIR}/${BINARY_NAME}"
    ls -lh ${BUILD_DIR}/${BINARY_NAME}
else
    echo "Build failed!"
    exit 1
fi
