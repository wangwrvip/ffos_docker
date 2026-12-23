package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// resizeCall 记录一次 ExecResize 调用的参数。
type resizeCall struct {
	execID string
	rows   int
	cols   int
}

// fakeExecAPI 是可注入 App 的 ExecAPI 假实现，支持记录调用与自定义行为。
type fakeExecAPI struct {
	// mu 保护 attachCalls 与 resizeCalls 的并发访问。
	mu sync.Mutex
	// attachCalls 记录 ExecAttach 被调用的次数。
	attachCalls int
	// resizeCalls 记录每次 ExecResize 的参数。
	resizeCalls []resizeCall
	// attachFunc 自定义 ExecAttach 行为。
	attachFunc func(ctx context.Context, execID string, tty bool) (*ExecStream, error)
	// resizeFunc 自定义 ExecResize 行为。
	resizeFunc func(ctx context.Context, execID string, rows, cols int) error
}

// ExecAttach 实现 ExecAPI.ExecAttach。
func (f *fakeExecAPI) ExecAttach(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
	f.mu.Lock()
	f.attachCalls++
	f.mu.Unlock()
	if f.attachFunc != nil {
		return f.attachFunc(ctx, execID, tty)
	}
	return nil, errors.New("unexpected ExecAttach call")
}

// ExecResize 实现 ExecAPI.ExecResize。
func (f *fakeExecAPI) ExecResize(ctx context.Context, execID string, rows, cols int) error {
	f.mu.Lock()
	f.resizeCalls = append(f.resizeCalls, resizeCall{execID: execID, rows: rows, cols: cols})
	f.mu.Unlock()
	if f.resizeFunc != nil {
		return f.resizeFunc(ctx, execID, rows, cols)
	}
	return errors.New("unexpected ExecResize call")
}

// TestExecRegistryTTLAndOwner 验证 exec 会话登记表的 TTL 过期、Delete 与字段保存。
func TestExecRegistryTTLAndOwner(t *testing.T) {
	clock := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	registry := newExecRegistry(time.Hour, func() time.Time { return clock })

	registry.Add(ExecSession{
		ExecID:      "e1",
		ContainerID: "c1",
		Owner:       "alice",
		TTY:         true,
		Created:     clock,
	})
	got, ok := registry.Get("e1")
	if !ok {
		t.Fatal("Get(e1) = false, want true immediately after Add")
	}
	if got.ExecID != "e1" || got.ContainerID != "c1" || got.Owner != "alice" || !got.TTY {
		t.Fatalf("Get(e1) = %+v, want stored session fields", got)
	}

	// 未超过 TTL 仍可命中。
	clock = clock.Add(59 * time.Minute)
	if _, ok := registry.Get("e1"); !ok {
		t.Fatal("Get(e1) = false before TTL expiry")
	}

	// 超过 TTL 后 Get 不再命中（并清理该条目）。
	clock = clock.Add(2 * time.Minute)
	if _, ok := registry.Get("e1"); ok {
		t.Fatal("Get(e1) = true after TTL expiry, want false")
	}

	// Delete 生效。
	registry.Add(ExecSession{ExecID: "e2", ContainerID: "c2", Owner: "bob", Created: clock})
	if _, ok := registry.Get("e2"); !ok {
		t.Fatal("Get(e2) = false after Add")
	}
	registry.Delete("e2")
	if _, ok := registry.Get("e2"); ok {
		t.Fatal("Get(e2) = true after Delete, want false")
	}

	// Created 为零值时由 Add 以当前时钟补齐。
	registry.Add(ExecSession{ExecID: "e3", ContainerID: "c3", Owner: "carol"})
	got, ok = registry.Get("e3")
	if !ok {
		t.Fatal("Get(e3) = false after Add with zero Created")
	}
	if !got.Created.Equal(clock) {
		t.Fatalf("e3 Created = %v, want %v", got.Created, clock)
	}
}

