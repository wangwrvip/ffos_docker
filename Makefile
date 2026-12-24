APP_ID := com.ffos.docker

.PHONY: build test web-install web-build web-test pack clean

# 构建 Go 后端到 bin/server（静态编译，关闭 CGO）。
build:
	mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -o bin/server ./server

# 运行后端 Go 单元测试。
test:
	CGO_ENABLED=0 go test ./...

# 安装前端依赖（按 package-lock.json 精确安装）。
web-install:
	cd frontend && npm ci

# 构建前端生产资源到 ../ui（被 Go 后端静态托管）。
web-build:
	cd frontend && npm run build

# 前端检查：类型检查（vue-tsc --noEmit）、应用内确认弹窗、容器运行表单与容器页快捷操作逻辑测试。
web-test:
	cd frontend && npm run type-check
	cd frontend && node scripts/confirm-test.mjs
	cd frontend && node scripts/container-form-test.mjs
	cd frontend && node scripts/container-actions-test.mjs

# 打包应用：先构建前端与后端，再生成 dist/<APP_ID>.opkg。
pack: web-build build
	mkdir -p dist
	./scripts/pack-app.sh . dist/$(APP_ID).opkg

# 清理构建产物与本机依赖目录。
clean:
	rm -rf bin dist ui frontend/node_modules
