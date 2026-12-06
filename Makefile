# StaffBot 命令接口。约定见 AGENTS.md §4：未实现的目标必须显式失败，不许假装成功。
SHELL := bash
COMPOSE := docker compose -f deploy/compose.yaml
SVC ?= runtime
PROFILE ?= core
SB_TAG ?= dev

.DEFAULT_GOAL := help
.PHONY: help infra up up-build prune-cache down clean dev build test test-integration api-check lint vet-integration check secrets-scan gen migrate e2e bench web web-build release deploy build-sandbox seed-skills

help: ## 列出所有目标
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

infra: ## 只起中间件 pg/redis（开发快循环）
	$(COMPOSE) up -d --wait postgres redis

up: ## 起全栈，镜像已存在就不重建（改代码后才用 make up-build）
	$(COMPOSE) --profile $(PROFILE) up -d --wait

up-build: ## 起全栈并强制重建镜像（改了 Go/Python 代码时用；构建后缓存自动限到 10GB）
	$(COMPOSE) --profile $(PROFILE) up -d --build --wait
	@docker builder prune -f --keep-storage 10GB >/dev/null && echo "up-build: build cache capped at 10GB"

prune-cache: ## 构建缓存限到 10GB（超出即回收；不加 --keep-storage 等于清空）
	docker builder prune -f --keep-storage 10GB

down: ## 停止并移除容器（保留卷）
	$(COMPOSE) --profile $(PROFILE) down

clean: ## 停止并删除卷（含 E2E 遗留的 sb-cap-* 沙箱容器/命名卷）
	$(COMPOSE) --profile $(PROFILE) down -v
	-@ids=$$(docker ps -aq --filter name=sb-cap-); [ -z "$$ids" ] || docker rm -f $$ids >/dev/null
	-@vols=$$(docker volume ls -q --filter name=sb-cap-); [ -z "$$vols" ] || docker volume rm -f $$vols >/dev/null
	@echo "clean: sandbox containers/volumes removed (prefix sb-cap-)"

dev: ## 本地单服务热跑：make dev SVC=runtime
	go run ./services/$(SVC)/cmd