// TestExecCreateValidation 验证 POST /api/containers/{id}/exec：
// 非法 cmd/env/请求体在调用 Docker 前返回 400；合法请求转发正确字段、返回 201 并登记会话。
func TestExecCreateValidation(t *testing.T) {
	invalidCases := []struct {
		name   string
		target string
		body   string
	}{
		{"empty cmd", "/api/containers/c1/exec", `{"cmd":[],"tty":true}`},
		{"missing cmd", "/api/containers/c1/exec", `{"tty":true}`},
		{"empty arg", "/api/containers/c1/exec", `{"cmd":["/bin/sh",""],"tty":true}`},
		{"blank arg", "/api/containers/c1/exec", `{"cmd":["/bin/sh","   "],"tty":true}`},
		{"invalid env", "/api/containers/c1/exec", `{"cmd":["/bin/sh"],"env":["NO_EQUALS"]}`},
		{"empty env key", "/api/containers/c1/exec", `{"cmd":["/bin/sh"],"env":["=value"]}`},
		{"invalid container id", "/api/containers/-bad/exec", `{"cmd":["/bin/sh"],"tty":true}`},
		{"invalid json", "/api/containers/c1/exec", `{"cmd":`},
		{"unknown field", "/api/containers/c1/exec", `{"cmd":["/bin/sh"],"extra":1}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			docker := &fakeDockerAPI{
				postFunc: func(ctx context.Context, path string, body any, out any) error {
					t.Fatalf("Docker Post called for invalid request %s", tc.name)
					return nil
				},
			}
			app := NewApp(docker, t.TempDir(), t.TempDir())
			rec := serveAdmin(t, app, http.MethodPost, tc.target, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
			}
			code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
			if code != "BAD_REQUEST" {
				t.Fatalf("error code = %q, want BAD_REQUEST", code)
			}
		})
	}

	var (
		capturedPath string
		capturedBody map[string]any
	)
	docker := &fakeDockerAPI{
		postFunc: func(ctx context.Context, path string, body any, out any) error {
			capturedPath = path
			payload, err := json.Marshal(body)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(payload, &capturedBody); err != nil {
				return err
			}
			return decodeFixture(out, `{"Id":"e1"}`)
		},
	}
	app := NewApp(docker, t.TempDir(), t.TempDir())
	rec := serveAdmin(t, app, http.MethodPost, "/api/containers/c1/exec",
		`{"cmd":["/bin/sh","-i"],"tty":true,"env":["FOO=bar"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body=%q)", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (body=%q)", err, rec.Body.String())
	}
	if resp.ID != "e1" {
		t.Fatalf("response id = %q, want e1", resp.ID)
	}

	if capturedPath != "/containers/c1/exec" {
		t.Fatalf("docker path = %q, want /containers/c1/exec", capturedPath)
	}
	for _, key := range []string{"AttachStdout", "AttachStderr"} {
		if got, ok := capturedBody[key].(bool); !ok || !got {
			t.Fatalf("docker body %s = %v, want true (body=%v)", key, capturedBody[key], capturedBody)
		}
	}
	if got, ok := capturedBody["Tty"].(bool); !ok || !got {
		t.Fatalf("docker body Tty = %v, want true", capturedBody["Tty"])
	}
	cmd, ok := capturedBody["Cmd"].([]any)
	if !ok || len(cmd) != 2 || cmd[0] != "/bin/sh" || cmd[1] != "-i" {
		t.Fatalf("docker body Cmd = %v, want [/bin/sh -i]", capturedBody["Cmd"])
	}
	env, ok := capturedBody["Env"].([]any)
	if !ok || len(env) != 1 || env[0] != "FOO=bar" {
		t.Fatalf("docker body Env = %v, want [FOO=bar]", capturedBody["Env"])
	}

	sess, ok := app.execRegistry.Get("e1")
	if !ok {
		t.Fatal("exec session e1 not registered")
	}
	if sess.ContainerID != "c1" || sess.Owner != "admin" || !sess.TTY {
		t.Fatalf("registered session = %+v, want container c1, owner admin, tty true", sess)
	}
}

// trackingReadWriteCloser 包装 net.Pipe 连接，记录底层读取失败与 Close 调用，
// 便于断言服务端流读取 goroutine 已退出、流已关闭。
type trackingReadWriteCloser struct {
	net.Conn
	readFailedOnce sync.Once
	readFailed     chan struct{}
	closeOnce      sync.Once
	closed         chan struct{}
}

// Read 在底层读返回错误时发出 readFailed 信号。
func (t *trackingReadWriteCloser) Read(p []byte) (int, error) {
	n, err := t.Conn.Read(p)
	if err != nil {
		t.readFailedOnce.Do(func() { close(t.readFailed) })
	}
	return n, err
}

// Close 发出 closed 信号并关闭底层连接。
func (t *trackingReadWriteCloser) Close() error {
	t.closeOnce.Do(func() { close(t.closed) })
	return t.Conn.Close()
}

// TestExecWSBidirectional 验证 exec 终端 WS 的双向转发：
//   - input 帧写入底层 exec 流；
//   - 底层流输出转为 output 帧；
//   - resize 帧调用 ExecResize(rows=24, cols=80)；
//   - 客户端关闭后服务端流/读取 goroutine 退出且注册表删除会话。
func TestExecWSBidirectional(t *testing.T) {
	appConn, clientConn := net.Pipe()
	defer clientConn.Close()

	tracked := &trackingReadWriteCloser{
		Conn:       appConn,
		readFailed: make(chan struct{}),
		closed:     make(chan struct{}),
	}

	attachCh := make(chan bool, 1)
	resizeCh := make(chan resizeCall, 4)
	execAPI := &fakeExecAPI{
		attachFunc: func(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
			attachCh <- tty
			// 故意不设置 reader，验证 ExecStream.Read 会按需初始化 bufio.Reader。
			return &ExecStream{rwc: tracked, tty: true}, nil
		},
		resizeFunc: func(ctx context.Context, execID string, rows, cols int) error {
			resizeCh <- resizeCall{execID: execID, rows: rows, cols: cols}
			return nil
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

	conn := dialAdminWS(t, srv.URL, "/api/exec/e1")

	select {
	case tty := <-attachCh:
		if !tty {
			t.Fatal("ExecAttach tty = false, want true")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ExecAttach was not called")
	}

	// input：客户端发送的数据应出现在 exec 流读端。
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "ls\n"}); err != nil {
		t.Fatalf("send input frame: %v", err)
	}
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 3)
	if _, err := io.ReadFull(clientConn, buf); err != nil {
		t.Fatalf("read exec stream input: %v", err)
	}
	if string(buf) != "ls\n" {
		t.Fatalf("exec stream received %q, want %q", buf, "ls\n")
	}

	// output：exec 流写端的数据应转为 output 帧发给客户端。
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_ = clientConn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := clientConn.Write([]byte("ok\n")); err != nil {
		t.Fatalf("write exec stream output: %v", err)
	}
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read output frame: %v", err)
	}
	var outMsg struct {
		Type   string `json:"type"`
		Stream string `json:"stream"`
		Data   string `json:"data"`
	}
	if err := json.Unmarshal(data, &outMsg); err != nil {
		t.Fatalf("decode output frame %q: %v", data, err)
	}
	if outMsg.Type != "output" || outMsg.Stream != "stdout" || outMsg.Data != "ok\n" {
		t.Fatalf("output frame = %+v, want type output stream stdout data ok\\n", outMsg)
	}

	// resize：客户端发送 cols=80, rows=24，ExecResize 应收到 rows=24, cols=80。
	if err := conn.WriteJSON(map[string]any{"type": "resize", "cols": 80, "rows": 24}); err != nil {
		t.Fatalf("send resize frame: %v", err)
	}
	select {
	case call := <-resizeCh:
		if call.execID != "e1" || call.rows != 24 || call.cols != 80 {
			t.Fatalf("resize call = %+v, want execID=e1 rows=24 cols=80", call)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ExecResize was not called")
	}

	// 关闭客户端：服务端应关闭 exec 流、退出读取 goroutine 并删除注册表会话。
	if err := conn.Close(); err != nil {
		t.Fatalf("close websocket: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := app.execRegistry.Get("e1"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exec session e1 was not removed after websocket close")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-tracked.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("exec stream was not closed")
	}
	select {
	case <-tracked.readFailed:
	case <-time.After(2 * time.Second):
		t.Fatal("exec stream reader goroutine did not exit")
	}
}

// blockingExecRWC 模拟一个 Write 会一直阻塞直到 Close 的 exec 流，
// 用于验证客户端断开时服务端会主动关闭流、释放阻塞中的主循环。
type blockingExecRWC struct {
	// closeOnce 保证 closed 只关闭一次。
	closeOnce sync.Once
	// closed 在 Close 时关闭，用于唤醒阻塞中的 Read/Write。
	closed chan struct{}
	// writeStarted 在首次 Write 开始时关闭，通知测试主循环已进入写操作。
	writeStarted chan struct{}
	// writeOnce 保证 writeStarted 只关闭一次。
	writeOnce sync.Once
}

// newBlockingExecRWC 构造阻塞流测试桩。
func newBlockingExecRWC() *blockingExecRWC {
	return &blockingExecRWC{
		closed:       make(chan struct{}),
		writeStarted: make(chan struct{}),
	}
}

// Read 阻塞直到 Close 后返回 EOF。
func (b *blockingExecRWC) Read(_ []byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}

// Write 发出 writeStarted 信号后阻塞直到 Close，返回关闭错误。
func (b *blockingExecRWC) Write(_ []byte) (int, error) {
	b.writeOnce.Do(func() { close(b.writeStarted) })
	<-b.closed
	return 0, io.ErrClosedPipe
}

// Close 关闭流并唤醒所有阻塞调用；可重复调用。
func (b *blockingExecRWC) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

// TestExecWSClientDisconnectClosesStream 验证客户端在服务端正写入 exec 流时断开：
// 读循环退出会取消上下文并关闭 exec 流，使阻塞中的 stream.Write 退出并被清理，
// 不会让主循环永久卡死或泄漏会话。
func TestExecWSClientDisconnectClosesStream(t *testing.T) {
	rwc := newBlockingExecRWC()
	execAPI := &fakeExecAPI{
		attachFunc: func(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
			return &ExecStream{rwc: rwc, tty: true}, nil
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

	conn := dialAdminWS(t, srv.URL, "/api/exec/e1")
	// 发送 input 让主循环进入 handleExecClientMessage → stream.Write 并阻塞。
	if err := conn.WriteJSON(map[string]any{"type": "input", "data": "stuck"}); err != nil {
		t.Fatalf("send input frame: %v", err)
	}
	select {
	case <-rwc.writeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("stream.Write was not called")
	}

	// 客户端断开：服务端必须关闭 exec 流，解除 Write 阻塞并删除会话。
	if err := conn.Close(); err != nil {
		t.Fatalf("close websocket: %v", err)
	}
	select {
	case <-rwc.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("exec stream was not closed after client disconnect")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, ok := app.execRegistry.Get("e1"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exec session e1 was not removed after client disconnect")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestExecWSRejectsUnknownOrForeignSession 验证附加 exec 会话的访问控制：
// 不存在的会话返回 404 EXEC_NOT_FOUND；其他 owner 的会话返回 403 FORBIDDEN 且不删除会话。
func TestExecWSRejectsUnknownOrForeignSession(t *testing.T) {
	execAPI := &fakeExecAPI{
		attachFunc: func(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
			t.Errorf("ExecAttach should not be called for rejected session %q", execID)
			return nil, errors.New("unexpected attach")
		},
	}
	app := NewApp(&fakeDockerAPI{}, t.TempDir(), t.TempDir(), WithExecAPI(execAPI))
	app.execRegistry.Add(ExecSession{
		ExecID:      "foreign",
		ContainerID: "c1",
		Owner:       "alice",
		TTY:         true,
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	check := func(path string, wantStatus int, wantCode string) {
		t.Helper()
		conn, resp, err := websocket.DefaultDialer.Dial(wsURLFor(srv.URL, path), adminHeaders())
		if err == nil {
			_ = conn.Close()
			t.Fatalf("dial %s unexpectedly succeeded", path)
		}
		if resp == nil {
			t.Fatalf("dial %s: missing HTTP response: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantStatus {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("dial %s status = %d, want %d (body=%q)", path, resp.StatusCode, wantStatus, string(body))
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read error body: %v", err)
		}
		code, _ := decodeErrorEnvelope(t, body)
		if code != wantCode {
			t.Fatalf("dial %s error code = %q, want %q", path, code, wantCode)
		}
	}

	check("/api/exec/missing", http.StatusNotFound, "EXEC_NOT_FOUND")
	check("/api/exec/foreign", http.StatusForbidden, "FORBIDDEN")
	check("/api/exec/-bad", http.StatusBadRequest, "BAD_REQUEST")

	if _, ok := app.execRegistry.Get("foreign"); !ok {
		t.Fatal("foreign session was deleted by rejected attach")
	}
	execAPI.mu.Lock()
	attachCalls := execAPI.attachCalls
	execAPI.mu.Unlock()
	if attachCalls != 0 {
		t.Fatalf("ExecAttach called %d times, want 0", attachCalls)
	}
}

// TestExecWSStreamEOFSendsExit 验证 exec 流正常 EOF 时：
//   - 调用 GET /exec/{id}/json 读取 ExitCode；
//   - 发送带 code 的 exit 帧；
//   - 会话随后被清理。
func TestExecWSStreamEOFSendsExit(t *testing.T) {
	appConn, peer := net.Pipe()
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(3 * time.Second))

	var (
		mu      sync.Mutex
		getPath string
	)
	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			mu.Lock()
			getPath = path
			mu.Unlock()
			return decodeFixture(out, `{"ExitCode":7}`)
		},
	}
	execAPI := &fakeExecAPI{
		attachFunc: func(ctx context.Context, execID string, tty bool) (*ExecStream, error) {
			return &ExecStream{rwc: appConn, tty: false}, nil
		},
	}
	app := NewApp(docker, t.TempDir(), t.TempDir(), WithExecAPI(execAPI))
	app.execRegistry.Add(ExecSession{
		ExecID:      "e1",
		ContainerID: "c1",
		Owner:       "admin",
		TTY:         false,
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	conn := dialAdminWS(t, srv.URL, "/api/exec/e1")

	// 写入一条多路复用 stdout 帧，应收到对应 output 帧。
	if _, err := peer.Write(muxFrame(1, []byte("bye\n"))); err != nil {
		t.Fatalf("write exec output frame: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read output frame: %v", err)
	}
	var outMsg struct {
		Type   string `json:"type"`
		Stream string `json:"stream"`
		Data   string `json:"data"`
	}
	if err := json.Unmarshal(data, &outMsg); err != nil {
		t.Fatalf("decode output frame %q: %v", data, err)
	}
	if outMsg.Type != "output" || outMsg.Stream != "stdout" || outMsg.Data != "bye\n" {
		t.Fatalf("output frame = %+v, want output/stdout/bye\\n", outMsg)
	}

	// 关闭对端模拟 exec 流 EOF，服务端应查询退出码并发送 exit 帧。
	if err := peer.Close(); err != nil {
		t.Fatalf("close peer: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err = conn.ReadMessage()
	if err != nil {
		t.Fatalf("read exit frame: %v", err)
	}
	var exitMsg struct {
		Type string `json:"type"`
		Code *int   `json:"code"`
	}
	if err := json.Unmarshal(data, &exitMsg); err != nil {
		t.Fatalf("decode exit frame %q: %v", data, err)
	}
	if exitMsg.Type != "exit" {
		t.Fatalf("terminal frame type = %q, want exit (%s)", exitMsg.Type, data)
	}
	if exitMsg.Code == nil || *exitMsg.Code != 7 {
		t.Fatalf("exit code = %v, want 7", exitMsg.Code)
	}

	mu.Lock()
	gotGetPath := getPath
	mu.Unlock()
	if gotGetPath != "/exec/e1/json" {
		t.Fatalf("exit inspect path = %q, want /exec/e1/json", gotGetPath)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := app.execRegistry.Get("e1"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("exec session e1 was not removed after stream EOF")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// upgradeRequestRecord 记录假 Docker 服务器收到的 exec start 请求。
type upgradeRequestRecord struct {
	path   string
	host   string
	header http.Header
	body   []byte
}

// TestDockerClientExecAttachUpgrade 验证 DockerClient.ExecAttach：
//   - 先协商 API 版本，再通过原始 TCP 连接发送 POST /v1.51/exec/e1/start；
//   - 请求带 Upgrade: tcp 与 JSON body（Detach=false, Tty=true）；
//   - 收到 101 后返回可读写的 ExecStream。
func TestDockerClientExecAttachUpgrade(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	reqCh := make(chan upgradeRequestRecord, 1)
	var wg sync.WaitGroup
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				switch req.URL.Path {
				case "/_ping":
					_, _ = io.Copy(io.Discard, req.Body)
					_ = req.Body.Close()
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nAPI-Version: 1.51\r\nContent-Length: 2\r\nConnection: close\r\n\r\nOK")
				case "/v1.51/exec/e1/start":
					payload, _ := io.ReadAll(req.Body)
					_ = req.Body.Close()
					reqCh <- upgradeRequestRecord{path: req.URL.Path, host: req.Host, header: req.Header.Clone(), body: payload}
					_, _ = io.WriteString(c, "HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
					// 101 之后按字节原样回显，验证读写流。
					buf := make([]byte, 1024)
					for {
						n, rerr := br.Read(buf)
						if n > 0 {
							if _, werr := c.Write(buf[:n]); werr != nil {
								return
							}
						}
						if rerr != nil {
							return
						}
					}
				default:
					_, _ = io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
				}
			}(conn)
		}
	}()

	client := newDockerClientWithBaseURL("http://"+ln.Addr().String(), nil)
	stream, err := client.ExecAttach(context.Background(), "e1", true)
	if err != nil {
		_ = ln.Close()
		t.Fatalf("ExecAttach error = %v", err)
	}
	if stream == nil {
		t.Fatal("ExecAttach returned nil stream")
	}
	if conn, ok := stream.rwc.(net.Conn); ok {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	}

	select {
	case record := <-reqCh:
		if record.path != "/v1.51/exec/e1/start" {
			t.Fatalf("request path = %q, want /v1.51/exec/e1/start", record.path)
		}
		if got := record.header.Get("Upgrade"); !strings.EqualFold(got, "tcp") {
			t.Fatalf("Upgrade header = %q, want tcp", got)
		}
		if got := record.header.Get("Connection"); !strings.Contains(strings.ToLower(got), "upgrade") {
			t.Fatalf("Connection header = %q, want Upgrade", got)
		}
		if got := record.host; got != "docker" {
			t.Fatalf("Host = %q, want docker", got)
		}
		var body struct {
			Detach bool `json:"Detach"`
			Tty    bool `json:"Tty"`
		}
		if err := json.Unmarshal(record.body, &body); err != nil {
			t.Fatalf("decode exec start body %q: %v", record.body, err)
		}
		if body.Detach || !body.Tty {
			t.Fatalf("exec start body = %+v, want Detach=false Tty=true", body)
		}
	case <-time.After(2 * time.Second):
		_ = stream.Close()
		_ = ln.Close()
		t.Fatal("exec start request not received")
	}

	if _, err := stream.Write([]byte("hello\n")); err != nil {
		t.Fatalf("stream Write: %v", err)
	}
	gotBuf := make([]byte, 6)
	if _, err := io.ReadFull(stream, gotBuf); err != nil {
		t.Fatalf("stream Read: %v", err)
	}
	if string(gotBuf) != "hello\n" {
		t.Fatalf("echoed bytes = %q, want %q", gotBuf, "hello\n")
	}

	if err := stream.Close(); err != nil {
		t.Fatalf("stream Close: %v", err)
	}
	_ = ln.Close()
	select {
	case <-acceptDone:
	case <-time.After(2 * time.Second):
		t.Fatal("accept loop did not exit")
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("server connection goroutines did not exit")
	}
}

// TestDockerClientExecResize 验证 ExecResize 调用带版本前缀的 resize 接口并传递 h/w 参数。
func TestDockerClientExecResize(t *testing.T) {
	type resizeRequest struct {
		method string
		path   string
		query  string
	}
	reqCh := make(chan resizeRequest, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_ping":
			w.Header().Set("API-Version", "1.51")
			_, _ = w.Write([]byte("OK"))
		case "/v1.51/exec/e1/resize":
			reqCh <- resizeRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery}
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newDockerClientWithBaseURL(srv.URL, nil)
	if err := client.ExecResize(context.Background(), "e1", 24, 80); err != nil {
		t.Fatalf("ExecResize error = %v", err)
	}
	select {
	case req := <-reqCh:
		if req.method != http.MethodPost {
			t.Fatalf("resize method = %q, want POST", req.method)
		}
		if req.path != "/v1.51/exec/e1/resize" {
			t.Fatalf("resize path = %q, want /v1.51/exec/e1/resize", req.path)
		}
		if req.query != "h=24&w=80" {
			t.Fatalf("resize query = %q, want h=24&w=80", req.query)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resize request not received")
	}
}

// 编译期断言：确保测试辅助类型满足接口约定。
var _ ExecAPI = (*fakeExecAPI)(nil)
