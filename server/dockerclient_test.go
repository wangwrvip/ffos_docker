package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeDockerAPI 是测试用的 DockerAPI 实现：
// 既可以通过各方法的回调自定义行为，也可以记录调用请求。
type fakeDockerAPI struct {
	getFunc       func(ctx context.Context, path string, out any) error
	postFunc      func(ctx context.Context, path string, body any, out any) error
	deleteFunc    func(ctx context.Context, path string, out any) error
	streamFunc    func(ctx context.Context, method, path string, body any) (*http.Response, error)
	apiVersion    string
	apiVersionErr error
}

// Get 实现 DockerAPI.Get；未注入回调时返回错误，避免测试静默通过。
func (f *fakeDockerAPI) Get(ctx context.Context, path string, out any) error {
	if f.getFunc != nil {
		return f.getFunc(ctx, path, out)
	}
	return errors.New("unexpected Get call")
}

// Post 实现 DockerAPI.Post；未注入回调时返回错误。
func (f *fakeDockerAPI) Post(ctx context.Context, path string, body any, out any) error {
	if f.postFunc != nil {
		return f.postFunc(ctx, path, body, out)
	}
	return errors.New("unexpected Post call")
}

// Delete 实现 DockerAPI.Delete；未注入回调时返回错误。
func (f *fakeDockerAPI) Delete(ctx context.Context, path string, out any) error {
	if f.deleteFunc != nil {
		return f.deleteFunc(ctx, path, out)
	}
	return errors.New("unexpected Delete call")
}

// Stream 实现 DockerAPI.Stream；未注入回调时返回错误。
func (f *fakeDockerAPI) Stream(ctx context.Context, method, path string, body any) (*http.Response, error) {
	if f.streamFunc != nil {
		return f.streamFunc(ctx, method, path, body)
	}
	return nil, errors.New("unexpected Stream call")
}

// ApiVersion 实现 DockerAPI.ApiVersion；默认协商版本为 1.51。
func (f *fakeDockerAPI) ApiVersion(ctx context.Context) (string, error) {
	if f.apiVersionErr != nil {
		return "", f.apiVersionErr
	}
	if f.apiVersion == "" {
		return "1.51", nil
	}
	return f.apiVersion, nil
}

// TestDockerClientNegotiatesVersionAndBuildsRequest 验证 DockerClient 会先通过
// /_ping 的 API-Version 响应头协商 API 版本，并在后续请求中加上 /v1.51 前缀。
func TestDockerClientNegotiatesVersionAndBuildsRequest(t *testing.T) {
	var (
		pingRequests atomic.Int32
		infoRequests atomic.Int32
		mu           sync.Mutex
		paths        []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/_ping":
			pingRequests.Add(1)
			w.Header().Set("API-Version", "1.51")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
		case "/v1.51/info":
			infoRequests.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ServerVersion":"29.1.3"}`))
		default:
			t.Errorf("unexpected request path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newDockerClientWithBaseURL(srv.URL, srv.Client())
	var out struct {
		ServerVersion string `json:"ServerVersion"`
	}
	if err := client.Get(context.Background(), "/info", &out); err != nil {
		t.Fatalf("Get(/info) error = %v", err)
	}
	if out.ServerVersion != "29.1.3" {
		t.Fatalf("ServerVersion = %q, want 29.1.3", out.ServerVersion)
	}
	if pingRequests.Load() != 1 {
		t.Fatalf("ping requests = %d, want 1", pingRequests.Load())
	}
	if infoRequests.Load() != 1 {
		t.Fatalf("info requests = %d, want 1", infoRequests.Load())
	}

	// 第二次请求应复用缓存版本，不再 ping；同时 ApiVersion 返回不带 v 前缀的版本号。
	var second struct {
		ServerVersion string `json:"ServerVersion"`
	}
	if err := client.Get(context.Background(), "/info", &second); err != nil {
		t.Fatalf("second Get(/info) error = %v", err)
	}
	version, err := client.ApiVersion(context.Background())
	if err != nil {
		t.Fatalf("ApiVersion() error = %v", err)
	}
	if version != "1.51" {
		t.Fatalf("ApiVersion() = %q, want 1.51", version)
	}
	if pingRequests.Load() != 1 {
		t.Fatalf("negotiation ping should be cached, ping requests = %d", pingRequests.Load())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 3 {
		t.Fatalf("request paths = %v, want 3 requests", paths)
	}
	if paths[0] != "/_ping" || paths[1] != "/v1.51/info" || paths[2] != "/v1.51/info" {
		t.Fatalf("request paths = %v, want [/_ping /v1.51/info /v1.51/info]", paths)
	}
}

// TestDockerClientPing 验证 Ping 调用不带版本前缀的 /_ping 并返回响应体文本。
func TestDockerClientPing(t *testing.T) {
	var requestedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.Path
		if r.URL.Path != "/_ping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("API-Version", "1.51")
		_, _ = w.Write([]byte("OK\n"))
	}))
	defer srv.Close()

	client := newDockerClientWithBaseURL(srv.URL, srv.Client())
	body, err := client.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if body != "OK" {
		t.Fatalf("Ping() body = %q, want OK", body)
	}
	if requestedPath != "/_ping" {
		t.Fatalf("requested path = %q, want /_ping", requestedPath)
	}
}

