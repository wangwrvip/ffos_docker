package main

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// wsUpgrader 把普通 HTTP 请求升级为 WebSocket 连接。
// 管理员鉴权在升级前由 requireAdmin 完成，因此这里允许任意 Origin
// （实际来源由 ffos 网关与应用侧鉴权共同约束）。
var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

// upgradeWS 把请求升级为 WebSocket 连接。
// 成功时返回连接与 true；失败时返回 nil 与 false。
// gorilla/websocket 在升级失败（如缺少 Upgrade 头）时会自行向客户端写出
// 合适的 HTTP 错误响应，因此这里不再重复写错误信封，避免破坏响应。
func upgradeWS(w http.ResponseWriter, r *http.Request) (*websocket.Conn, bool) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return nil, false
	}
	return conn, true
}

// wsWriter 串行化对单个 WebSocket 连接的所有写操作与关闭操作。
// gorilla/websocket 不支持并发写，日志/终端处理器可能同时有流读取协程
// 与控制消息处理协程写帧，因此统一通过 wsWriter 加互斥锁写入。
type wsWriter struct {
	// mu 保护 conn 上的写操作与关闭操作。
	mu sync.Mutex
	// conn 是底层 WebSocket 连接。
	conn *websocket.Conn
}

// newWSWriter 为连接创建串行化写入器。
func newWSWriter(conn *websocket.Conn) *wsWriter {
	return &wsWriter{conn: conn}
}

// writeJSON 把 v 序列化为 JSON 文本帧写入连接。
func (w *wsWriter) writeJSON(v any) error {
	if w == nil || w.conn == nil {
		return errors.New("websocket writer unavailable")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.conn.WriteJSON(v)
}

// close 发送正常关闭帧并关闭底层连接。
// gorilla/websocket 的 WriteControl 与 Close 可与其它写操作并发调用：
// 关闭帧最多等待 1 秒获取写锁，随后直接关闭底层连接以唤醒阻塞的读写方。
func (w *wsWriter) close() {
	if w == nil || w.conn == nil {
		return
	}
	_ = w.conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""),
		time.Now().Add(time.Second),
	)
	_ = w.conn.Close()
}

// wsDockerError 把 Docker 调用错误映射为 WebSocket 错误帧使用的 code/message。
// 与 HTTP 层 dockerError 的映射保持一致，但不会写出 HTTP 响应。
func wsDockerError(err error) (code, message string) {
	var httpErr *DockerHTTPError
	if errors.As(err, &httpErr) {
		msg := strings.TrimSpace(httpErr.Message)
		switch httpErr.StatusCode {
		case http.StatusNotFound:
			return "NOT_FOUND", fallbackMessage(msg, "not found")
		case http.StatusBadRequest:
			return "BAD_REQUEST", fallbackMessage(msg, "bad request")
		case http.StatusConflict, http.StatusNotModified:
			return "CONFLICT", fallbackMessage(msg, "conflict")
		default:
			return "DOCKER_ERROR", fallbackMessage(msg, "docker request failed")
		}
	}
	if isDockerUnavailable(err) {
		return "DOCKER_UNAVAILABLE", "docker daemon unavailable"
	}
	return "DOCKER_ERROR", "docker request failed"
}
