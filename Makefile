BINARY          := code-bench-portal
FRONTEND_DIR    := frontend
DIST_DIR        := $(FRONTEND_DIR)/dist
NODE_MODULES    := $(FRONTEND_DIR)/node_modules

include ../code-common/build-utils/version.mk

COMMON_DIR      := ../code-common/frontend/src
COMMON_SRCS     := $(shell find $(COMMON_DIR) -type f 2>/dev/null)

# 自动收集前端与后端源码依赖
FRONTEND_SRCS   := $(shell find $(FRONTEND_DIR) -type f -not -path "*/node_modules/*" -not -path "*/dist/*" 2>/dev/null) $(COMMON_SRCS)
BACKEND_SRCS    := $(shell find . -type f \( -name "*.go" -o -name "go.mod" -o -name "go.sum" \) -not -path "*/$(FRONTEND_DIR)/*" -not -path "*/.git/*")

.PHONY: all build install frontend backend dev clean lint preview run test

# 默认运行目标
all: build

# 完整打包构建
build: $(BINARY)

# 依赖安装 (node_modules)
install: $(NODE_MODULES)

$(NODE_MODULES): $(FRONTEND_DIR)/package.json
	@echo "Installing Portal dependencies..."
	cd $(FRONTEND_DIR) && ( [ -d node_modules ] || npm install --no-package-lock )
	@touch $(NODE_MODULES)

# 编译构建前端静态资产 (dist/)
frontend: $(DIST_DIR)

$(DIST_DIR): $(NODE_MODULES) $(FRONTEND_SRCS)
	@echo "Building code-bench Portal..."
	cd $(FRONTEND_DIR) && npm run build
	@touch $(DIST_DIR)

# 编译后端可执行文件
backend: $(BINARY)

$(BINARY): $(BACKEND_SRCS) $(DIST_DIR)
	@echo "Building code-bench Go backend..."
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BINARY)

# 启动本地开发调试服务器
dev: $(NODE_MODULES)
	@echo "Starting dev server..."
	cd $(FRONTEND_DIR) && npm run dev

# 执行代码风格与语法检查
lint: $(NODE_MODULES)
	@echo "Running linter..."
	cd $(FRONTEND_DIR) && ( [ -f node_modules/.bin/eslint ] && ./node_modules/.bin/eslint . || [ -f node_modules/.bin/tsc ] && ./node_modules/.bin/tsc --noEmit || true )
	node ../code-common/scripts/check-overlay-guard.mjs $(FRONTEND_DIR)/src

# 启动本地生产预览
preview: $(DIST_DIR)
	@echo "Starting production preview..."
	cd $(FRONTEND_DIR) && npm run preview

# 运行单元测试
test:
	@echo "Running Go tests for $(BINARY)..."
	go test ./...
	@echo "Running Python script tests for $(BINARY)..."
	python3 -m unittest discover -s scripts -p "test_*.py"

# 快捷启动命令
run: build
	@echo "Starting $(BINARY)..."
	./$(BINARY)

# 清理构建产物
clean:
	@echo "Cleaning build artifacts..."
	rm -rf $(DIST_DIR) $(BINARY)
