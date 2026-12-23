package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// maxImageRefLength 是镜像引用/镜像 id 允许的最大字节数。
// 过长的引用既没有实际意义，也会被 Docker daemon 拒绝，因此在入口统一拒绝。
const maxImageRefLength = 512

// ImageSummary 是 GET /api/images 列表中的单条镜像摘要。
// JSON 字段名是前端契约，改动需同步前端与文档。
type ImageSummary struct {
	// ID 是镜像完整内容摘要（通常为 sha256:...）。
	ID string `json:"id"`
	// RepoTags 是镜像标签列表，始终为数组。
	RepoTags []string `json:"repoTags"`
	// RepoDigests 是镜像仓库摘要列表，始终为数组。
	RepoDigests []string `json:"repoDigests"`
	// Size 是镜像占用字节数。
	Size int64 `json:"size"`
	// Created 是镜像创建时间（Unix 秒）。
	Created int64 `json:"created"`
	// Containers 是使用该镜像的容器数量（Docker 无容器引用时可能返回 -1/0）。
	Containers int64 `json:"containers"`
}

// RemoveImageRequest 是 POST /api/images/remove 的请求体。
type RemoveImageRequest struct {
	// ID 是镜像 id 或镜像引用（必填，满足镜像引用白名单）。
	ID string `json:"id"`
	// Force 为 true 时强制删除（Docker 查询参数 force=1）。
	Force bool `json:"force"`
}

// PruneImagesRequest 是 POST /api/images/prune 的请求体。
type PruneImagesRequest struct {
	// All 为 true 时清理所有未使用镜像（含无标签的非悬空镜像）；
	// 为 false（缺省）时仅清理悬空镜像（dangling=true）。
	All bool `json:"all"`
}

// ImageExposedPort 是镜像声明的默认暴露端口（来自 Docker 镜像 Config.ExposedPorts）。
type ImageExposedPort struct {
	// Port 是容器端口（1-65535）。
	Port int `json:"port"`
	// Protocol 是协议（tcp/udp/sctp）。
	Protocol string `json:"protocol"`
}

// ImageInspect 是 GET /api/images/inspect 的响应体（仅返回运行弹窗预填所需字段）。
type ImageInspect struct {
	// ID 是镜像完整内容摘要。
	ID string `json:"id"`
	// RepoTags 是镜像标签列表，始终为数组。
	RepoTags []string `json:"repoTags"`
	// ExposedPorts 是镜像声明的默认暴露端口，已按端口/协议排序，始终为数组。
	ExposedPorts []ImageExposedPort `json:"exposedPorts"`
}

// dockerImageInspect 对应 Docker GET /images/{name}/json 中本接口关心的字段子集。
type dockerImageInspect struct {
	// ID 是镜像摘要（Docker 字段名为 Id）。
	ID string `json:"Id"`
	// RepoTags 是镜像标签列表，可能为 null。
	RepoTags []string `json:"RepoTags"`
	// Config 是镜像默认配置子集。
	Config struct {
		// ExposedPorts 是镜像声明的暴露端口映射，键形如 "80/tcp"。
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
	} `json:"Config"`
}

// dockerImageSummary 对应 Docker GET /images/json 返回数组的元素。
type dockerImageSummary struct {
	// ID 是镜像摘要（Docker 字段名为 Id）。
	ID string `json:"Id"`
	// RepoTags 是标签列表。
	RepoTags []string `json:"RepoTags"`
	// RepoDigests 是仓库摘要列表。
	RepoDigests []string `json:"RepoDigests"`
	// Size 是镜像字节大小。
	Size int64 `json:"Size"`
	// Created 是创建时间 Unix 秒。
	Created int64 `json:"Created"`
	// Containers 是引用该镜像的容器数量。
	Containers int64 `json:"Containers"`
}

// dockerImagePruneResponse 对应 Docker POST /images/prune 的响应。
type dockerImagePruneResponse struct {
	// SpaceReclaimed 是本次清理回收的字节数。
	SpaceReclaimed int64 `json:"SpaceReclaimed"`
}

