#!/bin/bash

# 无名江湖后端 - 环境配置脚本

set -e

ENV_FILE=".env"
EXAMPLE_FILE=".env.example"

if [ ! -f "${EXAMPLE_FILE}" ]; then
    echo "Error: ${EXAMPLE_FILE} not found."
    exit 1
fi

echo "Creating ${ENV_FILE} from ${EXAMPLE_FILE}..."

# 检查.env是否已存在
if [ -f "${ENV_FILE}" ]; then
    echo "Warning: ${ENV_FILE} already exists."
    read -p "Overwrite? (y/N) " -n 1 -r
    echo
    if [[ ! $REPLY =~ ^[Yy]$ ]]; then
        echo "Cancelled."
        exit 0
    fi
fi

cp "${EXAMPLE_FILE}" "${ENV_FILE}"

echo "Created ${ENV_FILE}"
echo ""
echo "Please edit ${ENV_FILE} and set your real LLM_API_KEY if you want to use LLM features."
echo ""
echo "Example:"
echo "  vim ${ENV_FILE}"
