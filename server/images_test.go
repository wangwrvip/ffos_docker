package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// wsImageFrame 是镜像拉取 WebSocket 测试中用于解码服务端帧的结构。
type wsImageFrame struct {
	// Type 为 progress/done/error。
	Type string `json:"type"`
	// Status 是 Docker 进度事件的状态文本。
	Status string `json:"status"`
	// ID 是进度事件对应的层 id。
	ID string `json:"id"`
	// Progress 是 Docker 返回的进度条文本。
	Progress string `json:"progress"`
	// Current 是当前进度值；消息未携带时为 nil。
	Current *int64 `json:"current"`
	// Total 是总进度值；消息未携带时为 nil。
	Total *int64 `json:"total"`
	// Code 是错误帧的错误码。
	Code string `json:"code"`
	// Message 是错误帧的错误信息。
	Message string `json:"message"`
}

// readImageFrames 读取拉取 WS 消息直到收到终态帧（done/error），返回全部帧。
func readImageFrames(t *testing.T, conn *websocket.Conn, timeout time.Duration) []wsImageFrame {
	t.Helper()
	var frames []wsImageFrame
	for {
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatalf("set read deadline: %v", err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read image websocket message: %v", err)
		}
		var frame wsImageFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatalf("decode image message %q: %v", data, err)
		}
		frames = append(frames, frame)
		if frame.Type == "done" || frame.Type == "error" {
			return frames
		}
	}
}

// assertPullConnectionClosed 断言服务端在发送终态帧后主动关闭了 WebSocket 连接。
func assertPullConnectionClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("connection still open after terminal frame")
	}
}