// TestDockerClientStream 验证 Stream 会携带 JSON 请求体、返回原始流式响应，
// 并在非 2xx 时返回 *DockerHTTPError。
func TestDockerClientStream(t *testing.T) {
	var (
		gotMethod      string
		gotPath        string
		gotContentType string
		gotBody        string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_ping":
			w.Header().Set("API-Version", "1.51")
			_, _ = w.Write([]byte("OK"))
		case "/v1.51/images/load":
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotContentType = r.Header.Get("Content-Type")
			buf := new(strings.Builder)
			_, _ = io.Copy(buf, r.Body)
			gotBody = buf.String()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("chunk1\nchunk2\n"))
		case "/v1.51/images/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such image"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := newDockerClientWithBaseURL(srv.URL, srv.Client())
	resp, err := client.Stream(context.Background(), http.MethodPost, "/images/load", map[string]string{"x": "y"})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	if string(body) != "chunk1\nchunk2\n" {
		t.Fatalf("stream body = %q, want chunk1\\nchunk2\\n", string(body))
	}
	if gotMethod != http.MethodPost || gotPath != "/v1.51/images/load" {
		t.Fatalf("request = %s %s, want POST /v1.51/images/load", gotMethod, gotPath)
	}
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotBody != `{"x":"y"}` {
		t.Fatalf("request body = %q, want {\"x\":\"y\"}", gotBody)
	}

	resp2, err := client.Stream(context.Background(), http.MethodGet, "/images/missing", nil)
	if err == nil {
		resp2.Body.Close()
		t.Fatal("Stream(non-2xx) error = nil, want DockerHTTPError")
	}
	var httpErr *DockerHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusNotFound || httpErr.Message != "no such image" {
		t.Fatalf("Stream(non-2xx) error = %#v, want 404 DockerHTTPError", err)
	}
}

// TestDockerClientErrorMapping 验证 Docker 非 2xx 响应会转换为 *DockerHTTPError，
// 且 dockerError 能把 Docker 状态码与连接失败映射为统一的 HTTP 错误信封。
func TestDockerClientErrorMapping(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		wantMsg  string
		wantHTTP int
		wantCode string
	}{
		{name: "404", status: http.StatusNotFound, wantMsg: "no such container", wantHTTP: 404, wantCode: "NOT_FOUND"},
		{name: "409", status: http.StatusConflict, wantMsg: "container conflict", wantHTTP: 409, wantCode: "CONFLICT"},
		{name: "400", status: http.StatusBadRequest, wantMsg: "bad parameter", wantHTTP: 400, wantCode: "BAD_REQUEST"},
		{name: "500", status: http.StatusInternalServerError, wantMsg: "daemon exploded", wantHTTP: 502, wantCode: "DOCKER_ERROR"},
		{name: "304", status: http.StatusNotModified, wantMsg: "", wantHTTP: 409, wantCode: "CONFLICT"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/_ping":
					w.Header().Set("API-Version", "1.51")
					_, _ = w.Write([]byte("OK"))
				case "/v1.51/containers/x":
					if tc.wantMsg != "" {
						w.Header().Set("Content-Type", "application/json")
					}
					w.WriteHeader(tc.status)
					if tc.wantMsg != "" {
						_, _ = w.Write([]byte(`{"message":"` + tc.wantMsg + `"}`))
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			client := newDockerClientWithBaseURL(srv.URL, srv.Client())
			var out any
			err := client.Get(context.Background(), "/containers/x", &out)
			if err == nil {
				t.Fatal("Get(/containers/x) error = nil, want DockerHTTPError")
			}
			var httpErr *DockerHTTPError
			if !errors.As(err, &httpErr) {
				t.Fatalf("Get(/containers/x) error type = %T, want *DockerHTTPError (%v)", err, err)
			}
			if httpErr.StatusCode != tc.status {
				t.Fatalf("StatusCode = %d, want %d", httpErr.StatusCode, tc.status)
			}
			if httpErr.Message != tc.wantMsg {
				t.Fatalf("Message = %q, want %q", httpErr.Message, tc.wantMsg)
			}

			// 直接验证 dockerError 对 HTTP 错误的统一映射与错误信封结构。
			rec := httptest.NewRecorder()
			dockerError(rec, err)
			if rec.Code != tc.wantHTTP {
				t.Fatalf("dockerError status = %d, want %d", rec.Code, tc.wantHTTP)
			}
			var envelope struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if decErr := json.Unmarshal(rec.Body.Bytes(), &envelope); decErr != nil {
				t.Fatalf("decode error envelope: %v (body=%q)", decErr, rec.Body.String())
			}
			if envelope.Error.Code != tc.wantCode {
				t.Fatalf("error code = %q, want %q", envelope.Error.Code, tc.wantCode)
			}
			if tc.wantMsg != "" && envelope.Error.Message != tc.wantMsg {
				t.Fatalf("error message = %q, want %q", envelope.Error.Message, tc.wantMsg)
			}
		})
	}

	// 连接被关闭的 URL：DockerClient 返回非 nil 错误，dockerError 映射 503 DOCKER_UNAVAILABLE。
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedClient := closedSrv.Client()
	closedSrv.Close()

	closedDocker := newDockerClientWithBaseURL(closedURL, closedClient)
	var closedOut any
	err := closedDocker.Get(context.Background(), "/info", &closedOut)
	if err == nil {
		t.Fatal("Get on closed server error = nil, want non-nil")
	}
	var httpErr *DockerHTTPError
	if errors.As(err, &httpErr) {
		t.Fatalf("connection error should not be *DockerHTTPError: %+v", httpErr)
	}
	rec := httptest.NewRecorder()
	dockerError(rec, err)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("dockerError status = %d, want 503", rec.Code)
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if decErr := json.Unmarshal(rec.Body.Bytes(), &envelope); decErr != nil {
		t.Fatalf("decode error envelope: %v", decErr)
	}
	if envelope.Error.Code != "DOCKER_UNAVAILABLE" {
		t.Fatalf("error code = %q, want DOCKER_UNAVAILABLE", envelope.Error.Code)
	}
	if envelope.Error.Message == "" {
		t.Fatal("error message must not be empty")
	}
}

