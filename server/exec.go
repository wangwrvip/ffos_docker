package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ExecAPI 抽象 exec 终端依赖的 Docker 操作，便于测试注入假实现。
type ExecAPI interface {
	// ExecAttach 以 Upgrade 方式附加到已创建的 exec 会话，返回双向原始流。
	ExecAttach(ctx context.Context, execID string, tty bool) (*ExecStream, error)
	// ExecResize 调整 exec 终端行列数（rows 对应 Docker 查询参数 h，cols 对应 w）。
	ExecResize(ctx context.Context, execID string, rows, cols int) error
}

// ExecStream 是 Docker exec 附加后的双向流。
// Read 读取容器输出（若为多路复用流，由调用方决定是否解复用），
// Write 写入终端输入，Close 关闭底层连接。
type ExecStream struct {
	// rwc 是底层双向连接（Unix socket / TCP / 测试 net.Pipe）。
	rwc io.ReadWriteCloser
	// reader 是包在 rwc 上的缓冲读取器，保留 101 响应后已缓冲的字节。
	reader *bufio.Reader
	// tty 表示该 exec 会话是否以 TTY 模式创建。
	tty bool
}

// newExecStream 构造 ExecStream；reader 为空时按需在首次 Read 时创建。
func newExecStream(rwc io.ReadWriteCloser, reader *bufio.Reader, tty bool) *ExecStream {
	return &ExecStream{rwc: rwc, reader: reader, tty: tty}
}

// Read 从 exec 流读取数据。首次调用会按需初始化 bufio.Reader，
// 以便测试直接构造 ExecStream{rwc: ...} 时也能正常工作。
func (s *ExecStream) Read(p []byte) (int, error) {
	if s == nil || s.rwc == nil {
		return 0, io.EOF
	}
	if s.reader == nil {
		s.reader = bufio.NewReader(s.rwc)
	}
	return s.reader.Read(p)
}

// Write 向 exec 流写入终端输入。
func (s *ExecStream) Write(p []byte) (int, error) {
	if s == nil || s.rwc == nil {
		return 0, io.ErrClosedPipe
	}
	return s.rwc.Write(p)
}

// Close 关闭底层 exec 连接；nil 接收者安全返回 nil。
func (s *ExecStream) Close() error {
	if s == nil || s.rwc == nil {
		return nil
	}
	return s.rwc.Close()
}

// ExecSession 是内存登记表中的一次 exec 会话。
type ExecSession struct {
	// ExecID 是 Docker 返回的 exec 实例 id。
	ExecID string
	// ContainerID 是创建该 exec 的容器 id。
	ContainerID string
	// Owner 是创建该 exec 的管理员用户名，用于限制附加权限。
	Owner string
	// TTY 表示是否以 TTY 模式创建。
	TTY bool
	// Created 是会话创建时间，用于 TTL 过期判断。
	Created time.Time
}

// ExecRegistry 是带 TTL 的 exec 会话内存表（并发安全）。
type ExecRegistry struct {
	// ttl 是会话存活时长；超过该时长的会话在 Add/Get 时被清理。
	ttl time.Duration
	// now 返回当前时间，测试可注入假时钟。
	now func() time.Time
	// mu 保护 sessions 的并发访问。
	mu sync.Mutex
	// sessions 以 execId 为键保存会话。
	sessions map[string]ExecSession
}

// newExecRegistry 创建 exec 会话登记表。
// now 为 nil 时使用 time.Now；ttl 为会话最大存活时间。
func newExecRegistry(ttl time.Duration, now func() time.Time) *ExecRegistry {
	if now == nil {
		now = time.Now
	}
	return &ExecRegistry{
		ttl:      ttl,
		now:      now,
		sessions: make(map[string]ExecSession),
	}
}

// Add 登记会话；Created 为零值时使用当前时钟补齐，并顺带清理过期会话。
func (r *ExecRegistry) Add(s ExecSession) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if s.Created.IsZero() {
		s.Created = now
	}
	r.cleanupLocked(now)
	r.sessions[s.ExecID] = s
}

