#!/bin/bash

# 无名江湖后端 - 编译脚本（输出到 ./bin）

set -e

BUILD_DIR="bin"
SERVER_BINARY="wumingmud"
WORLD_GEN_BINARY="worldgen"
WORLD_CHECK_BINARY="worldcheck"

echo "Building binaries into ${BUILD_DIR}/ ..."

# 创建构建目录
mkdir -p ${BUILD_DIR}

# 编译
echo "Compiling ${SERVER_BINARY}..."
go build -o "${BUILD_DIR}/${SERVER_BINARY}" ./cmd/main.go

echo "Compiling ${WORLD_GEN_BINARY}..."
go build -o "${BUILD_DIR}/${WORLD_GEN_BINARY}" ./cmd/worldgen

echo "Compiling ${WORLD_CHECK_BINARY}..."
go build -o "${BUILD_DIR}/${WORLD_CHECK_BINARY}" ./cmd/worldcheck

# 检查编译结果
if [ $? -eq 0 ]; then
    echo "Build successful:"
    ls -lh "${BUILD_DIR}/${SERVER_BINARY}" "${BUILD_DIR}/${WORLD_GEN_BINARY}" "${BUILD_DIR}/${WORLD_CHECK_BINARY}"
else
    echo "Build failed!"
    exit 1
fi