build: ## 编译全部 main 到 bin/
	go build -o bin/ ./services/*/cmd

test: ## Go 单元测试（离线，不依赖容器）
	go test ./...

PG_HOST_PORT ?= 15432
SB_REDIS_PORT ?= 6379
DSN = postgres://$(SVC):$(SVC)@127.0.0.1:$(PG_HOST_PORT)/staffbot?sslmode=disable

test-integration: ## 集成测试（真 PG + 真 Redis；服务须已 make infra）
	SB_TEST_REDIS_ADDR=127.0.0.1:$(SB_REDIS_PORT) go test -count=1 -tags=integration ./services/... ./kit/... ./contracts/...

vet-integration: ## 集成测试代码也要能编译（-tags=integration；不跑，只 build）
	go vet -tags=integration ./...

lint: ## gofmt + go vet（静态检查）
	@test -z "$$(gofmt -l contracts kit services e2e)" || { gofmt -l contracts kit services e2e; exit 1; }
	go vet ./...

check: lint vet-integration test web-check web-test secrets-scan ## 提交前门禁（含集成代码编译）

secrets-scan: ## 公开仓库卫生：扫 tracked 文件里的真实凭据特征（命中即失败）
	@git grep -nIE '(sk-[A-Za-z0-9]{20,}|AKIA[0-9A-Z]{16}|-----BEGIN [A-Z ]*PRIVATE KEY|ghp_[A-Za-z0-9]{30,}|xox[baprs]-[A-Za-z0-9-]{10,})' -- . ':!*_test.go' ':!*/testdata/*' ':!*.lock' \
		&& { echo "secrets-scan: 命中疑似凭据，见上；确为夹具则改名避开前缀或加注释说明"; exit 1; } \
		|| echo "secrets-scan: clean (patterns: sk-/AKIA/PEM/ghp_/xox)"

gen: ## buf + openapi 生成（sqlc 暂缓：Phase 1 读写统一手写 pgx，见 .ai/progress.md）
	cd contracts/proto && buf generate
	npx --prefix web openapi-typescript api/openapi.json -o web/src/api/schema.d.ts

# SVC=cp|rt|im → 服务目录（迁移随服务走）
SVC_DIR := $(if $(filter cp,$(SVC)),control-plane,$(if $(filter rt,$(SVC)),runtime,$(if $(filter im,$(SVC)),im-gateway,$(if $(filter trg,$(SVC)),trigger-svc,$(if $(filter cap,$(SVC)),capability-hub,$(SVC))))))

migrate: ## make migrate SVC=cp|rt|im|trg|cap（每服务独立版本表）
	goose -dir services/$(SVC_DIR)/migrations -table $(SVC)_db_version postgres "$(DSN)" up

migrate-down: ## 回滚一个版本：make migrate-down SVC=cp
	goose -dir services/$(SVC_DIR)/migrations -table $(SVC)_db_version postgres "$(DSN)" down

seed: ## 幂等 seed：默认租户 + 4 内置角色 + 测试成员 + 默认模型路由
	$(COMPOSE) exec -T postgres psql -U staffbot -d staffbot -v ON_ERROR_STOP=1 < deploy/infra/seed/seed.sql

clean-fixtures: ## 清理回归夹具（e2e-* Agent、a-/c-/v- 渠道、e2e-* MCP、孤儿记忆与审批单），不动正常数据
	$(COMPOSE) exec -T postgres psql -U staffbot -d staffbot -v ON_ERROR_STOP=1 < deploy/infra/seed/cleanup-fixtures.sql

check-no-fixtures: ## 断言库里没有回归夹具残留（e2e 末尾自动跑；漏清理会直接失败）
	$(COMPOSE) exec -T postgres psql -U staffbot -d staffbot -v ON_ERROR_STOP=1 < deploy/infra/seed/assert-no-fixtures.sql

seed-skills: ## 灌入示例 Skill（幂等；需先 make migrate SVC=cap）
	$(COMPOSE) exec -T postgres psql -U cap -d staffbot -v ON_ERROR_STOP=1 < deploy/infra/seed/skills.sql

build-sandbox: ## 构建沙箱基础镜像（capability-hub 用它创建会话容器）
	docker build -t staffbot/sandbox:dev -f deploy/sandbox/Dockerfile deploy/sandbox

e2e: build-sandbox ## 全栈 + Fake Multi-IM Provider 的端到端回归（通过后自动清理夹具）
	$(COMPOSE) --profile $(PROFILE) up -d --build --wait
	go run ./e2e
	@$(MAKE) --no-print-directory clean-fixtures
	@$(MAKE) --no-print-directory check-no-fixtures

ui-smoke: ## 浏览器版式冒烟（注册页下拉：数量/去重/不重叠/不溢出；需 PG + cp + Vite，用本机 Chrome，无额外依赖）
	node e2e/ui_dropdown_layout.mjs

bench: ## 全栈压测（真容器；结果写入 docs/designs/Phase5/*benchmark-report.md）
	go run ./e2e/bench

web: ## 控制台 dev server
	npm --prefix web run dev -- --port 5273 --strictPort

web-build: ## 控制台类型检查 + 构建
	npm --prefix web run build

web-test: ## 前端单测（vitest，纯函数优先，不拉 jsdom）
	npm --prefix web test

web-check: ## 前端门禁：路由规范纯函数回归（无需浏览器）+ 类型检查
	node --experimental-strip-types web/src/route-path.check.mjs
	npx --prefix web tsc --noEmit -p web

release: ## 单服务构建镜像（带 tag）：make release SVC=runtime SB_TAG=v1.2.3
	SB_TAG=$(SB_TAG) $(COMPOSE) build $(SVC)

deploy: ## 单服务发布/回滚（不动其它服务）：make deploy SVC=runtime SB_TAG=v1.2.3
	SB_TAG=$(SB_TAG) $(COMPOSE) up -d --no-deps --wait $(SVC)

api-check: ## 契约校验：buf lint/build + openapi 生成物与仓库一致
	cd contracts/proto && buf lint && buf build
	python -m json.tool api/openapi.json > /dev/null
	@mkdir -p scratch
	npx --prefix web openapi-typescript api/openapi.json -o scratch/_schema.check.d.ts
	@diff -q scratch/_schema.check.d.ts web/src/api/schema.d.ts || { echo "schema.d.ts 过期：请 make gen"; exit 1; }
	@rm -f scratch/_schema.check.d.ts
	@echo "api-check OK"