// Get 查询会话；过期条目会被清理且不命中。
func (r *ExecRegistry) Get(id string) (ExecSession, bool) {
	if r == nil {
		return ExecSession{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.cleanupLocked(now)
	s, ok := r.sessions[id]
	return s, ok
}

// Delete 删除会话（不存在时无操作）。
func (r *ExecRegistry) Delete(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, id)
}

// cleanupLocked 删除所有已过期会话；调用方必须持有 r.mu。
func (r *ExecRegistry) cleanupLocked(now time.Time) {
	for id, s := range r.sessions {
		if now.Sub(s.Created) > r.ttl {
			delete(r.sessions, id)
		}
	}
}

// execCreateRequest 是 POST /api/containers/{id}/exec 的请求体。
type execCreateRequest struct {
	// Cmd 是在容器内执行的命令（必填，数组非空且每项非空）。
	Cmd []string `json:"cmd"`
	// TTY 表示是否分配伪终端。
	TTY bool `json:"tty"`
	// Env 是附加环境变量（每项必须为 KEY=VALUE）。
	Env []string `json:"env"`
}

// dockerExecCreateRequest 是发往 Docker POST /containers/{id}/exec 的请求体。
type dockerExecCreateRequest struct {
	// AttachStdin 表示附加标准输入（交互终端需要）。
	AttachStdin bool `json:"AttachStdin"`
	// AttachStdout 表示附加标准输出。
	AttachStdout bool `json:"AttachStdout"`
	// AttachStderr 表示附加标准错误。
	AttachStderr bool `json:"AttachStderr"`
	// Tty 表示是否分配 TTY。
	Tty bool `json:"Tty"`
	// Cmd 是要执行的命令。
	Cmd []string `json:"Cmd"`
	// Env 是附加环境变量；始终随请求发送（空值序列化为 null 或 []）。
	Env []string `json:"Env"`
}

// dockerExecCreateResponse 是 Docker 创建 exec 的响应体。
type dockerExecCreateResponse struct {
	// ID 是 Docker 返回的 exec id。
	ID string `json:"Id"`
}

// WS 协议消息结构体。

// wsExecOutputMessage 是终端输出帧。
type wsExecOutputMessage struct {
	// Type 固定为 "output"。
	Type string `json:"type"`
	// Stream 为 "stdout" 或 "stderr"。
	Stream string `json:"stream"`
	// Data 是输出数据片段。
	Data string `json:"data"`
}

// wsExecExitMessage 是终端退出帧；Code 缺失时不输出该字段。
type wsExecExitMessage struct {
	// Type 固定为 "exit"。
	Type string `json:"type"`
	// Code 是容器进程退出码（可选）。
	Code *int `json:"code,omitempty"`
}

// wsExecErrorMessage 是终端错误帧。
type wsExecErrorMessage struct {
	// Type 固定为 "error"。
	Type string `json:"type"`
	// Code 是错误码。
	Code string `json:"code"`
	// Message 是可读错误描述。
	Message string `json:"message"`
}

// execClientMessage 是客户端发往终端的控制消息。
type execClientMessage struct {
	// Type 为 input/resize/close。
	Type string `json:"type"`
	// Data 是 input 帧携带的输入数据。
	Data string `json:"data"`
	// Cols 是 resize 帧的列数。
	Cols int `json:"cols"`
	// Rows 是 resize 帧的行数。
	Rows int `json:"rows"`
}

// WithExecAPI 覆盖 App 使用的 ExecAPI 实现（测试或替换依赖时使用）。
func WithExecAPI(e ExecAPI) AppOption {
	return func(a *App) {
		if a != nil {
			a.execs = e
		}
	}
}

// handleExecCreate 处理 POST /api/containers/{id}/exec：
// 校验请求 → 调用 Docker 创建 exec → 在内存表登记会话 → 返回 201 {"id": "..."}。
func (a *App) handleExecCreate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}

	var req execCreateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	if errMsg := validateExecCreateRequest(req); errMsg != "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", errMsg)
		return
	}
	if a.execRegistry == nil {
		writeError(w, http.StatusServiceUnavailable, "EXEC_UNAVAILABLE", "exec is unavailable")
		return
	}

	dockerReq := dockerExecCreateRequest{
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          req.TTY,
		Cmd:          req.Cmd,
		Env:          req.Env,
	}
	var resp dockerExecCreateResponse
	if err := a.docker.Post(r.Context(), "/containers/"+id+"/exec", dockerReq, &resp); err != nil {
		dockerError(w, err)
		return
	}
	if resp.ID == "" {
		writeError(w, http.StatusBadGateway, "DOCKER_ERROR", "docker returned empty exec id")
		return
	}

	a.execRegistry.Add(ExecSession{
		ExecID:      resp.ID,
		ContainerID: id,
		Owner:       userFromContext(r.Context()),
		TTY:         req.TTY,
	})
	writeJSON(w, http.StatusCreated, map[string]string{"id": resp.ID})
}

