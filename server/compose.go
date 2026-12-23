package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// composeFileName 是每个 managed 项目目录下固定的 Compose 文件名。
	composeFileName = "docker-compose.yml"
	// composeServiceLabel 是 Docker Compose 注入到容器上的服务名标签。
	composeServiceLabel = "com.docker.compose.service"
	// composeActionTimeout 是 up/down/stop/start/restart/build 与删除 down 的超时时间。
	composeActionTimeout = 120 * time.Second
)

// composeProjectNameRe 是 Compose 项目名白名单：首字符小写字母或数字，
// 其余允许小写字母、数字、下划线与连字符，总长 1–63 字节。
var composeProjectNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// ComposeContainer 是 Compose 项目下的单个容器摘要。
// JSON 字段名是前端契约，改动需同步前端与文档。
type ComposeContainer struct {
	// ID 是容器完整 id。
	ID string `json:"id"`
	// Name 是容器名（已去掉 Docker 返回的前导 "/"）。
	Name string `json:"name"`
	// State 是容器当前状态（running/exited/created 等）。
	State string `json:"state"`
	// Status 是人类可读状态文本。
	Status string `json:"status"`
	// Service 是容器所属的 Compose 服务名（com.docker.compose.service 标签）。
	Service string `json:"service"`
}

// ComposeProject 是 GET /api/compose 列表中的单个项目视图。
type ComposeProject struct {
	// Name 是 Compose 项目名。
	Name string `json:"name"`
	// Managed 表示 <dataDir>/compose/<name>/docker-compose.yml 是否存在；
	// 仅为 true 的项目允许执行动作/日志/删除。
	Managed bool `json:"managed"`
	// ComposeFile 是相对项目目录的 Compose 文件名；非 managed 项目为空串。
	ComposeFile string `json:"composeFile"`
	// Containers 是该项目下的容器列表，始终为数组。
	Containers []ComposeContainer `json:"containers"`
	// RunningCount 是 state=="running" 的容器数量。
	RunningCount int `json:"runningCount"`
}

// SaveComposeRequest 是 POST /api/compose 的请求体。
type SaveComposeRequest struct {
	// Name 是项目名（必填，匹配 composeProjectNameRe）。
	Name string `json:"name"`
	// ComposeFile 是 YAML 内容（必填、非空白、不超过 1 MiB），写入固定文件名 docker-compose.yml。
	ComposeFile string `json:"composeFile"`
}

// WithComposeRunner 覆盖 App 使用的 ComposeRunner 实现（测试或替换依赖时使用）。
func WithComposeRunner(r ComposeRunner) AppOption {
	return func(a *App) {
		if a != nil {
			a.compose = r
		}
	}
}

// composeRoot 返回 Compose 项目管理文件根目录：<dataDir>/compose。
func composeRoot(dataDir string) string {
	return filepath.Join(dataDir, "compose")
}

// composeProjectDir 校验项目名并返回项目目录。
// 除白名单正则外，再做一次 Clean 后的相对路径校验，确保目录始终位于 composeRoot 内。
func composeProjectDir(dataDir, name string) (string, bool) {
	if !composeProjectNameRe.MatchString(name) {
		return "", false
	}
	root := filepath.Clean(composeRoot(dataDir))
	dir := filepath.Clean(filepath.Join(root, name))
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		strings.ContainsRune(rel, filepath.Separator) {
		return "", false
	}
	return dir, true
}

// managedComposeProject 判断项目是否为 managed：
// 项目目录必须是 composeRoot 下的真实目录（拒绝符号链接与普通文件），
// 且 <dataDir>/compose/<name>/docker-compose.yml 是普通文件（拒绝目录与符号链接）。
// 返回项目目录与文件路径；ok=false 表示非 managed（或名称非法）。
func managedComposeProject(dataDir, name string) (dir, file string, ok bool) {
	dir, valid := composeProjectDir(dataDir, name)
	if !valid {
		return "", "", false
	}
	file = filepath.Join(dir, composeFileName)
	// Lstat 不跟随符号链接：项目目录若是软链接（即使指向真实目录）也拒绝，
	// 防止通过软链接把项目目录指向 composeRoot 之外。
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() {
		return dir, file, false
	}
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return dir, file, false
	}
	return dir, file, true
}