// dockerPullEvent 对应 Docker POST /images/create 流中的单行 JSON 事件。
// 不同进度事件只包含部分字段，未出现的字段保持零值。
type dockerPullEvent struct {
	// Status 是当前步骤状态文本（如 "Downloading"、"Pull complete"）。
	Status string `json:"status"`
	// ID 是进度事件关联的镜像层 id。
	ID string `json:"id"`
	// Progress 是人类可读的进度条文本。
	Progress string `json:"progress"`
	// ProgressDetail 是结构化进度，缺失时表示该事件没有数值进度。
	ProgressDetail *struct {
		// Current 是已完成量。
		Current int64 `json:"current"`
		// Total 是总量。
		Total int64 `json:"total"`
	} `json:"progressDetail"`
	// Error 是 Docker 拉取失败时的错误消息（成功事件为空）。
	Error string `json:"error"`
	// ErrorDetail 是结构化错误信息，Error 为空时作为兜底消息。
	ErrorDetail *struct {
		// Message 是错误描述。
		Message string `json:"message"`
	} `json:"errorDetail"`
}

// 镜像拉取 WebSocket 协议帧（服务端→客户端）。

// wsImageProgressMessage 是镜像拉取进度帧。
type wsImageProgressMessage struct {
	// Type 固定为 "progress"。
	Type string `json:"type"`
	// Status 是当前拉取步骤状态文本。
	Status string `json:"status"`
	// ID 是层 id（可选）。
	ID string `json:"id,omitempty"`
	// Progress 是进度条文本（可选）。
	Progress string `json:"progress,omitempty"`
	// Current 是已完成量；仅当 Docker 事件携带 progressDetail 时出现。
	Current *int64 `json:"current,omitempty"`
	// Total 是总量；仅当 Docker 事件携带 progressDetail 时出现。
	Total *int64 `json:"total,omitempty"`
}

// wsImageDoneMessage 是拉取成功完成帧。
type wsImageDoneMessage struct {
	// Type 固定为 "done"。
	Type string `json:"type"`
}

// wsImageErrorMessage 是拉取失败错误帧。
type wsImageErrorMessage struct {
	// Type 固定为 "error"。
	Type string `json:"type"`
	// Code 是与 HTTP 错误映射一致的错误码。
	Code string `json:"code"`
	// Message 是可读错误描述。
	Message string `json:"message"`
}

// validImageRef 校验镜像引用（也用于某些接口的镜像 id 参数）：
//   - 非空且长度不超过 512 字节；
//   - 满足 imageRe 字符白名单（首字符为字母或数字，其余允许字母、数字和 ._/:@-）；
//   - 设计规范明确允许大小写字母（例如 Docker 标签 nginx:Latest 合法），因此不额外限制大小写。
func validImageRef(ref string) bool {
	if ref == "" || len(ref) > maxImageRefLength {
		return false
	}
	return imageRe.MatchString(ref)
}

// splitImageRef 把镜像引用拆成 Docker 拉取接口使用的 (fromImage, tag)：
//   - 含 "@" 的摘要引用整体作为 fromImage，返回空 tag（Docker 不接受同时指定 tag）；
//   - 否则只在最后一个 "/" 之后查找 ":"（避免把仓库路径或 registry 端口误当标签分隔符）；
//   - 未显式指定 tag 时默认 "latest"。
func splitImageRef(ref string) (string, string) {
	if strings.Contains(ref, "@") {
		return ref, ""
	}
	lastSlash := strings.LastIndex(ref, "/")
	if idx := strings.LastIndex(ref, ":"); idx > lastSlash {
		return ref[:idx], ref[idx+1:]
	}
	return ref, "latest"
}

// buildImagePullPath 构造 Docker POST /images/create 的路径与查询串。
// tag 为空（摘要引用）时不写 tag 参数，避免 Docker 忽略摘要或报错。
func buildImagePullPath(ref string) string {
	repo, tag := splitImageRef(ref)
	values := url.Values{}
	values.Set("fromImage", repo)
	if tag != "" {
		values.Set("tag", tag)
	}
	return "/images/create?" + values.Encode()
}

// boolParam 把布尔值转为 Docker 查询参数使用的 "1"/"0"（与日志查询参数约定一致）。
func boolParam(v bool) string {
	return boolBit(v)
}

// escapeImagePathSegment 对镜像 id/引用做 Docker 路径段转义。
// 先使用 url.PathEscape 转义整段（"/" 也会编码为 "%2F"），但 PathEscape 不会转义 ":"，
// 而任务契约要求 ":" 编码为 "%3A"（如 nginx:latest → nginx%3Alatest），因此再显式替换。
func escapeImagePathSegment(id string) string {
	return strings.ReplaceAll(url.PathEscape(id), ":", "%3A")
}

