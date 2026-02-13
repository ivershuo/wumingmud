#!/bin/bash

# 无名江湖后端 - 世界配置检查脚本

set -e

BUILD_DIR="bin"
BINARY_NAME="worldcheck"
WORLD_DIR="${WORLD_DIR:-./world}"

echo "Running world config checks..."

if [ ! -f "${BUILD_DIR}/${BINARY_NAME}" ]; then
    echo "Binary not found. Building first..."
    ./build.sh
fi

"./${BUILD_DIR}/${BINARY_NAME}" --world-dir "${WORLD_DIR}" "$@"
