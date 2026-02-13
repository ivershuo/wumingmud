#!/bin/bash

# 无名江湖后端 - 世界配置批量生成脚本

set -e

BUILD_DIR="bin"
BINARY_NAME="worldgen"
WORLD_DIR="${WORLD_DIR:-./world}"

echo "Generating world config draft with LLM..."

if [ ! -f "${BUILD_DIR}/${BINARY_NAME}" ]; then
    echo "Binary not found. Building first..."
    ./build.sh
fi

"./${BUILD_DIR}/${BINARY_NAME}" --world-dir "${WORLD_DIR}" "$@"