// TestListImages 验证 GET /api/images：
//   - 调用 Docker GET /images/json；
//   - 映射 id/repoTags/repoDigests/size/created/containers；
//   - 缺失的 repoTags/repoDigests 归一化为空数组而不是 null。
func TestListImages(t *testing.T) {
	fixture := `[
		{
			"Id": "sha256:aaa",
			"RepoTags": ["nginx:latest"],
			"RepoDigests": ["nginx@sha256:111"],
			"Size": 142000000,
			"Created": 1700000000,
			"Containers": 3
		},
		{
			"Id": "sha256:bbb",
			"RepoTags": null,
			"RepoDigests": null,
			"Size": 2048,
			"Created": 1700000100,
			"Containers": 0
		}
	]`

	docker := &recordingDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			if path != "/images/json" {
				return errors.New("unexpected path: " + path)
			}
			return decodeFixture(out, fixture)
		},
	}
	app := NewApp(docker, "", "")
	rec := serveAdmin(t, app, http.MethodGet, "/api/images", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	calls := docker.snapshotCalls()
	if len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Path != "/images/json" {
		t.Fatalf("docker calls = %+v, want single GET /images/json", calls)
	}

	var got []struct {
		ID          string   `json:"id"`
		RepoTags    []string `json:"repoTags"`
		RepoDigests []string `json:"repoDigests"`
		Size        int64    `json:"size"`
		Created     int64    `json:"created"`
		Containers  int64    `json:"containers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode image list: %v (body=%q)", err, rec.Body.String())
	}
	if len(got) != 2 {
		t.Fatalf("len(images) = %d, want 2", len(got))
	}
	first := got[0]
	if first.ID != "sha256:aaa" || first.Size != 142000000 || first.Created != 1700000000 || first.Containers != 3 {
		t.Fatalf("first image basic fields = %+v", first)
	}
	if len(first.RepoTags) != 1 || first.RepoTags[0] != "nginx:latest" {
		t.Fatalf("first repoTags = %+v", first.RepoTags)
	}
	if len(first.RepoDigests) != 1 || first.RepoDigests[0] != "nginx@sha256:111" {
		t.Fatalf("first repoDigests = %+v", first.RepoDigests)
	}
	second := got[1]
	if second.ID != "sha256:bbb" || second.Size != 2048 || second.Created != 1700000100 || second.Containers != 0 {
		t.Fatalf("second image basic fields = %+v", second)
	}
	if second.RepoTags == nil || len(second.RepoTags) != 0 {
		t.Fatalf("second repoTags = %#v, want []", second.RepoTags)
	}
	if second.RepoDigests == nil || len(second.RepoDigests) != 0 {
		t.Fatalf("second repoDigests = %#v, want []", second.RepoDigests)
	}
}

// TestImagePullWSUsesDockerCreateAndStreamsProgress 验证镜像拉取 WS：
//   - 使用 POST 调用 Docker /images/create；
//   - 无 tag 默认 latest、指定 tag 透传、digest 引用不带 tag；
//   - 把 Docker 进度行归一化为 progress 帧并在 EOF 发 done；
//   - Docker error 事件映射为 error 帧后关闭连接。
func TestImagePullWSUsesDockerCreateAndStreamsProgress(t *testing.T) {
	// newPullServer 创建只注入 Stream 行为的拉取测试服务器。
	newPullServer := func(t *testing.T, streamFunc func(ctx context.Context, method, path string, body any) (*http.Response, error)) *httptest.Server {
		t.Helper()
		docker := &fakeDockerAPI{streamFunc: streamFunc}
		app := NewApp(docker, t.TempDir(), t.TempDir())
		srv := httptest.NewServer(app.Handler())
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("无tag默认latest并推送进度", func(t *testing.T) {
		var (
			mu           sync.Mutex
			streamMethod string
			streamPath   string
			streamBody   any
			hasBody      bool
		)
		payload := strings.Join([]string{
			`{"status":"Downloading","id":"abc","progress":"[==>   ]","progressDetail":{"current":10,"total":20}}`,
			`{"status":"Pull complete","id":"abc"}`,
		}, "\n") + "\n"
		srv := newPullServer(t, func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			mu.Lock()
			streamMethod, streamPath, streamBody, hasBody = method, path, body, body != nil
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}, nil
		})

		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image=nginx")
		frames := readImageFrames(t, conn, 2*time.Second)
		assertPullConnectionClosed(t, conn)

		if len(frames) != 3 {
			t.Fatalf("frames = %+v, want 2 progress + 1 done", frames)
		}
		if frames[0].Type != "progress" || frames[0].Status != "Downloading" || frames[0].ID != "abc" {
			t.Fatalf("frames[0] = %+v", frames[0])
		}
		if frames[0].Progress != "[==>   ]" || frames[0].Current == nil || *frames[0].Current != 10 || frames[0].Total == nil || *frames[0].Total != 20 {
			t.Fatalf("frames[0] progress details = %+v", frames[0])
		}
		if frames[1].Type != "progress" || frames[1].Status != "Pull complete" || frames[1].ID != "abc" {
			t.Fatalf("frames[1] = %+v", frames[1])
		}
		if frames[1].Current != nil || frames[1].Total != nil {
			t.Fatalf("frames[1] should not include current/total: %+v", frames[1])
		}
		if frames[2].Type != "done" {
			t.Fatalf("frames[2] = %+v, want done", frames[2])
		}

		mu.Lock()
		gotMethod, gotPath, gotHasBody := streamMethod, streamPath, hasBody
		mu.Unlock()
		if gotMethod != http.MethodPost {
			t.Fatalf("stream method = %q, want POST", gotMethod)
		}
		if gotPath != "/images/create?fromImage=nginx&tag=latest" {
			t.Fatalf("stream path = %q, want /images/create?fromImage=nginx&tag=latest", gotPath)
		}
		if gotHasBody {
			t.Fatalf("stream body must be nil, got %#v", streamBody)
		}
	})

	t.Run("指定tag", func(t *testing.T) {
		var (
			mu   sync.Mutex
			path string
		)
		srv := newPullServer(t, func(ctx context.Context, method, gotPath string, body any) (*http.Response, error) {
			mu.Lock()
			path = gotPath
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image="+url.QueryEscape("nginx:1.25"))
		frames := readImageFrames(t, conn, 2*time.Second)
		if len(frames) != 1 || frames[0].Type != "done" {
			t.Fatalf("frames = %+v, want single done", frames)
		}
		mu.Lock()
		gotPath := path
		mu.Unlock()
		if gotPath != "/images/create?fromImage=nginx&tag=1.25" {
			t.Fatalf("stream path = %q, want /images/create?fromImage=nginx&tag=1.25", gotPath)
		}
	})

	t.Run("大写标签", func(t *testing.T) {
		var (
			mu   sync.Mutex
			path string
		)
		srv := newPullServer(t, func(ctx context.Context, method, gotPath string, body any) (*http.Response, error) {
			mu.Lock()
			path = gotPath
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image="+url.QueryEscape("nginx:Latest"))
		frames := readImageFrames(t, conn, 2*time.Second)
		if len(frames) != 1 || frames[0].Type != "done" {
			t.Fatalf("frames = %+v, want single done", frames)
		}
		mu.Lock()
		gotPath := path
		mu.Unlock()
		if gotPath != "/images/create?fromImage=nginx&tag=Latest" {
			t.Fatalf("stream path = %q, want /images/create?fromImage=nginx&tag=Latest", gotPath)
		}
	})

	t.Run("digest引用不带tag", func(t *testing.T) {
		var (
			mu   sync.Mutex
			path string
		)
		srv := newPullServer(t, func(ctx context.Context, method, gotPath string, body any) (*http.Response, error) {
			mu.Lock()
			path = gotPath
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		const ref = "nginx@sha256:abcdef"
		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image="+url.QueryEscape(ref))
		frames := readImageFrames(t, conn, 2*time.Second)
		if len(frames) != 1 || frames[0].Type != "done" {
			t.Fatalf("frames = %+v, want single done", frames)
		}
		mu.Lock()
		gotPath := path
		mu.Unlock()
		if gotPath != "/images/create?fromImage=nginx%40sha256%3Aabcdef" {
			t.Fatalf("stream path = %q, want /images/create?fromImage=nginx%%40sha256%%3Aabcdef", gotPath)
		}
		if strings.Contains(gotPath, "tag=") {
			t.Fatalf("digest pull path must not include tag: %q", gotPath)
		}
	})

	t.Run("Docker错误事件发送error帧并关闭", func(t *testing.T) {
		payload := `{"error":"pull access denied for nope","errorDetail":{"message":"pull access denied for nope"}}` + "\n"
		srv := newPullServer(t, func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload))}, nil
		})
		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image=nope")
		frames := readImageFrames(t, conn, 2*time.Second)
		assertPullConnectionClosed(t, conn)
		if len(frames) != 1 || frames[0].Type != "error" {
			t.Fatalf("frames = %+v, want single error frame", frames)
		}
		if frames[0].Code != "DOCKER_ERROR" || frames[0].Message != "pull access denied for nope" {
			t.Fatalf("error frame = %+v", frames[0])
		}
	})

	t.Run("Stream打开失败发送error帧", func(t *testing.T) {
		srv := newPullServer(t, func(ctx context.Context, method, path string, body any) (*http.Response, error) {
			return nil, &DockerHTTPError{StatusCode: http.StatusNotFound, Message: "No such image: nope"}
		})
		conn := dialAdminWS(t, srv.URL, "/api/images/pull?image=nope")
		frames := readImageFrames(t, conn, 2*time.Second)
		assertPullConnectionClosed(t, conn)
		if len(frames) != 1 || frames[0].Type != "error" {
			t.Fatalf("frames = %+v, want single error frame", frames)
		}
		if frames[0].Code != "NOT_FOUND" || frames[0].Message != "No such image: nope" {
			t.Fatalf("error frame = %+v", frames[0])
		}
	})
}

// TestImagePullWSInvalidRef 验证非法镜像引用在 WebSocket 升级前即返回 400 BAD_REQUEST，
// 且不会调用 Docker Stream。
func TestImagePullWSInvalidRef(t *testing.T) {
	cases := []struct {
		name   string
		target string
	}{
		{name: "缺少image参数", target: "/api/images/pull"},
		{name: "image为空", target: "/api/images/pull?image="},
		{name: "含空格", target: "/api/images/pull?image=" + url.QueryEscape("nginx latest")},
		{name: "含非法字符", target: "/api/images/pull?image=" + url.QueryEscape("nginx$latest")},
		{name: "以连字符开头", target: "/api/images/pull?image=" + url.QueryEscape("-nginx")},
		{name: "超过512字节", target: "/api/images/pull?image=" + strings.Repeat("a", 513)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docker := &recordingDockerAPI{}
			app := NewApp(docker, "", "")
			rec := serveAdmin(t, app, http.MethodGet, tc.target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
			}
			code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
			if code != "BAD_REQUEST" {
				t.Fatalf("error code = %q, want BAD_REQUEST", code)
			}
			if msg == "" {
				t.Fatal("error message must not be empty")
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("docker must not be called: %+v", calls)
			}
		})
	}
}

// TestImageRemoveAndPrune 验证镜像删除与清理接口：
//   - remove 严格解码请求体并校验引用，DELETE 路径正确转义且始终携带 force；
//   - prune 按 all 构造 dangling filters 并返回 spaceReclaimed；
//   - 非法请求返回 400 且不调用 Docker。
func TestImageRemoveAndPrune(t *testing.T) {
	t.Run("删除镜像", func(t *testing.T) {
		cases := []struct {
			name     string
			body     string
			wantPath string
		}{
			{
				name:     "强制删除带tag引用",
				body:     `{"id":"nginx:latest","force":true}`,
				wantPath: "/images/nginx%3Alatest?force=1",
			},
			{
				name:     "默认不强制删除镜像ID",
				body:     `{"id":"sha256:abc"}`,
				wantPath: "/images/sha256%3Aabc?force=0",
			},
			{
				name:     "删除带大写标签的仓库引用",
				body:     `{"id":"myrepo/nginx:Latest","force":true}`,
				wantPath: "/images/myrepo%2Fnginx%3ALatest?force=1",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				docker := &recordingDockerAPI{
					deleteFunc: func(ctx context.Context, path string, out any) error { return nil },
				}
				app := NewApp(docker, "", "")
				rec := serveAdmin(t, app, http.MethodPost, "/api/images/remove", tc.body)
				if rec.Code != http.StatusNoContent {
					t.Fatalf("status = %d, want 204 (body=%q)", rec.Code, rec.Body.String())
				}
				if rec.Body.Len() != 0 {
					t.Fatalf("body = %q, want empty", rec.Body.String())
				}
				calls := docker.snapshotCalls()
				if len(calls) != 1 {
					t.Fatalf("calls = %+v, want 1", calls)
				}
				if calls[0].Method != http.MethodDelete || calls[0].Path != tc.wantPath {
					t.Fatalf("call = %s %s, want DELETE %s", calls[0].Method, calls[0].Path, tc.wantPath)
				}
			})
		}
	})

	t.Run("非法删除请求返回400且不调用Docker", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "id为空", body: `{"id":""}`},
			{name: "id含空格", body: `{"id":"bad image"}`},
			{name: "id含非法字符", body: `{"id":"nginx;rm"}`},
			{name: "id超过512字节", body: `{"id":"` + strings.Repeat("a", 513) + `"}`},
			{name: "未知字段", body: `{"id":"nginx","unknown":true}`},
			{name: "非法JSON", body: `{`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				docker := &recordingDockerAPI{}
				app := NewApp(docker, "", "")
				rec := serveAdmin(t, app, http.MethodPost, "/api/images/remove", tc.body)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
				}
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != "BAD_REQUEST" || msg == "" {
					t.Fatalf("error = %q %q, want BAD_REQUEST with message", code, msg)
				}
				if calls := docker.snapshotCalls(); len(calls) != 0 {
					t.Fatalf("docker must not be called: %+v", calls)
				}
			})
		}
	})

	t.Run("清理镜像", func(t *testing.T) {
		cases := []struct {
			name       string
			body       string
			wantFilter string
		}{
			{name: "全部清理", body: `{"all":true}`, wantFilter: `{"dangling":["false"]}`},
			{name: "仅悬空镜像", body: `{"all":false}`, wantFilter: `{"dangling":["true"]}`},
			{name: "省略all默认仅悬空", body: `{}`, wantFilter: `{"dangling":["true"]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var (
					mu           sync.Mutex
					postPath     string
					postBody     any
					postBodySeen bool
				)
				docker := &recordingDockerAPI{
					postFunc: func(ctx context.Context, path string, body any, out any) error {
						mu.Lock()
						postPath, postBody, postBodySeen = path, body, body != nil
						mu.Unlock()
						return decodeFixture(out, `{"SpaceReclaimed":4096}`)
					},
				}
				app := NewApp(docker, "", "")
				rec := serveAdmin(t, app, http.MethodPost, "/api/images/prune", tc.body)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
				}
				var resp struct {
					SpaceReclaimed int64 `json:"spaceReclaimed"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatalf("decode prune response: %v (body=%q)", err, rec.Body.String())
				}
				if resp.SpaceReclaimed != 4096 {
					t.Fatalf("spaceReclaimed = %d, want 4096", resp.SpaceReclaimed)
				}

				mu.Lock()
				gotPath, gotHasBody := postPath, postBodySeen
				mu.Unlock()
				parsed, err := url.Parse(gotPath)
				if err != nil {
					t.Fatalf("parse prune path %q: %v", gotPath, err)
				}
				if parsed.Path != "/images/prune" {
					t.Fatalf("prune path = %q, want /images/prune", parsed.Path)
				}
				if gotFilter := parsed.Query().Get("filters"); gotFilter != tc.wantFilter {
					t.Fatalf("filters = %q, want %q (path=%q)", gotFilter, tc.wantFilter, gotPath)
				}
				if gotHasBody {
					t.Fatalf("Post body must be nil, got %#v", postBody)
				}
			})
		}
	})

	t.Run("非法清理请求返回400且不调用Docker", func(t *testing.T) {
		for _, body := range []string{``, `{`, `{"all":true,"unknown":1}`} {
			docker := &recordingDockerAPI{}
			app := NewApp(docker, "", "")
			rec := serveAdmin(t, app, http.MethodPost, "/api/images/prune", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body %q status = %d, want 400 (body=%q)", body, rec.Code, rec.Body.String())
			}
			code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
			if code != "BAD_REQUEST" {
				t.Fatalf("body %q error code = %q, want BAD_REQUEST", body, code)
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("body %q docker must not be called: %+v", body, calls)
			}
		}
	})
}

// TestInspectImageDefaults 验证 GET /api/images/inspect：
//   - 按镜像 id/引用调用 Docker GET /images/{ref}/json；
//   - 归一化 Id/RepoTags，并把 Config.ExposedPorts 转为按端口/协议排序的数组；
//   - 非法/缺失 id 返回 400 且不调用 Docker；无暴露端口返回空数组；非管理员返回 401。
func TestInspectImageDefaults(t *testing.T) {
	t.Run("返回排序后的默认暴露端口", func(t *testing.T) {
		fixture := `{
			"Id": "sha256:aaa",
			"RepoTags": ["nginx:alpine"],
			"Config": {
				"ExposedPorts": {
					"443/tcp": {},
					"80/tcp": {},
					"53/udp": {},
					"bad/tcp": {},
					"70000/tcp": {},
					"443/tcp/extra": {}
				}
			}
		}`
		docker := &recordingDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				if path != "/images/nginx%3Aalpine/json" {
					return errors.New("unexpected path: " + path)
				}
				return decodeFixture(out, fixture)
			},
		}
		app := NewApp(docker, "", "")
		rec := serveAdmin(t, app, http.MethodGet, "/api/images/inspect?id="+url.QueryEscape("nginx:alpine"), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var got struct {
			ID           string   `json:"id"`
			RepoTags     []string `json:"repoTags"`
			ExposedPorts []struct {
				Port     int    `json:"port"`
				Protocol string `json:"protocol"`
			} `json:"exposedPorts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode inspect response: %v (body=%q)", err, rec.Body.String())
		}
		if got.ID != "sha256:aaa" || len(got.RepoTags) != 1 || got.RepoTags[0] != "nginx:alpine" {
			t.Fatalf("inspect basic fields = %+v", got)
		}
		if len(got.ExposedPorts) != 3 {
			t.Fatalf("exposedPorts = %+v, want 3", got.ExposedPorts)
		}
		want := []struct {
			Port     int
			Protocol string
		}{{53, "udp"}, {80, "tcp"}, {443, "tcp"}}
		for i := range want {
			if got.ExposedPorts[i].Port != want[i].Port || got.ExposedPorts[i].Protocol != want[i].Protocol {
				t.Fatalf("exposedPorts[%d] = %+v, want %+v", i, got.ExposedPorts[i], want[i])
			}
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Path != "/images/nginx%3Aalpine/json" {
			t.Fatalf("docker calls = %+v, want single GET /images/nginx%%3Aalpine/json", calls)
		}
	})

	t.Run("无暴露端口返回空数组", func(t *testing.T) {
		docker := &recordingDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				if path != "/images/sha256%3Aaaa/json" {
					return errors.New("unexpected path: " + path)
				}
				return decodeFixture(out, `{"Id":"sha256:aaa","RepoTags":null,"Config":{"ExposedPorts":null}}`)
			},
		}
		app := NewApp(docker, "", "")
		rec := serveAdmin(t, app, http.MethodGet, "/api/images/inspect?id=sha256%3Aaaa", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var got struct {
			RepoTags     []string          `json:"repoTags"`
			ExposedPorts []json.RawMessage `json:"exposedPorts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode inspect response: %v", err)
		}
		if got.RepoTags == nil || len(got.RepoTags) != 0 {
			t.Fatalf("repoTags = %#v, want []", got.RepoTags)
		}
		if got.ExposedPorts == nil || len(got.ExposedPorts) != 0 {
			t.Fatalf("exposedPorts = %#v, want []", got.ExposedPorts)
		}
	})

	t.Run("非法参数与未授权", func(t *testing.T) {
		for _, target := range []string{
			"/api/images/inspect",
			"/api/images/inspect?id=",
			"/api/images/inspect?id=bad%20ref",
			"/api/images/inspect?id=" + url.QueryEscape("nginx$latest"),
		} {
			docker := &recordingDockerAPI{}
			app := NewApp(docker, "", "")
			rec := serveAdmin(t, app, http.MethodGet, target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400 (body=%q)", target, rec.Code, rec.Body.String())
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("%s must not call docker: %+v", target, calls)
			}
		}
		docker := &recordingDockerAPI{}
		app := NewApp(docker, "", "")
		req := httptest.NewRequest(http.MethodGet, "/api/images/inspect?id=nginx", nil)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth status = %d, want 401 (body=%q)", rec.Code, rec.Body.String())
		}
	})
}