// pullEventError 提取拉取事件中的错误消息：优先 error 字段，其次 errorDetail.message。
func pullEventError(event dockerPullEvent) string {
	if msg := strings.TrimSpace(event.Error); msg != "" {
		return msg
	}
	if event.ErrorDetail != nil {
		if msg := strings.TrimSpace(event.ErrorDetail.Message); msg != "" {
			return msg
		}
	}
	return ""
}

// handleListImages 处理 GET /api/images：
// 调用 Docker GET /images/json，并把结果归一化为前端契约（数组字段不为 null）。
func (a *App) handleListImages(w http.ResponseWriter, r *http.Request) {
	var raw []dockerImageSummary
	if err := a.docker.Get(r.Context(), "/images/json", &raw); err != nil {
		dockerError(w, err)
		return
	}

	// 始终返回 JSON 数组而不是 null。
	images := make([]ImageSummary, 0, len(raw))
	for _, item := range raw {
		// Docker 对无标签/无摘要镜像可能返回 null，统一归一化为空数组。
		tags := item.RepoTags
		if tags == nil {
			tags = []string{}
		}
		digests := item.RepoDigests
		if digests == nil {
			digests = []string{}
		}
		images = append(images, ImageSummary{
			ID:          item.ID,
			RepoTags:    tags,
			RepoDigests: digests,
			Size:        item.Size,
			Created:     item.Created,
			Containers:  item.Containers,
		})
	}
	writeJSON(w, http.StatusOK, images)
}

// normalizeExposedPorts 把 Docker Config.ExposedPorts 映射为稳定排序的端口列表：
// 仅接受形如 "80/tcp" 且端口 1-65535、协议为 tcp/udp/sctp 的合法键，其余忽略；
// 结果按端口数值升序、同端口按协议升序排列，确保响应确定且始终非 null。
func normalizeExposedPorts(exposed map[string]struct{}) []ImageExposedPort {
	result := make([]ImageExposedPort, 0, len(exposed))
	for key := range exposed {
		portText, protocol, ok := strings.Cut(key, "/")
		if !ok {
			continue
		}
		protocol = strings.ToLower(strings.TrimSpace(protocol))
		switch protocol {
		case "tcp", "udp", "sctp":
		default:
			continue
		}
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		result = append(result, ImageExposedPort{Port: port, Protocol: protocol})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Port != result[j].Port {
			return result[i].Port < result[j].Port
		}
		return result[i].Protocol < result[j].Protocol
	})
	return result
}

// handleInspectImage 处理 GET /api/images/inspect?id=<镜像id或引用>：
// 校验参数后调用 Docker GET /images/{ref}/json，返回镜像 ID/标签与默认暴露端口，
// 供本地镜像运行弹窗预填端口映射列表；非法参数返回 400 且不调用 Docker。
func (a *App) handleInspectImage(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("id")
	if !validImageRef(ref) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid image reference")
		return
	}
	var raw dockerImageInspect
	if err := a.docker.Get(r.Context(), "/images/"+escapeImagePathSegment(ref)+"/json", &raw); err != nil {
		dockerError(w, err)
		return
	}
	tags := raw.RepoTags
	if tags == nil {
		tags = []string{}
	}
	writeJSON(w, http.StatusOK, ImageInspect{
		ID:           raw.ID,
		RepoTags:     tags,
		ExposedPorts: normalizeExposedPorts(raw.Config.ExposedPorts),
	})
}

