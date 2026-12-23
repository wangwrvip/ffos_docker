package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// 容器日志 WebSocket 协议帧（服务端→客户端）。

// wsLogLineMessage 是一行日志帧。
type wsLogLineMessage struct {
	// Type 固定为 "log"。
	Type string `json:"type"`
	// Stream 为 "stdout" 或 "stderr"。
	Stream string `json:"stream"`
	// Text 是一行日志文本（不含结尾换行）。
	Text string `json:"text"`
}

// wsLogErrorMessage 是日志流错误帧。
type wsLogErrorMessage struct {
	// Type 固定为 "error"。
	Type string `json:"type"`
	// Code 是与 HTTP 错误映射一致的错误码。
	Code string `json:"code"`
	// Message 是可读错误描述。
	Message string `json:"message"`
}

// wsLogEndMessage 是日志流正常结束帧。
type wsLogEndMessage struct {
	// Type 固定为 "end"。
	Type string `json:"type"`
}

// logsQueryParams 是日志 WS 查询参数解析结果。
type logsQueryParams struct {
	// follow 表示是否持续跟随日志（默认 false）。
	follow bool
	// tail 表示返回末尾行数（0–5000，默认 200）。
	tail int
	// timestamps 表示是否附带时间戳（默认 false）。
	timestamps bool
	// stdout 表示是否包含标准输出（默认 true）。
	stdout bool
	// stderr 表示是否包含标准错误（默认 true）。
	stderr bool
}

// parseLogsQuery 解析并校验 /api/containers/{id}/logs 的查询参数：
//   - tail 为整数，范围 0–5000，默认 200；
//   - follow/timestamps/stdout/stderr 为 0/1（兼容 true/false），默认 0/0/1/1；
//   - 重复参数、空 tail 或非法值返回错误。
func parseLogsQuery(r *http.Request) (logsQueryParams, error) {
	params := logsQueryParams{
		follow:     false,
		tail:       200,
		timestamps: false,
		stdout:     true,
		stderr:     true,
	}
	query := r.URL.Query()

	var err error
	if params.follow, err = parseLogsQueryBool(query, "follow", params.follow); err != nil {
		return logsQueryParams{}, err
	}
	if params.timestamps, err = parseLogsQueryBool(query, "timestamps", params.timestamps); err != nil {
		return logsQueryParams{}, err
	}
	if params.stdout, err = parseLogsQueryBool(query, "stdout", params.stdout); err != nil {
		return logsQueryParams{}, err
	}
	if params.stderr, err = parseLogsQueryBool(query, "stderr", params.stderr); err != nil {
		return logsQueryParams{}, err
	}

	if values, present := query["tail"]; present {
		if len(values) != 1 || values[0] == "" {
			return logsQueryParams{}, fmt.Errorf("invalid tail: must be an integer between 0 and 5000")
		}
		n, convErr := strconv.Atoi(values[0])
		if convErr != nil || n < 0 || n > 5000 {
			return logsQueryParams{}, fmt.Errorf("invalid tail: must be an integer between 0 and 5000")
		}
		params.tail = n
	}
	return params, nil
}

// parseLogsQueryBool 解析单个布尔查询参数，缺省返回 def。
// 仅接受空串/0/1/false/true（大小写不敏感）；重复参数或其它值返回错误。
func parseLogsQueryBool(query url.Values, name string, def bool) (bool, error) {
	values, present := query[name]
	if !present {
		return def, nil
	}
	if len(values) != 1 {
		return false, fmt.Errorf("invalid %s: must be 0 or 1", name)
	}
	switch strings.ToLower(values[0]) {
	case "", "0", "false":
		return false, nil
	case "1", "true":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s: must be 0 or 1", name)
	}
}

// boolBit 把布尔值转为 Docker 查询参数使用的 "1"/"0"。
func boolBit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// buildLogsPath 构造 Docker GET /containers/{id}/logs 的路径与查询串。
// 所有参数都显式传递，确保 stdout=0 等关闭选项不会回退到 Docker 默认值。
func buildLogsPath(id string, params logsQueryParams) string {
	values := url.Values{}
	values.Set("follow", boolBit(params.follow))
	values.Set("stdout", boolBit(params.stdout))
	values.Set("stderr", boolBit(params.stderr))
	values.Set("timestamps", boolBit(params.timestamps))
	values.Set("tail", strconv.Itoa(params.tail))
	return "/containers/" + id + "/logs?" + values.Encode()
}

// handleContainerLogsWS 处理 WS /api/containers/{id}/logs：
// 校验容器 id 与查询参数 → inspect 取 TTY 标志 → 升级 WebSocket →
// 连接 Docker 日志流并解复用/按行推送 log 帧，结束发 end，出错发 error。
func (a *App) handleContainerLogsWS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}
	params, err := parseLogsQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}

	// 在升级前 inspect，以便容器不存在等错误直接作为 HTTP JSON 错误返回；
	// Config.Tty 决定日志流是否需要按 Docker 8 字节多路复用头解复用。
	var inspect struct {
		Config struct {
			Tty bool `json:"Tty"`
		} `json:"Config"`
	}
	if err := a.docker.Get(r.Context(), "/containers/"+id+"/json", &inspect); err != nil {
		dockerError(w, err)
		return
	}

	conn, ok := upgradeWS(w, r)
	if !ok {
		return
	}
	writer := newWSWriter(conn)

	// ctx 随 WebSocket 生命周期取消，用于中止 Docker 日志流。
	ctx, cancel := context.WithCancel(r.Context())
	var (
		// resp 是 Docker 日志流响应；closeStream 需在读取协程与主流程间共享。
		resp *http.Response
		// closeBodyOnce 保证响应体只关闭一次。
		closeBodyOnce sync.Once
		// readDone 在客户端读循环退出后关闭，供清理阶段等待。
		readDone chan struct{}
	)
	// closeStream 取消日志流上下文并关闭 Docker 响应体；可安全重复调用。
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

	logsPath := buildLogsPath(id, params)
	resp, err = a.docker.Stream(ctx, http.MethodGet, logsPath, nil)
	if err != nil {
		// 若错误来自客户端主动关闭导致的取消，则无需再写错误帧。
		if ctx.Err() == nil {
			code, message := wsDockerError(err)
			_ = writer.writeJSON(wsLogErrorMessage{Type: "error", Code: code, Message: message})
		}
		return
	}
	if resp == nil || resp.Body == nil {
		_ = writer.writeJSON(wsLogErrorMessage{
			Type:    "error",
			Code:    "DOCKER_ERROR",
			Message: "docker returned empty log stream",
		})
		return
	}

	// 客户端读循环：收到 {"type":"close"} 或断开时取消并关闭日志流。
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

	splitter := newLineSplitter(func(stream, text string) error {
		return writer.writeJSON(wsLogLineMessage{Type: "log", Stream: stream, Text: text})
	})
	demuxErr := demuxDockerStream(resp.Body, inspect.Config.Tty, func(stream string, data []byte) error {
		return splitter.Feed(stream, data)
	})
	if demuxErr != nil {
		if ctx.Err() != nil {
			return
		}
		code, message := wsDockerError(demuxErr)
		_ = writer.writeJSON(wsLogErrorMessage{Type: "error", Code: code, Message: message})
		return
	}
	if err := splitter.Flush(); err != nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	_ = writer.writeJSON(wsLogEndMessage{Type: "end"})
}
