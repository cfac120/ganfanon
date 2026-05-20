.PHONY: help proto lint test build clean

help: ##显示帮助
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

proto: ## 生成 Proto 代码
	buf generate proto/

lint: ## 运行 lint
	golangci-lint run ./...

test: ## 运行所有测试
	go test ./... -count=1 -short

build: ## 构建所有服务
	@for svc in services/*/; do \
		echo "Building $$svc..."; \
		(cd $$svc && go build ./cmd/) || exit 1; \
	done

clean: ## 清理构建产物
	@find services -name '*.exe' -delete
	@find services -name '*.test' -delete