package main

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// App 是应用后端核心对象，持有 Docker 客户端、数据目录、前端静态目录与路由表。
// 后续任务（容器、日志、exec、Compose 等）会在此基础上扩展字段与路由。
type App struct {
	// docker 是 Docker Engine API 抽象，测试时可注入假实现。
	docker DockerAPI
	// execs 是 exec 终端 API 抽象；默认由 docker 实现（DockerClient），
	// 测试可通过 WithExecAPI 注入假实现。
	execs ExecAPI
	// execRegistry 是带 TTL 的 exec 会话内存表，用于校验附加会话的归属与有效期。
	execRegistry *ExecRegistry
	// compose 是 Compose CLI 执行器抽象；生产默认 NewComposeCLI，
	// 测试可通过 WithComposeRunner 注入假实现。
	compose ComposeRunner
	// registry 是 Docker Hub 公共镜像仓库查询抽象；生产默认连接 Docker Hub v2 API，
	// 测试可通过 WithRegistryAPI 注入假实现。
	registry RegistryAPI
	// dataDir 是应用数据目录（FFOS_APP_DATA_DIR）。
	dataDir string
	// uiDir 是前端构建产物目录（通常为相对路径 "ui"）。
	uiDir string
	// mux 是 API 与静态资源的路由表。
	mux *http.ServeMux
}

// AppOption 用于在构造 App 时注入可替换依赖（测试或后续任务扩展使用）。
type AppOption func(*App)

// NewApp 构造应用对象并注册路由。
// 参数 docker 提供 Docker API 访问；dataDir 为可写数据目录；uiDir 为前端静态目录；
// opts 为可选扩展选项。
func NewApp(docker DockerAPI, dataDir, uiDir string, opts ...AppOption) *App {
	app := &App{
		docker:       docker,
		execRegistry: newExecRegistry(time.Hour, time.Now),
		compose:      NewComposeCLI(),
		registry:     NewHubRegistryClient("", nil),
		dataDir:      dataDir,
		uiDir:        filepath.Clean(uiDir),
		mux:          http.NewServeMux(),
	}
	// 生产环境 DockerClient 同时实现 ExecAPI，默认直接复用；
	// 假 DockerAPI 未实现 ExecAPI 时保持 nil，由 HTTP 处理函数返回 EXEC_UNAVAILABLE。
	if execAPI, ok := docker.(ExecAPI); ok {
		app.execs = execAPI
	}
	for _, opt := range opts {
		if opt != nil {
			opt(app)
		}
	}
	app.registerRoutes()
	return app
}

// registerRoutes 注册本任务的基础路由；后续任务在此追加接口。
func (a *App) registerRoutes() {
	// 管理员系统信息接口。
	a.mux.HandleFunc("GET /api/system/info", requireAdmin(a.handleSystemInfo))
	// 容器管理 REST 接口（全部要求管理员身份）。
	a.mux.HandleFunc("GET /api/containers", requireAdmin(a.handleListContainers))
	a.mux.HandleFunc("POST /api/containers", requireAdmin(a.handleCreateContainer))
	a.mux.HandleFunc("GET /api/containers/{id}", requireAdmin(a.handleInspectContainer))
	// start/stop/restart 共用动作路由，非法动作由处理函数返回 404。
	a.mux.HandleFunc("POST /api/containers/{id}/{action}", requireAdmin(a.handleContainerAction))
	a.mux.HandleFunc("DELETE /api/containers/{id}", requireAdmin(a.handleRemoveContainer))
	a.mux.HandleFunc("GET /api/containers/{id}/stats", requireAdmin(a.handleContainerStats))
	// 容器日志流 WebSocket 与管理终端（exec）接口，全部要求管理员身份。
	a.mux.HandleFunc("GET /api/containers/{id}/logs", requireAdmin(a.handleContainerLogsWS))
	a.mux.HandleFunc("POST /api/containers/{id}/exec", requireAdmin(a.handleExecCreate))
	a.mux.HandleFunc("GET /api/exec/{execId}", requireAdmin(a.handleExecWS))
	// 镜像列表、拉取（WebSocket）、删除与清理接口，全部要求管理员身份。
	a.mux.HandleFunc("GET /api/images", requireAdmin(a.handleListImages))
	a.mux.HandleFunc("GET /api/images/inspect", requireAdmin(a.handleInspectImage))
	a.mux.HandleFunc("GET /api/images/pull", requireAdmin(a.handleImagePullWS))
	a.mux.HandleFunc("POST /api/images/remove", requireAdmin(a.handleRemoveImage))
	a.mux.HandleFunc("POST /api/images/prune", requireAdmin(a.handlePruneImages))
	// 镜像仓库（Docker Hub 公共仓库）搜索与标签查看接口，全部要求管理员身份。
	a.mux.HandleFunc("GET /api/registry/search", requireAdmin(a.handleRegistrySearch))
	a.mux.HandleFunc("GET /api/registry/tags", requireAdmin(a.handleRegistryTags))
	a.mux.HandleFunc("GET /api/registry/logo", requireAdmin(a.handleRegistryLogo))
	// 网络列表、创建与删除接口，全部要求管理员身份。
	a.mux.HandleFunc("GET /api/networks", requireAdmin(a.handleListNetworks))
	a.mux.HandleFunc("POST /api/networks", requireAdmin(a.handleCreateNetwork))
	a.mux.HandleFunc("DELETE /api/networks/{id}", requireAdmin(a.handleDeleteNetwork))
	// Compose 项目管理接口（列表、保存、动作、日志流、删除），全部要求管理员身份。
	a.mux.HandleFunc("GET /api/compose", requireAdmin(a.handleListComposeProjects))
	a.mux.HandleFunc("POST /api/compose", requireAdmin(a.handleSaveComposeProject))
	// 动作与日志路径均由 handler 校验名称与 action 白名单。
	a.mux.HandleFunc("POST /api/compose/{name}/{action}", requireAdmin(a.handleComposeAction))
	a.mux.HandleFunc("GET /api/compose/{name}/logs", requireAdmin(a.handleComposeLogsWS))
	a.mux.HandleFunc("DELETE /api/compose/{name}", requireAdmin(a.handleDeleteComposeProject))
	// /api 下未匹配的路径统一返回 JSON 404，不能回退到 SPA HTML。
	a.mux.HandleFunc("/api/", a.handleAPINotFound)
	a.mux.HandleFunc("/api", a.handleAPINotFound)
	// 其余路径提供前端静态资源与 SPA 回退。
	a.mux.HandleFunc("/", a.handleStatic)
}