// scanManagedComposeProjects 扫描 composeRoot 的直接子目录，
// 把合法项目名且存在 docker-compose.yml 的目录登记为 managed 项目。
// composeRoot 不存在时视为没有 managed 项目（返回空 map 与 nil error）。
func scanManagedComposeProjects(dataDir string) (map[string]*ComposeProject, error) {
	projects := make(map[string]*ComposeProject)
	entries, err := os.ReadDir(composeRoot(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return projects, nil
		}
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		// 仅接受合法项目名，并复用与单项目请求一致的 Lstat 规则
		// （目录必须是真实目录、docker-compose.yml 必须是普通文件），
		// 避免扫描结果与动作/删除接口的 managed 判定不一致。
		if !composeProjectNameRe.MatchString(name) {
			continue
		}
		if _, _, ok := managedComposeProject(dataDir, name); !ok {
			continue
		}
		projects[name] = &ComposeProject{
			Name:        name,
			Managed:     true,
			ComposeFile: composeFileName,
			Containers:  []ComposeContainer{},
		}
	}
	return projects, nil
}

// mergeComposeContainers 把容器列表按 com.docker.compose.project 标签聚合进项目 map：
//   - 标签对应的项目不存在时创建 managed=false、composeFile="" 的外部项目；
//   - service 取自 com.docker.compose.service 标签；
//   - runningCount 只统计 state=="running" 的容器；
//   - 最终按项目名升序、容器名（再按 id）升序输出，保证响应稳定。
func mergeComposeContainers(projects map[string]*ComposeProject, raw []dockerContainerSummary) []ComposeProject {
	for _, item := range raw {
		projectName := item.Labels[composeProjectLabel]
		if projectName == "" {
			continue
		}
		project := projects[projectName]
		if project == nil {
			project = &ComposeProject{
				Name:        projectName,
				Managed:     false,
				ComposeFile: "",
				Containers:  []ComposeContainer{},
			}
			projects[projectName] = project
		}
		name := ""
		if len(item.Names) > 0 {
			// Docker 返回的名字带前导 "/"，契约要求去掉。
			name = strings.TrimPrefix(item.Names[0], "/")
		}
		project.Containers = append(project.Containers, ComposeContainer{
			ID:      item.ID,
			Name:    name,
			State:   item.State,
			Status:  item.Status,
			Service: item.Labels[composeServiceLabel],
		})
		if item.State == "running" {
			project.RunningCount++
		}
	}

	names := make([]string, 0, len(projects))
	for name := range projects {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]ComposeProject, 0, len(names))
	for _, name := range names {
		project := projects[name]
		sort.Slice(project.Containers, func(i, j int) bool {
			if project.Containers[i].Name != project.Containers[j].Name {
				return project.Containers[i].Name < project.Containers[j].Name
			}
			return project.Containers[i].ID < project.Containers[j].ID
		})
		out = append(out, *project)
	}
	return out
}

// handleListComposeProjects 处理 GET /api/compose：
// 合并磁盘上的 managed 项目与容器标签发现的外部项目，聚合容器与运行数量。
// Docker 查询失败按统一 Docker 错误映射返回（例如连接失败 503 DOCKER_UNAVAILABLE）。
func (a *App) handleListComposeProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := scanManagedComposeProjects(a.dataDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to scan compose projects")
		return
	}

	var raw []dockerContainerSummary
	if err := a.docker.Get(r.Context(), "/containers/json?all=1", &raw); err != nil {
		dockerError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, mergeComposeContainers(projects, raw))
}

// writeComposeFile 原子写入项目 Compose 文件：
// 在项目目录创建 0600 临时文件，写入并 fsync 后 rename 为 docker-compose.yml。
func writeComposeFile(dir string, content []byte) error {
	tmp, err := os.CreateTemp(dir, ".docker-compose-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// 无论成功失败都尝试清理临时文件；rename 成功后旧路径已不存在，Remove 返回 ENOENT 被忽略。
	defer os.Remove(tmpName)

	// 显式收紧权限为 0600（不依赖 umask 与 CreateTemp 默认值）。
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, composeFileName))
}

// handleSaveComposeProject 处理 POST /api/compose：
// 严格解码 {name, composeFile} → 校验项目名、非空白内容与 1 MiB 上限 →
// 以 0700 目录、0600 文件写入 <dataDir>/compose/<name>/docker-compose.yml →
// 返回 {name, composeFile:"docker-compose.yml"}。
func (a *App) handleSaveComposeProject(w http.ResponseWriter, r *http.Request) {
	var req SaveComposeRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	if !composeProjectNameRe.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project name")
		return
	}
	// 空内容或纯空白没有意义，按非法请求拒绝，且不落盘任何目录。
	if strings.TrimSpace(req.ComposeFile) == "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "composeFile is required")
		return
	}
	if len(req.ComposeFile) > maxRequestBodyBytes {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "composeFile too large")
		return
	}

	dir, ok := composeProjectDir(a.dataDir, req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project name")
		return
	}
	// 0700 目录；MkdirAll 对已存在目录不修改权限。
	if err := os.MkdirAll(dir, 0o700); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to create compose project directory")
		return
	}
	// 拒绝把项目目录写成/穿过符号链接，避免写入 composeRoot 之外的文件。
	if info, statErr := os.Lstat(dir); statErr != nil || !info.IsDir() {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "compose project directory must not be a symlink")
		return
	}
	if err := writeComposeFile(dir, []byte(req.ComposeFile)); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to write compose file")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"name":        req.Name,
		"composeFile": composeFileName,
	})
}