// TestSystemInfoHandler 验证 /api/system/info 需要管理员身份，并把 Docker /info
// 与协商到的 API 版本映射成前端约定字段。
func TestSystemInfoHandler(t *testing.T) {
	const infoJSON = `{
		"ServerVersion": "29.1.3",
		"OSType": "linux",
		"Architecture": "x86_64",
		"DockerRootDir": "/var/lib/docker",
		"Driver": "overlay2",
		"Containers": 3,
		"ContainersRunning": 2,
		"Images": 5,
		"RegistryConfig": {"Mirrors": ["https://docker.fnnas.com"]}
	}`
	var requestedPath string
	fake := &fakeDockerAPI{
		apiVersion: "1.51",
		getFunc: func(ctx context.Context, path string, out any) error {
			requestedPath = path
			if path != "/info" {
				return fmt.Errorf("unexpected path %q", path)
			}
			return json.Unmarshal([]byte(infoJSON), out)
		},
	}
	app := NewApp(fake, t.TempDir(), t.TempDir())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	// 未带管理员身份头时应被拒绝。
	unauthResp, err := srv.Client().Get(srv.URL + "/api/system/info")
	if err != nil {
		t.Fatalf("unauth request error = %v", err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauthResp.StatusCode)
	}

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/system/info", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Ffos-User", "admin")
	req.Header.Set("X-Ffos-Role", "admin")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		DockerVersion     string   `json:"dockerVersion"`
		APIVersion        string   `json:"apiVersion"`
		OS                string   `json:"os"`
		Arch              string   `json:"arch"`
		RootDir           string   `json:"rootDir"`
		StorageDriver     string   `json:"storageDriver"`
		Containers        int      `json:"containers"`
		ContainersRunning int      `json:"containersRunning"`
		Images            int      `json:"images"`
		RegistryMirrors   []string `json:"registryMirrors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if requestedPath != "/info" {
		t.Fatalf("requested Docker path = %q, want /info", requestedPath)
	}
	if body.DockerVersion != "29.1.3" || body.APIVersion != "1.51" ||
		body.OS != "linux" || body.Arch != "x86_64" ||
		body.RootDir != "/var/lib/docker" || body.StorageDriver != "overlay2" ||
		body.Containers != 3 || body.ContainersRunning != 2 || body.Images != 5 {
		t.Fatalf("unexpected system info body: %+v", body)
	}
	if len(body.RegistryMirrors) != 1 || body.RegistryMirrors[0] != "https://docker.fnnas.com" {
		t.Fatalf("registryMirrors = %v, want [https://docker.fnnas.com]", body.RegistryMirrors)
	}
}