// handleAPINotFound 返回 API 404 的 JSON 错误信封。
func (a *App) handleAPINotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "NOT_FOUND", "not found")
}

// Handler 返回对外提供的 http.Handler。
// 在外层先拦截含 ".." 的路径，避免 ServeMux 路径清理重定向掩盖穿越尝试。
func (a *App) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasTraversalSegment(r.URL.Path) || hasTraversalSegment(r.URL.RawPath) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "not found")
			return
		}
		a.mux.ServeHTTP(w, r)
	})
}

// hasTraversalSegment 判断路径中是否含有 ".." 段（同时拒绝 NUL 字节）。
func hasTraversalSegment(p string) bool {
	if p == "" {
		return false
	}
	if strings.ContainsRune(p, 0) {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// handleStatic 托管 uiDir 下的前端静态资源：
//   - 命中真实文件则返回该文件；
//   - 未命中（且非 /api/）时回退到 ui/index.html，支持 SPA 路由；
//   - ui/index.html 也不存在时返回 404 JSON。
func (a *App) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}

	// 先尝试请求路径对应的真实文件。
	if target, ok := a.resolveStaticPath(r.URL.Path); ok && serveStaticFile(w, r, target) {
		return
	}

	// SPA 回退：统一返回 ui/index.html。
	if index, ok := a.resolveStaticPath("/index.html"); ok && serveStaticFile(w, r, index) {
		return
	}
	writeError(w, http.StatusNotFound, "NOT_FOUND", "not found")
}

// resolveStaticPath 把 URL 路径安全地映射到 uiDir 内的本地文件路径。
// 返回的 ok=false 表示路径非法（含 NUL 或试图逃出 uiDir）。
func (a *App) resolveStaticPath(urlPath string) (string, bool) {
	if strings.ContainsRune(urlPath, 0) {
		return "", false
	}
	// 使用 path.Clean 针对 URL 斜杠归一化；根路径映射到 index.html。
	cleaned := path.Clean("/" + urlPath)
	if cleaned == "/" {
		cleaned = "/index.html"
	}
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == "" || rel == "." {
		return "", false
	}
	full := filepath.Join(a.uiDir, filepath.FromSlash(rel))

	// 二次校验：最终路径必须仍位于 uiDir 内。
	inside, err := filepath.Rel(a.uiDir, full)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

// serveStaticFile 打开并输出一个普通文件（不输出目录列表）。
// 文件不存在、是目录或读取失败时返回 false，由调用方决定回退或 404。
func serveStaticFile(w http.ResponseWriter, r *http.Request, fullPath string) bool {
	file, err := os.Open(fullPath)
	if err != nil {
		return false
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	// 使用 ServeContent 以正确处理 Content-Type、Range 与 HEAD。
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
	return true
}