// composeActionArgs 构造 Compose 子命令参数：
// 固定 `-p <name> -f <file> <action>`；up 额外追加 `-d` 以分离模式运行。
// 未知 action 返回 ok=false。
func composeActionArgs(name, file, action string) ([]string, bool) {
	base := []string{"-p", name, "-f", file}
	switch action {
	case "up":
		return append(base, "up", "-d"), true
	case "down", "stop", "start", "restart", "build":
		return append(base, action), true
	default:
		return nil, false
	}
}

// checkComposeAvailable 在写出 HTTP 错误时检查 Compose runner 是否可用：
// runner 为 nil 或 Available 返回错误时写出 503 COMPOSE_UNAVAILABLE 并返回 false。
func (a *App) checkComposeAvailable(w http.ResponseWriter, r *http.Request) (ComposeRunner, bool) {
	if a.compose == nil {
		writeError(w, http.StatusServiceUnavailable, "COMPOSE_UNAVAILABLE", "docker compose unavailable")
		return nil, false
	}
	if err := a.compose.Available(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "COMPOSE_UNAVAILABLE", "docker compose unavailable")
		return nil, false
	}
	return a.compose, true
}

// handleComposeAction 处理 POST /api/compose/{name}/{action}：
// 校验名称与 action → 要求 managed → 探测 CLI 可用 → 以 120s 超时运行固定 argv →
// 返回 200 ComposeResult（即使 exitCode 非零）；执行失败/超时返回 502 COMPOSE_FAILED。
func (a *App) handleComposeAction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !composeProjectNameRe.MatchString(name) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project name")
		return
	}
	action := r.PathValue("action")
	// 先校验 action 白名单，未知动作与容器动作接口一致返回 404。
	switch action {
	case "up", "down", "stop", "start", "restart", "build":
	default:
		writeError(w, http.StatusNotFound, "NOT_FOUND", "not found")
		return
	}

	dir, file, managed := managedComposeProject(a.dataDir, name)
	if !managed {
		writeError(w, http.StatusBadRequest, "COMPOSE_NOT_MANAGED", "compose project is not managed")
		return
	}
	runner, ok := a.checkComposeAvailable(w, r)
	if !ok {
		return
	}
	args, _ := composeActionArgs(name, file, action)

	// 单次动作最长 120s，超时会杀进程组并由 Run 返回错误。
	ctx, cancel := context.WithTimeout(r.Context(), composeActionTimeout)
	defer cancel()

	result, err := runner.Run(ctx, dir, args...)
	if err != nil {
		writeError(w, http.StatusBadGateway, "COMPOSE_FAILED", "compose command failed")
		return
	}
	// 非零退出码也按 200 返回，由前端展示 exitCode/stdout/stderr。
	writeJSON(w, http.StatusOK, result)
}

// parseFilesQuery 解析 DELETE /api/compose/{name} 的 ?files=0|1：
// 缺省或空值为 false；仅接受 0/1；重复或其它值返回 ok=false。
func parseFilesQuery(r *http.Request) (bool, bool) {
	values, present := r.URL.Query()["files"]
	if !present {
		return false, true
	}
	if len(values) != 1 {
		return false, false
	}
	switch values[0] {
	case "", "0":
		return false, true
	case "1":
		return true, true
	default:
		return false, false
	}
}

// handleDeleteComposeProject 处理 DELETE /api/compose/{name}?files=1：
// 要求 managed 与 CLI 可用 → 以 120s 超时运行 down → 返回 ComposeResult；
// files=1 时在 down 正常结束后删除项目目录（即使退出码非零也删除，管理员已明确请求）。
func (a *App) handleDeleteComposeProject(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !composeProjectNameRe.MatchString(name) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project name")
		return
	}
	files, ok := parseFilesQuery(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid files: must be 0 or 1")
		return
	}

	dir, file, managed := managedComposeProject(a.dataDir, name)
	if !managed {
		writeError(w, http.StatusBadRequest, "COMPOSE_NOT_MANAGED", "compose project is not managed")
		return
	}
	runner, available := a.checkComposeAvailable(w, r)
	if !available {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), composeActionTimeout)
	defer cancel()

	args := []string{"-p", name, "-f", file, "down"}
	result, err := runner.Run(ctx, dir, args...)
	if err != nil {
		// 命令未正常结束（启动失败/超时）时保留目录，方便管理员重试。
		writeError(w, http.StatusBadGateway, "COMPOSE_FAILED", "compose command failed")
		return
	}
	if files {
		if err := os.RemoveAll(dir); err != nil {
			writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to remove compose project directory")
			return
		}
	}
	writeJSON(w, http.StatusOK, result)
}

