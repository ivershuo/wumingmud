#!/bin/bash

# 无名江湖后端 - 数据库备份脚本

set -e

BACKUP_DIR="backups"
DB_FILE="data/game.db"

echo "Backing up database..."

# 创建备份目录
mkdir -p ${BACKUP_DIR}

# 备份数据库
TIMESTAMP=$(date +%Y%m%d_%H%M%S)
BACKUP_FILE="${BACKUP_DIR}/game_${TIMESTAMP}.db"

sqlite3 ${DB_FILE} ".backup ${BACKUP_FILE}"

if [ $? -eq 0 ]; then
    echo "Backup successful: ${BACKUP_FILE}"
    ls -lh ${BACKUP_FILE}
else
    echo "Backup failed!"
    exit 1
fi

# 删除7天前的备份
find ${BACKUP_DIR} -name "game_*.db" -mtime +7 -delete
echo "Old backups removed (older than 7 days)"
