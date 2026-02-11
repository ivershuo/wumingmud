.PHONY: all build run dev test clean deps fmt vet lint migrate backup help

# 变量定义
BINARY_NAME=server
BUILD_DIR=bin
CMD_DIR=cmd
MAIN_FILE=$(CMD_DIR)/main.go
SOURCE_DIR=$(CMD_DIR)/main.go
GO_FILES=$(shell find . -name '*.go' -type f)
VERSION=$(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS=-ldflags "-X main.Version=$(VERSION)"

# 默认目标
all: deps build

# 安装依赖
deps:
	@echo "Installing dependencies..."
	go mod download
	go mod tidy

# 构建
build:
	@echo "Building $(BINARY_NAME)..."
	@mkdir -p $(BUILD_DIR)
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_FILE)
	@echo "Build complete: $(BUILD_DIR)/$(BINARY_NAME)"

# 运行
run: build
	@echo "Running $(BINARY_NAME)..."
	./$(BUILD_DIR)/$(BINARY_NAME)

# 开发模式（自动重启）
dev:
	@echo "Running in development mode..."
	air

# 测试
test:
	@echo "Running tests..."
	go test -v -race -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

# 清理
clean:
	@echo "Cleaning..."
	rm -rf $(BUILD_DIR)
	rm -f coverage.out coverage.html
	@echo "Clean complete"

# 格式化代码
fmt:
	@echo "Formatting code..."
	go fmt ./...
	@echo "Format complete"

# 静态检查
vet:
	@echo "Running go vet..."
	go vet ./...
	@echo "Vet complete"

# 代码检查
lint:
	@echo "Running linter..."
	golangci-lint run
	@echo "Lint complete"

# 数据库迁移
migrate:
	@echo "Running database migrations..."
	go run cmd/migrate/main.go

# 备份数据库
backup:
	@echo "Backing up database..."
	@mkdir -p backups
	sqlite3 data/game.db ".backup backups/game_$(shell date +%Y%m%d_%H%M%S).db"
	@echo "Backup complete"

# 创建环境配置
env:
	@echo "Creating .env file..."
	@if [ ! -f .env ]; then \
		echo "SERVER_PORT=8080" > .env; \
		echo "DATABASE_PATH=data/game.db" >> .env; \
		echo "LLM_API_KEY=" >> .env; \
		echo "LLM_MODEL=gpt-3.5-turbo" >> .env; \
		echo ".env file created"; \
	else \
		echo ".env file already exists"; \
	fi

# Docker 构建
docker-build:
	@echo "Building Docker image..."
	docker build -t wumingmud-server:$(VERSION) .
	@echo "Docker image built: wumingmud-server:$(VERSION)"

# Docker 运行
docker-run:
	@echo "Running Docker container..."
	docker run -p 8080:8080 -v $(PWD)/data:/app/data wumingmud-server:$(VERSION)

# 安装开发工具
install-tools:
	@echo "Installing development tools..."
	go install github.com/cosmtrek/air@latest
	go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
	@echo "Tools installed"

# 帮助信息
help:
	@echo "Available targets:"
	@echo "  all        - Build the project (default)"
	@echo "  build      - Build the binary"
	@echo "  run        - Build and run the binary"
	@echo "  dev        - Run in development mode with hot reload"
	@echo "  test       - Run tests and generate coverage report"
	@echo "  clean      - Clean build artifacts"
	@echo "  deps       - Install and tidy dependencies"
	@echo "  fmt        - Format code"
	@echo "  vet        - Run go vet"
	@echo "  lint       - Run linter"
	@echo "  migrate    - Run database migrations"
	@echo "  backup     - Backup the database"
	@echo "  env        - Create .env file"
	@echo "  docker-build - Build Docker image"
	@echo "  docker-run  - Run Docker container"
	@echo "  install-tools - Install development tools"
	@echo "  help       - Show this help message"