// handleComposeLogsWS 处理 WS GET /api/compose/{name}/logs?follow=1&tail=200：
// 升级前校验项目名、查询参数、managed 与 CLI 可用（失败返回 JSON 错误，不升级）；
// 升级后以合并输出方式运行 `docker compose ... logs --tail N [--follow] --no-color`，
// 逐行推送 log 帧（stream 固定 stdout），正常结束推送 end，流错误推送 error 帧。
func (a *App) handleComposeLogsWS(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !composeProjectNameRe.MatchString(name) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid project name")
		return
	}
	// 复用容器日志的参数解析：follow 缺省 false，tail 范围 0–5000、缺省 200。
	params, err := parseLogsQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	dir, file, managed := managedComposeProject(a.dataDir, name)
	if !managed {
		writeError(w, http.StatusBadRequest, "COMPOSE_NOT_MANAGED", "compose project is not managed")
		return
	}
	runner, available := a.checkComposeAvailable(w, r)
	if !available {
		return
	}

	conn, ok := upgradeWS(w, r)
	if !ok {
		return
	}
	writer := newWSWriter(conn)

	// 日志命令参数：follow 为 true 时追加 --follow；--no-color 保证输出可读文本。
	args := []string{
		"-p", name,
		"-f", file,
		"logs",
		"--tail", strconv.Itoa(params.tail),
	}
	if params.follow {
		args = append(args, "--follow")
	}
	args = append(args, "--no-color")

	// ctx 随 WebSocket 生命周期取消，用于在客户端断开时终止 compose 日志进程。
	ctx, cancel := context.WithCancel(r.Context())
	var (
		// stream 是 Compose 日志输出流；closeStream 可能被读循环与主流程并发调用。
		stream io.ReadCloser
		// closeOnce 保证流只关闭一次。
		closeOnce sync.Once
		// readDone 在客户端读循环退出后关闭，供清理阶段等待。
		readDone chan struct{}
	)
	// closeStream 取消上下文并关闭日志流（终止子进程）；可安全重复调用。
	closeStream := func() {
		closeOnce.Do(func() {
			cancel()
			if stream != nil {
				_ = stream.Close()
			}
		})
	}
	// 清理顺序：先终止日志流，再关闭 WebSocket 唤醒读循环，最后等待读循环退出。
	defer func() {
		closeStream()
		writer.close()
		if readDone != nil {
			<-readDone
		}
	}()

	stream, err = runner.StreamLogs(ctx, dir, args...)
	if err != nil {
		if ctx.Err() == nil {
			_ = writer.writeJSON(wsLogErrorMessage{
				Type:    "error",
				Code:    "COMPOSE_FAILED",
				Message: "compose logs failed",
			})
		}
		return
	}
	if stream == nil {
		_ = writer.writeJSON(wsLogErrorMessage{
			Type:    "error",
			Code:    "COMPOSE_FAILED",
			Message: "compose logs returned empty stream",
		})
		return
	}

	// 客户端读循环：收到 {"type":"close"} 或断开时终止日志进程。
	readDone = make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				closeStream()
				return
			}
			var msg struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "close" {
				closeStream()
				return
			}
		}
	}()

	// 合并流无法区分 stdout/stderr，统一标记为 stdout。
	// 复用容器日志的 lineSplitter：分块读取 + 按行切分 + 单行超过 maxLogLineBytes 截断，
	// 避免无换行的大段输出在内存中无限累积或发出超大 JSON 帧。
	splitter := newLineSplitter(func(_ string, text string) error {
		return writer.writeJSON(wsLogLineMessage{
			Type:   "log",
			Stream: "stdout",
			Text:   text,
		})
	})
	buf := make([]byte, streamReadBufferSize)
	for {
		n, readErr := stream.Read(buf)
		if n > 0 {
			// Feed 会按固定 stream="stdout" 缓冲未完成行；超长行截断后立即回调 emit。
			if feedErr := splitter.Feed("stdout", buf[:n]); feedErr != nil {
				return
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				// 流结束时输出各流尚未以换行结尾的残留行，再发送 end 帧。
				if flushErr := splitter.Flush(); flushErr != nil {
					return
				}
				if ctx.Err() == nil {
					_ = writer.writeJSON(wsLogEndMessage{Type: "end"})
				}
				return
			}
			// 客户端主动关闭导致的取消不再写错误帧。
			if ctx.Err() == nil {
				_ = writer.writeJSON(wsLogErrorMessage{
					Type:    "error",
					Code:    "COMPOSE_FAILED",
					Message: "compose logs stream failed",
				})
			}
			return
		}
	}
}