// handleImagePullWS 处理 WS GET /api/images/pull?image=<ref>：
//   - 握手前校验镜像引用，非法直接返回 400 BAD_REQUEST（不升级）；
//   - 升级 WebSocket 后调用 Docker POST /images/create 并逐行解码进度事件；
//   - 将事件归一化为 progress 帧推送；遇到 error 事件或流错误发 error 帧并关闭；
//   - 流正常结束（EOF）发 done 帧并关闭。
func (a *App) handleImagePullWS(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("image")
	if !validImageRef(ref) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid image reference")
		return
	}

	conn, ok := upgradeWS(w, r)
	if !ok {
		return
	}
	writer := newWSWriter(conn)

	// ctx 随 WebSocket 生命周期取消，用于中止 Docker 拉取流。
	ctx, cancel := context.WithCancel(r.Context())
	var (
		// resp 是 Docker 拉取流响应；closeStream 在读循环与主流程间共享。
		resp *http.Response
		// closeBodyOnce 保证响应体只关闭一次。
		closeBodyOnce sync.Once
		// readDone 在客户端读循环退出后关闭，供清理阶段等待。
		readDone chan struct{}
	)
	// closeStream 取消拉取上下文并关闭 Docker 响应体；可安全重复调用。
	closeStream := func() {
		cancel()
		closeBodyOnce.Do(func() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
		})
	}
	// 清理顺序：先关闭 Docker 流，再关闭 WebSocket 唤醒读循环，最后等待读循环退出。
	defer func() {
		closeStream()
		writer.close()
		if readDone != nil {
			<-readDone
		}
	}()

	resp, err := a.docker.Stream(ctx, http.MethodPost, buildImagePullPath(ref), nil)
	if err != nil {
		// 若错误来自客户端主动关闭导致的取消，则无需再写错误帧。
		if ctx.Err() == nil {
			code, message := wsDockerError(err)
			_ = writer.writeJSON(wsImageErrorMessage{Type: "error", Code: code, Message: message})
		}
		return
	}
	if resp == nil || resp.Body == nil {
		_ = writer.writeJSON(wsImageErrorMessage{
			Type:    "error",
			Code:    "DOCKER_ERROR",
			Message: "docker returned empty pull stream",
		})
		return
	}

	// 客户端读循环：客户端断开时取消并关闭拉取流，避免服务端读流挂死。
	// 拉取协议约定客户端无须发送消息，因此忽略收到的任何内容。
	readDone = make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if _, _, readErr := conn.ReadMessage(); readErr != nil {
				closeStream()
				return
			}
		}
	}()

	decoder := json.NewDecoder(resp.Body)
	for {
		var event dockerPullEvent
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			_ = writer.writeJSON(wsImageDoneMessage{Type: "done"})
			return
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			code, message := wsDockerError(err)
			_ = writer.writeJSON(wsImageErrorMessage{Type: "error", Code: code, Message: message})
			return
		}
		if msg := pullEventError(event); msg != "" {
			_ = writer.writeJSON(wsImageErrorMessage{
				Type:    "error",
				Code:    "DOCKER_ERROR",
				Message: msg,
			})
			return
		}

		progress := wsImageProgressMessage{
			Type:     "progress",
			Status:   event.Status,
			ID:       event.ID,
			Progress: event.Progress,
		}
		if event.ProgressDetail != nil {
			current := event.ProgressDetail.Current
			total := event.ProgressDetail.Total
			progress.Current = &current
			progress.Total = &total
		}
		if writeErr := writer.writeJSON(progress); writeErr != nil {
			// 写帧失败通常是客户端已断开，直接退出由 defer 清理即可。
			return
		}
	}
}

// handleRemoveImage 处理 POST /api/images/remove：
// 严格解码并校验请求后调用 Docker DELETE /images/{id}?force=0|1，成功返回 204。
func (a *App) handleRemoveImage(w http.ResponseWriter, r *http.Request) {
	var req RemoveImageRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	if !validImageRef(req.ID) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid image id")
		return
	}

	path := "/images/" + escapeImagePathSegment(req.ID) + "?force=" + boolParam(req.Force)
	if err := a.docker.Delete(r.Context(), path, nil); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

// handlePruneImages 处理 POST /api/images/prune：
// 按 all 构造 dangling filters 调用 Docker POST /images/prune，返回回收字节数。
func (a *App) handlePruneImages(w http.ResponseWriter, r *http.Request) {
	var req PruneImagesRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}

	// all=true 清理所有未使用镜像（dangling=false）；否则仅清理悬空镜像（dangling=true）。
	filters := `{"dangling":["true"]}`
	if req.All {
		filters = `{"dangling":["false"]}`
	}
	query := url.Values{"filters": {filters}}.Encode()

	var resp dockerImagePruneResponse
	if err := a.docker.Post(r.Context(), "/images/prune?"+query, nil, &resp); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"spaceReclaimed": resp.SpaceReclaimed})
}
