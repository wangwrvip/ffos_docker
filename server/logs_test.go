package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// wsLogTestMessage 是日志 WebSocket 测试中用于解码服务端帧的结构。
type wsLogTestMessage struct {
	Type    string `json:"type"`
	Stream  string `json:"stream"`
	Text    string `json:"text"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// adminHeaders 返回模拟 ffos 网关注入的管理员身份头。
func adminHeaders() http.Header {
	header := http.Header{}
	header.Set("X-Ffos-User", "admin")
	header.Set("X-Ffos-Role", "admin")
	return header
}

// wsURLFor 把 httptest 的 http:// 地址转换为 ws:// 地址。
func wsURLFor(serverURL, path string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http") + path
}

// dialAdminWS 以管理员身份连接 WebSocket，并在测试结束时自动关闭。
func dialAdminWS(t *testing.T, serverURL, path string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(wsURLFor(serverURL, path), adminHeaders())
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("dial websocket %s: %v", path, err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
	})
	return conn
}

// dialWSWithOrigin 以管理员身份并携带指定 Origin 发起 WebSocket 握手。
// origin 为空时不设置 Origin 头，模拟非浏览器/CLI 客户端。
func dialWSWithOrigin(serverURL, path, origin string) (*websocket.Conn, *http.Response, error) {
	header := adminHeaders()
	if origin != "" {
		header.Set("Origin", origin)
	}
	return websocket.DefaultDialer.Dial(wsURLFor(serverURL, path), header)
}

// TestWebSocketOriginCheck 验证 WebSocket 升级的同源 Origin 防御：
//   - Origin 与请求 Host 相同允许升级；
//   - 缺少 Origin（非浏览器客户端）允许升级；
//   - 跨 Host 或格式非法的 Origin 在升级前返回 403，且不打开 Docker 日志流、不附加 exec。
func TestWebSocketOriginCheck(t *testing.T) {
	// newLogsServer 创建带假 DockerAPI 的日志测试服务器，并返回 Stream 调用计数。
	newLogsServer := func(t *testing.T) (*httptest.Server, *atomic.Int32) {
		t.Helper()
		var streamCalls atomic.Int32
		docker := &fakeDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				return decodeFixture(out, `{"Config":{"Tty":false}}`)
			},
			streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
				streamCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(muxFrame(1, []byte("hello\n")))),
				}, nil
			},
		}
		app := NewApp(docker, t.TempDir(), t.TempDir())
		srv := httptest.NewServer(app.Handler())
		t.Cleanup(srv.Close)
		return srv, &streamCalls
	}

	t.Run("same-host origin allowed", func(t *testing.T) {
		srv, _ := newLogsServer(t)
		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/containers/c1/logs?follow=1", srv.URL)
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("same-host origin dial error = %v", err)
		}
		defer conn.Close()
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 1 || logs[0].Text != "hello" {
			t.Fatalf("logs = %+v, want one hello line", logs)
		}
	})

	t.Run("missing origin allowed", func(t *testing.T) {
		srv, _ := newLogsServer(t)
		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/containers/c1/logs?follow=1", "")
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			t.Fatalf("missing origin dial error = %v", err)
		}
		defer conn.Close()
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 1 || logs[0].Text != "hello" {
			t.Fatalf("logs = %+v, want one hello line", logs)
		}
	})

	t.Run("cross-host origin rejected", func(t *testing.T) {
		srv, streamCalls := newLogsServer(t)
		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/containers/c1/logs", "http://evil.example")
		if err == nil {
			_ = conn.Close()
			t.Fatal("cross-host origin dial unexpectedly succeeded")
		}
		if resp == nil {
			t.Fatalf("cross-host origin dial: missing HTTP response: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-host origin status = %d, want 403", resp.StatusCode)
		}
		if calls := streamCalls.Load(); calls != 0 {
			t.Fatalf("Docker Stream called %d times for rejected origin, want 0", calls)
		}
	})

	t.Run("malformed origin rejected", func(t *testing.T) {
		srv, streamCalls := newLogsServer(t)
		for _, origin := range []string{"://bad", "http://[::1", "null"} {
			t.Run(origin, func(t *testing.T) {
				conn, resp, err := dialWSWithOrigin(srv.URL, "/api/containers/c1/logs", origin)
				if err == nil {
					_ = conn.Close()
					t.Fatalf("malformed origin %q dial unexpectedly succeeded", origin)
				}
				if resp == nil {
					t.Fatalf("malformed origin %q: missing HTTP response: %v", origin, err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("malformed origin %q status = %d, want 403", origin, resp.StatusCode)
				}
			})
		}
		if calls := streamCalls.Load(); calls != 0 {
			t.Fatalf("Docker Stream called %d times for malformed origins, want 0", calls)
		}
	})

	t.Run("cross-host origin rejected before exec attach", func(t *testing.T) {
		execAPI := &fakeExecAPI{
			attachFunc: func(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
				t.Errorf("ExecAttach should not be called for rejected origin (execID=%q)", execID)
				return nil, errors.New("unexpected attach")
			},
		}
		app := NewApp(&fakeDockerAPI{}, t.TempDir(), t.TempDir(), WithExecAPI(execAPI))
		app.execRegistry.Add(ExecSession{
			ExecID:      "e1",
			ContainerID: "c1",
			Owner:       "admin",
			TTY:         true,
		})
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/exec/e1", "http://evil.example")
		if err == nil {
			_ = conn.Close()
			t.Fatal("cross-host exec dial unexpectedly succeeded")
		}
		if resp == nil {
			t.Fatalf("cross-host exec dial: missing HTTP response: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-host exec status = %d, want 403", resp.StatusCode)
		}
		execAPI.mu.Lock()
		attachCalls := execAPI.attachCalls
		execAPI.mu.Unlock()
		if attachCalls != 0 {
			t.Fatalf("ExecAttach called %d times for rejected origin, want 0", attachCalls)
		}
		if _, ok := app.execRegistry.Get("e1"); !ok {
			t.Fatal("exec session should remain after rejected upgrade")
		}
	})
}

// muxFrame 构造一条 Docker 8 字节多路复用帧：首字节为流类型，后 4 字节为大端长度。
func muxFrame(stream byte, payload []byte) []byte {
	frame := make([]byte, 8+len(payload))
	frame[0] = stream
	frame[4] = byte(len(payload) >> 24)
	frame[5] = byte(len(payload) >> 16)
	frame[6] = byte(len(payload) >> 8)
	frame[7] = byte(len(payload))
	copy(frame[8:], payload)
	return frame
}

// readLogFrames 读取日志 WS 消息直到收到 end 或出错，返回所有 log 消息。
func readLogFrames(t *testing.T, conn *websocket.Conn, timeout time.Duration) []wsLogTestMessage {
	t.Helper()
	var logs []wsLogTestMessage
	for {
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read log websocket message: %v", err)
		}
		var msg wsLogTestMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("decode log message %q: %v", data, err)
		}
		switch msg.Type {
		case "log":
			logs = append(logs, msg)
		case "end":
			return logs
		default:
			t.Fatalf("unexpected log message: %s", data)
		}
	}
}

// TestLogsWSStreamsLines 验证普通（非 TTY）日志流：
//   - 解析 8 字节多路复用头并正确区分 stdout/stderr；
//   - 每行推送一条 log 消息，最后发送 end；
//   - Docker 日志路径携带 follow/tail/stdout/stderr/timestamps 查询参数；
//   - WS 退出时取消传给 Stream 的 context。
func TestLogsWSStreamsLines(t *testing.T) {
	var (
		mu           sync.Mutex
		getPaths     []string
		streamMethod string
		streamPath   string
		streamCtxCh  = make(chan context.Context, 1)
	)

	payload := bytes.Join([][]byte{
		muxFrame(1, []byte("line one\n")),
		muxFrame(2, []byte("oops\n")),
		muxFrame(1, []byte("line two\n")),
	}, nil)

	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			mu.Lock()
			getPaths = append(getPaths, path)
			mu.Unlock()
			if path != "/containers/c1/json" {
				return fmt.Errorf("unexpected get path %q", path)
			}
			return decodeFixture(out, `{"Config":{"Tty":false}}`)
		},
		streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			mu.Lock()
			streamMethod = method
			streamPath = path
			mu.Unlock()
			streamCtxCh <- ctx
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(payload))}, nil
		},
	}

	app := NewApp(docker, t.TempDir(), t.TempDir())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	conn := dialAdminWS(t, srv.URL, "/api/containers/c1/logs?follow=1&tail=10")
	logs := readLogFrames(t, conn, 2*time.Second)

	if len(logs) != 3 {
		t.Fatalf("log message count = %d, want 3: %+v", len(logs), logs)
	}
	wantLogs := []struct {
		stream string
		text   string
	}{
		{"stdout", "line one"},
		{"stderr", "oops"},
		{"stdout", "line two"},
	}
	for i, want := range wantLogs {
		if logs[i].Stream != want.stream || logs[i].Text != want.text {
			t.Fatalf("log[%d] = {%q,%q}, want {%q,%q}", i, logs[i].Stream, logs[i].Text, want.stream, want.text)
		}
	}

	mu.Lock()
	gotMethod, gotPath := streamMethod, streamPath
	gotGetPaths := append([]string(nil), getPaths...)
	mu.Unlock()

	if gotMethod != http.MethodGet {
		t.Fatalf("stream method = %q, want GET", gotMethod)
	}
	parsed, err := url.Parse(gotPath)
	if err != nil {
		t.Fatalf("parse stream path %q: %v", gotPath, err)
	}
	if parsed.Path != "/containers/c1/logs" {
		t.Fatalf("stream path = %q, want /containers/c1/logs", parsed.Path)
	}
	query := parsed.Query()
	for key, want := range map[string]string{
		"follow":     "1",
		"tail":       "10",
		"stdout":     "1",
		"stderr":     "1",
		"timestamps": "0",
	} {
		if got := query.Get(key); got != want {
			t.Fatalf("stream query %s = %q, want %q (path=%q)", key, got, want, gotPath)
		}
	}
	if len(gotGetPaths) == 0 || gotGetPaths[0] != "/containers/c1/json" {
		t.Fatalf("inspect get paths = %v, want /containers/c1/json", gotGetPaths)
	}

	// 关闭客户端后服务端应取消日志流 context（容忍 goroutine 调度延迟）。
	streamCtx := <-streamCtxCh
	if err := conn.Close(); err != nil {
		t.Fatalf("close websocket: %v", err)
	}
	select {
	case <-streamCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stream context was not canceled after websocket close")
	}
}

// failingReadCloser 模拟 Docker 日志响应体读取失败。
type failingReadCloser struct {
	err error
}

// Read 始终返回预设错误。
func (f *failingReadCloser) Read(p []byte) (int, error) {
	return 0, f.err
}

// Close 无额外动作。
func (f *failingReadCloser) Close() error {
	return nil
}

// TestLogsWSExitsProperlyOnDaemonError 验证 Docker 日志流建立失败或读取失败时，
// 客户端能收到 error（或 end）帧，并且连接在超时时间内关闭，不会挂死。
func TestLogsWSExitsProperlyOnDaemonError(t *testing.T) {
	cases := []struct {
		name       string
		streamFunc func(ctx context.Context, method, path string, body any) (*http.Response, error)
	}{
		{
			name: "stream open error",
			streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
				return nil, errors.New("daemon connection refused")
			},
		},
		{
			name: "stream body read error",
			streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &failingReadCloser{err: errors.New("connection reset")},
				}, nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docker := &fakeDockerAPI{
				getFunc: func(ctx context.Context, path string, out any) error {
					return decodeFixture(out, `{"Config":{"Tty":false}}`)
				},
				streamFunc: tc.streamFunc,
			}
			app := NewApp(docker, t.TempDir(), t.TempDir())
			srv := httptest.NewServer(app.Handler())
			defer srv.Close()

			conn := dialAdminWS(t, srv.URL, "/api/containers/c1/logs?follow=1")
			start := time.Now()

			// 读到 error/end 或连接关闭为止，必须在上限内结束。
			var terminal wsLogTestMessage
			for {
				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				_, data, err := conn.ReadMessage()
				if err != nil {
					break
				}
				var msg wsLogTestMessage
				if err := json.Unmarshal(data, &msg); err != nil {
					t.Fatalf("decode message %q: %v", data, err)
				}
				terminal = msg
				if msg.Type == "error" || msg.Type == "end" {
					break
				}
			}
			if terminal.Type != "error" && terminal.Type != "end" {
				t.Fatalf("terminal message type = %q, want error or end", terminal.Type)
			}
			if terminal.Type == "error" && (terminal.Code == "" || terminal.Message == "") {
				t.Fatalf("error message missing code/message: %+v", terminal)
			}

			// 服务端在发送终态帧后应主动关闭连接。
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, _, err := conn.ReadMessage(); err == nil {
				t.Fatal("connection still open after terminal message")
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("shutdown took %v, want <= 2s", elapsed)
			}
		})
	}
}

// TestLogLineTruncation 验证单行超过 64 KiB 时被截断且 WS 不会挂死。
func TestLogLineTruncation(t *testing.T) {
	longLine := strings.Repeat("a", 70*1024)
	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			return decodeFixture(out, `{"Config":{"Tty":true}}`)
		},
		streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			// TTY 模式为原始字节流；超长行以换行结尾。
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(longLine + "\n")),
			}, nil
		},
	}
	app := NewApp(docker, t.TempDir(), t.TempDir())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	conn := dialAdminWS(t, srv.URL, "/api/containers/c1/logs?follow=1")
	logs := readLogFrames(t, conn, 3*time.Second)
	if len(logs) != 1 {
		t.Fatalf("log message count = %d, want 1", len(logs))
	}
	if len(logs[0].Text) > 65536 {
		t.Fatalf("truncated line length = %d, want <= 65536", len(logs[0].Text))
	}
	if len(logs[0].Text) == 0 {
		t.Fatal("truncated line is empty")
	}
}

// TestLogsTTYRawStream 验证 TTY 容器返回原始文本流时，所有输出都以 stdout 推送。
func TestLogsTTYRawStream(t *testing.T) {
	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			if path != "/containers/c1/json" {
				return fmt.Errorf("unexpected get path %q", path)
			}
			return decodeFixture(out, `{"Config":{"Tty":true}}`)
		},
		streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("first\nsecond\n")),
			}, nil
		},
	}
	app := NewApp(docker, t.TempDir(), t.TempDir())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	conn := dialAdminWS(t, srv.URL, "/api/containers/c1/logs?follow=1")
	logs := readLogFrames(t, conn, 2*time.Second)
	if len(logs) != 2 {
		t.Fatalf("log message count = %d, want 2: %+v", len(logs), logs)
	}
	for i, want := range []string{"first", "second"} {
		if logs[i].Stream != "stdout" || logs[i].Text != want {
			t.Fatalf("log[%d] = {%q,%q}, want {stdout,%q}", i, logs[i].Stream, logs[i].Text, want)
		}
	}
}

// TestLogsQueryValidationAndStdoutZero 验证日志查询参数校验与 stdout=0 的转发：
// 非法 tail/布尔值在升级前返回 400；stdout=0 时 Docker 日志路径仍携带 stdout=0。
func TestLogsQueryValidationAndStdoutZero(t *testing.T) {
	invalidCases := []string{
		"/api/containers/c1/logs?tail=5001",
		"/api/containers/c1/logs?tail=-1",
		"/api/containers/c1/logs?tail=abc",
		"/api/containers/c1/logs?follow=2",
		"/api/containers/-bad/logs",
	}
	for _, target := range invalidCases {
		docker := &fakeDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				t.Fatalf("unexpected Get call for invalid request %s", target)
				return nil
			},
		}
		app := NewApp(docker, t.TempDir(), t.TempDir())
		rec := serveAdmin(t, app, http.MethodGet, target, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400 (body=%q)", target, rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "BAD_REQUEST" {
			t.Fatalf("%s error code = %q, want BAD_REQUEST", target, code)
		}
	}

	var streamPath string
	var mu sync.Mutex
	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			return decodeFixture(out, `{"Config":{"Tty":false}}`)
		},
		streamFunc: func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			mu.Lock()
			streamPath = path
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(muxFrame(2, []byte("stderr only\n")))),
			}, nil
		},
	}
	app := NewApp(docker, t.TempDir(), t.TempDir())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	conn := dialAdminWS(t, srv.URL, "/api/containers/c1/logs?follow=1&stdout=0&stderr=1")
	logs := readLogFrames(t, conn, 2*time.Second)
	if len(logs) != 1 || logs[0].Stream != "stderr" || logs[0].Text != "stderr only" {
		t.Fatalf("logs = %+v, want one stderr line", logs)
	}
	mu.Lock()
	gotPath := streamPath
	mu.Unlock()
	parsed, err := url.Parse(gotPath)
	if err != nil {
		t.Fatalf("parse stream path %q: %v", gotPath, err)
	}
	if got := parsed.Query().Get("stdout"); got != "0" {
		t.Fatalf("stream query stdout = %q, want 0 (path=%q)", got, gotPath)
	}
	if got := parsed.Query().Get("stderr"); got != "1" {
		t.Fatalf("stream query stderr = %q, want 1 (path=%q)", got, gotPath)
	}
}
