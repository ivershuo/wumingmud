#!/bin/bash

# 无名江湖后端 - 运行脚本

set -e

BINARY_NAME="wumingmud"
BUILD_DIR="bin"

echo "Starting ${BINARY_NAME}..."

# 检查二进制文件是否存在
if [ ! -f "${BUILD_DIR}/${BINARY_NAME}" ]; then
    echo "Binary not found. Building first..."
    ./build.sh
fi

# 运行
echo "Running ${BUILD_DIR}/${BINARY_NAME}..."
./${BUILD_DIR}/${BINARY_NAME}