// validateExecCreateRequest 校验 exec 创建请求，返回面向 400 的错误消息；合法时返回空串。
func validateExecCreateRequest(req execCreateRequest) string {
	if len(req.Cmd) == 0 {
		return "cmd is required"
	}
	for _, arg := range req.Cmd {
		if strings.TrimSpace(arg) == "" {
			return "cmd arguments must not be empty"
		}
	}
	// 环境变量沿用容器创建规则：必须为 KEY=VALUE，键非空且不含换行/NUL。
	for _, item := range req.Env {
		idx := strings.IndexByte(item, '=')
		if idx <= 0 {
			return "env entries must be KEY=VALUE"
		}
		if strings.ContainsAny(item[:idx], "\x00\r\n") {
			return "env key contains invalid characters"
		}
	}
	return ""
}

// handleExecWS 处理 WS /api/exec/{execId}：
// 校验 exec id 与会话归属 → 升级 WebSocket → 附加 Docker exec 流，
// 双向转发 input/output/resize 消息，流结束时发送 exit 并清理会话。
func (a *App) handleExecWS(w http.ResponseWriter, r *http.Request) {
	execID := r.PathValue("execId")
	if !idRe.MatchString(execID) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid exec id")
		return
	}
	if a.execRegistry == nil {
		writeError(w, http.StatusNotFound, "EXEC_NOT_FOUND", "exec session not found")
		return
	}
	session, ok := a.execRegistry.Get(execID)
	if !ok {
		writeError(w, http.StatusNotFound, "EXEC_NOT_FOUND", "exec session not found")
		return
	}
	// 仅允许会话发起人附加，防止其他管理员复用 execId 接管终端。
	if session.Owner != userFromContext(r.Context()) {
		writeError(w, http.StatusForbidden, "FORBIDDEN", "exec session belongs to another user")
		return
	}
	if a.execs == nil {
		writeError(w, http.StatusServiceUnavailable, "EXEC_UNAVAILABLE", "exec is unavailable")
		return
	}

	conn, ok := upgradeWS(w, r)
	if !ok {
		return
	}
	writer := newWSWriter(conn)

	ctx, cancel := context.WithCancel(r.Context())
	var (
		// stream 是附加后的 Docker exec 双向流。
		stream *ExecStream
		// closeOnce 保证 exec 流只关闭一次；读循环与主流程可能并发触发清理。
		closeOnce sync.Once
		// pumpDone 在流读取转发协程退出后关闭。
		pumpDone chan struct{}
		// readerDone 在 WebSocket 客户端读循环退出后关闭。
		readerDone chan struct{}
	)
	// closeStream 关闭 exec 底层流（可安全重复调用）。
	// 关闭后阻塞中的 Read/Write 会立即返回错误，避免主循环卡死在 stream.Write。
	closeStream := func() {
		closeOnce.Do(func() {
			if stream != nil {
				_ = stream.Close()
			}
		})
	}
	// 清理：取消上下文 → 关闭 exec 流（唤醒读写方）→ 关闭 WebSocket → 等待协程退出 → 删除会话。
	defer func() {
		cancel()
		closeStream()
		writer.close()
		if pumpDone != nil {
			<-pumpDone
		}
		if readerDone != nil {
			<-readerDone
		}
		a.execRegistry.Delete(execID)
	}()

	stream, err := a.execs.ExecAttach(ctx, execID, session.TTY)
	if err != nil {
		code, message := wsDockerError(err)
		_ = writer.writeJSON(wsExecErrorMessage{Type: "error", Code: code, Message: message})
		return
	}
	if stream == nil {
		_ = writer.writeJSON(wsExecErrorMessage{
			Type:    "error",
			Code:    "EXEC_UNAVAILABLE",
			Message: "exec stream unavailable",
		})
		return
	}

	// 客户端读循环：把收到的文本帧交给主循环处理；断开时关闭 channel。
	messages := make(chan []byte)
	readerDone = make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(messages)
		// 客户端断开/读失败后必须取消上下文并关闭 exec 流：
		// 主循环可能正阻塞在 stream.Write（Docker 端暂不可写），仅靠关闭 WebSocket
		// 无法解除阻塞；关闭 exec 流可让 Write 立即返回并驱动主循环退出。
		defer func() {
			cancel()
			closeStream()
		}()
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			select {
			case messages <- data:
			case <-ctx.Done():
				return
			}
		}
	}()

	// 流读取转发协程：把 exec 流输出转为 output 帧。
	streamResults := make(chan error, 1)
	pumpDone = make(chan struct{})
	go func() {
		defer close(pumpDone)
		streamResults <- a.pumpExecStream(stream, session.TTY, writer)
	}()

	for {
		select {
		case streamErr := <-streamResults:
			if streamErr != nil {
				if ctx.Err() != nil {
					return
				}
				code, message := wsDockerError(streamErr)
				_ = writer.writeJSON(wsExecErrorMessage{Type: "error", Code: code, Message: message})
				return
			}
			// 流正常 EOF：尝试读取退出码（失败或缺失时省略 code）并发送 exit。
			code, hasCode := a.fetchExecExitCode(ctx, execID)
			exitMsg := wsExecExitMessage{Type: "exit"}
			if hasCode {
				exitMsg.Code = &code
			}
			_ = writer.writeJSON(exitMsg)
			return
		case data, open := <-messages:
			if !open {
				// 客户端关闭或断开：返回触发 defer 清理。
				return
			}
			if !a.handleExecClientMessage(ctx, writer, stream, execID, data) {
				return
			}
		}
	}
}

