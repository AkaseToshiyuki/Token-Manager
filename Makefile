SHELL := /bin/bash
.SHELLFLAGS := -e -o pipefail -c

.DEFAULT_GOAL := help

GO ?= go
GOFMT ?= gofmt
NPM ?= npm

WEB_DIR := web
BIN_DIR := bin
BINARY := $(BIN_DIR)/tokenmanager
GO_PACKAGES := ./cmd/... ./internal/... ./migrations

# Scoped serialization: deps must finish before consumers under make -j ci.
.NOTPARALLEL: ci

.PHONY: help searxng deps dev fmt fmt-check lint test test-go test-web test-install test-race \
	go-check web-install web-check web-build web-embed build check ci clean

help: ## 显示可用命令
	@awk 'BEGIN {FS = ":.*## "; printf "TokenManager 开发命令:\n\n"} /^[a-zA-Z0-9_-]+:.*## / {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

deps: web-install ## 下载 Go 模块并安装前端锁定依赖
	$(GO) mod download

dev: ## 同时启动 Go 服务和 Vite 开发服务器
	./scripts/dev.sh

fmt: ## 格式化 Go 和前端源码
	$(GO) fmt $(GO_PACKAGES)
	$(NPM) --prefix $(WEB_DIR) run format

fmt-check: ## 检查 Go 和前端格式，不修改文件
	@unformatted="$$(find . -type f -name '*.go' ! -path './.git/*' ! -path './vendor/*' ! -path './web/node_modules/*' -exec $(GOFMT) -l {} +)"; \
	if [[ -n "$$unformatted" ]]; then \
		echo "以下 Go 文件尚未格式化:" >&2; \
		echo "$$unformatted" >&2; \
		exit 1; \
	fi
	$(NPM) --prefix $(WEB_DIR) run format:check

lint: ## 运行 Go vet 和前端 lint
	$(GO) vet $(GO_PACKAGES)
	$(NPM) --prefix $(WEB_DIR) run lint

test: test-go test-web ## 运行后端和前端单元测试

test-go: ## 运行 Go 单元测试
	umask 077; $(GO) test $(GO_PACKAGES)

test-web: ## 运行前端单元测试
	$(NPM) --prefix $(WEB_DIR) test

.PHONY: test-harness-bridges
test-harness-bridges: ## 用 Node 22+ 测试客户端启动器和 Gemini 协议桥（仅回环）
	node --test scripts/queue_watch.test.mjs scripts/opencode_glm_profile.test.mjs scripts/zcode_glm_profile.test.mjs scripts/codex_local.test.mjs scripts/gemini_wire.test.mjs scripts/gemini_bridge.test.mjs

test-install: ## 运行安装与服务脚本回归测试
	./scripts/install_test.sh
	./scripts/dev_test.sh

test-race: ## 使用 Go race detector 运行测试
	umask 077; $(GO) test -race $(GO_PACKAGES)

go-check: ## 运行全部 Go 质量门禁
	@unformatted="$$(find . -type f -name '*.go' ! -path './.git/*' ! -path './vendor/*' ! -path './web/node_modules/*' -exec $(GOFMT) -l {} +)"; \
	if [[ -n "$$unformatted" ]]; then \
		echo "以下 Go 文件尚未格式化:" >&2; \
		echo "$$unformatted" >&2; \
		exit 1; \
	fi
	$(GO) mod tidy -diff
	$(GO) mod verify
	$(GO) vet $(GO_PACKAGES)
	umask 077; $(GO) test $(GO_PACKAGES)

web-install: ## 按 package-lock.json 安装前端依赖
	$(NPM) --prefix $(WEB_DIR) ci

web-check: ## 运行全部前端质量门禁
	$(NPM) --prefix $(WEB_DIR) run check
	$(NPM) --prefix $(WEB_DIR) test
	$(NPM) --prefix $(WEB_DIR) run test:server

web-build: ## 构建 Web 管理面板
	$(NPM) --prefix $(WEB_DIR) run build

web-embed: web-build ## 准备供 Go embed 使用的管理面板资源
	rm -rf -- internal/webui/dist
	mkdir -p internal/webui/dist
	cp -R -- $(WEB_DIR)/dist/. internal/webui/dist/

searxng: ## 生成 Claude 联网搜索离线依赖
	./scripts/prepare-searxng.sh

build: web-embed ## 构建包含管理面板资源的 TokenManager 二进制
	mkdir -p $(BIN_DIR)
	$(GO) build -tags webui -trimpath -o $(BINARY) ./cmd/tokenmanager

check: go-check web-check test-install ## 运行本地提交前检查

ci: deps check test-race build ## 运行与 CI 相同的完整门禁

clean: ## 删除本项目生成的构建产物
	rm -f -- $(BINARY)
	rm -rf -- $(WEB_DIR)/dist
	rm -rf -- internal/webui/dist