// pumpExecStream 读取 exec 流并把输出写入 WebSocket。
// TTY 模式直接按 chunk 转发为 stdout；非 TTY 模式按 Docker 多路复用头解复用。
func (a *App) pumpExecStream(stream *ExecStream, tty bool, writer *wsWriter) error {
	return demuxDockerStream(stream, tty, func(streamName string, data []byte) error {
		return writer.writeJSON(wsExecOutputMessage{
			Type:   "output",
			Stream: streamName,
			Data:   string(data),
		})
	})
}

// handleExecClientMessage 处理一条客户端消息，返回 false 表示主循环应结束（客户端要求关闭）。
func (a *App) handleExecClientMessage(ctx context.Context, writer *wsWriter, stream *ExecStream, execID string, data []byte) bool {
	var msg execClientMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		_ = writer.writeJSON(wsExecErrorMessage{
			Type:    "error",
			Code:    "BAD_REQUEST",
			Message: "invalid message",
		})
		return true
	}

	switch msg.Type {
	case "input":
		if _, err := stream.Write([]byte(msg.Data)); err != nil {
			if ctx.Err() != nil {
				return false
			}
			code, message := wsDockerError(err)
			_ = writer.writeJSON(wsExecErrorMessage{Type: "error", Code: code, Message: message})
			return false
		}
		return true
	case "resize":
		if msg.Rows <= 0 || msg.Cols <= 0 {
			_ = writer.writeJSON(wsExecErrorMessage{
				Type:    "error",
				Code:    "BAD_REQUEST",
				Message: "invalid resize",
			})
			return true
		}
		if err := a.execs.ExecResize(ctx, execID, msg.Rows, msg.Cols); err != nil {
			// resize 失败只回报错误帧，不中断终端会话。
			code, message := wsDockerError(err)
			_ = writer.writeJSON(wsExecErrorMessage{Type: "error", Code: code, Message: message})
		}
		return true
	case "close":
		return false
	default:
		_ = writer.writeJSON(wsExecErrorMessage{
			Type:    "error",
			Code:    "BAD_REQUEST",
			Message: "unknown message type",
		})
		return true
	}
}

// fetchExecExitCode 调用 Docker GET /exec/{id}/json 获取退出码。
// 失败或响应缺少 ExitCode 时返回 hasCode=false（协议允许省略 code）。
func (a *App) fetchExecExitCode(ctx context.Context, execID string) (int, bool) {
	var info struct {
		ExitCode *int `json:"ExitCode"`
	}
	if err := a.docker.Get(ctx, "/exec/"+execID+"/json", &info); err != nil {
		return 0, false
	}
	if info.ExitCode == nil {
		return 0, false
	}
	return *info.ExitCode, true
}

// 编译期断言：确保 ExecStream 满足 io.ReadWriteCloser 约定。
var _ io.ReadWriteCloser = (*ExecStream)(nil)
