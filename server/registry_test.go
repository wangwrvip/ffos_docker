package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRegistryAPI 是测试用的 RegistryAPI 实现，记录调用参数并返回可控结果。
type fakeRegistryAPI struct {
	mu           sync.Mutex
	searchCalls  []registrySearchCall
	tagsCalls    []registryTagsCall
	logoCalls    []string
	searchResult RegistrySearchResult
	searchErr    error
	tagsResult   RegistryTagsResult
	tagsErr      error
	logoResult   RegistryLogo
	logoErr      error
}

// registrySearchCall 记录一次 SearchRepositories 调用参数。
type registrySearchCall struct {
	query    string
	page     int
	pageSize int
}

// registryTagsCall 记录一次 ListTags 调用参数。
type registryTagsCall struct {
	repository string
	page       int
	pageSize   int
}

// SearchRepositories 记录参数并返回预设结果或错误。
func (f *fakeRegistryAPI) SearchRepositories(ctx context.Context, query string, page, pageSize int) (RegistrySearchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchCalls = append(f.searchCalls, registrySearchCall{query: query, page: page, pageSize: pageSize})
	return f.searchResult, f.searchErr
}

// ListTags 记录参数并返回预设结果或错误。
func (f *fakeRegistryAPI) ListTags(ctx context.Context, repository string, page, pageSize int) (RegistryTagsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tagsCalls = append(f.tagsCalls, registryTagsCall{repository: repository, page: page, pageSize: pageSize})
	return f.tagsResult, f.tagsErr
}

// FetchLogo 记录仓库名并返回预设图标或错误。
func (f *fakeRegistryAPI) FetchLogo(ctx context.Context, repository string) (RegistryLogo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logoCalls = append(f.logoCalls, repository)
	return f.logoResult, f.logoErr
}

// snapshotSearchCalls 返回搜索调用快照。
func (f *fakeRegistryAPI) snapshotSearchCalls() []registrySearchCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]registrySearchCall(nil), f.searchCalls...)
}

// snapshotTagsCalls 返回标签调用快照。
func (f *fakeRegistryAPI) snapshotTagsCalls() []registryTagsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]registryTagsCall(nil), f.tagsCalls...)
}

// snapshotLogoCalls 返回图标请求调用快照。
func (f *fakeRegistryAPI) snapshotLogoCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.logoCalls...)
}

// newRegistryTestApp 创建注入假 RegistryAPI 的测试 App。
func newRegistryTestApp(api RegistryAPI) *App {
	return NewApp(&fakeDockerAPI{}, "", "", WithRegistryAPI(api))
}

// TestRegistrySearchHandler 验证 GET /api/registry/search 的参数传递、结果输出与错误映射。
func TestRegistrySearchHandler(t *testing.T) {
	t.Run("正常搜索并透传分页参数", func(t *testing.T) {
		api := &fakeRegistryAPI{
			searchResult: RegistrySearchResult{
				Total:    1,
				Page:     2,
				PageSize: 5,
				Results: []RegistryRepo{{
					Name:             "nginx",
					ShortDescription: "Official build of Nginx.",
					Stars:            10,
					Pulls:            20,
					Official:         true,
				}},
			},
		}
		app := newRegistryTestApp(api)
		rec := serveAdmin(t, app, http.MethodGet, "/api/registry/search?q=nginx&page=2&pageSize=5", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var got RegistrySearchResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v (body=%q)", err, rec.Body.String())
		}
		if got.Total != 1 || got.Page != 2 || got.PageSize != 5 || len(got.Results) != 1 {
			t.Fatalf("response = %+v", got)
		}
		if got.Results[0].Name != "nginx" || !got.Results[0].Official {
			t.Fatalf("result = %+v", got.Results[0])
		}
		calls := api.snapshotSearchCalls()
		if len(calls) != 1 || calls[0].query != "nginx" || calls[0].page != 2 || calls[0].pageSize != 5 {
			t.Fatalf("search calls = %+v", calls)
		}
	})

	t.Run("缺省分页使用默认值", func(t *testing.T) {
		api := &fakeRegistryAPI{searchResult: RegistrySearchResult{Page: 1, PageSize: 20, Results: []RegistryRepo{}}}
		app := newRegistryTestApp(api)
		rec := serveAdmin(t, app, http.MethodGet, "/api/registry/search?q=n%20ginx", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		calls := api.snapshotSearchCalls()
		if len(calls) != 1 || calls[0].query != "n ginx" || calls[0].page != 1 || calls[0].pageSize != 20 {
			t.Fatalf("search calls = %+v", calls)
		}
	})

	t.Run("空关键词返回默认热门列表", func(t *testing.T) {
		for _, target := range []string{"/api/registry/search", "/api/registry/search?q=", "/api/registry/search?q=%20%20"} {
			api := &fakeRegistryAPI{searchResult: RegistrySearchResult{Page: 1, PageSize: 20, Results: []RegistryRepo{}}}
			app := newRegistryTestApp(api)
			rec := serveAdmin(t, app, http.MethodGet, target, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("target %q status = %d, want 200 (body=%q)", target, rec.Code, rec.Body.String())
			}
			calls := api.snapshotSearchCalls()
			if len(calls) != 1 || calls[0].query != "" || calls[0].page != 1 || calls[0].pageSize != 20 {
				t.Fatalf("target %q search calls = %+v", target, calls)
			}
		}
	})

	t.Run("非法查询参数返回400且不调用仓库API", func(t *testing.T) {
		cases := []string{
			"/api/registry/search?q=" + url.QueryEscape(strings.Repeat("a", registryMaxQueryRunes+1)),
			"/api/registry/search?q=nginx%0A",
			"/api/registry/search?q=nginx&page=0",
			"/api/registry/search?q=nginx&page=abc",
			"/api/registry/search?q=nginx&page=1001",
			"/api/registry/search?q=nginx&pageSize=0",
			"/api/registry/search?q=nginx&pageSize=51",
		}
		for _, target := range cases {
			t.Run(target, func(t *testing.T) {
				api := &fakeRegistryAPI{}
				app := newRegistryTestApp(api)
				rec := serveAdmin(t, app, http.MethodGet, target, "")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
				}
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != "BAD_REQUEST" || msg == "" {
					t.Fatalf("error = %q %q", code, msg)
				}
				if calls := api.snapshotSearchCalls(); len(calls) != 0 {
					t.Fatalf("registry must not be called: %+v", calls)
				}
			})
		}
	})

	t.Run("搜索接口要求管理员", func(t *testing.T) {
		api := &fakeRegistryAPI{}
		app := newRegistryTestApp(api)
		cases := []struct {
			name       string
			headers    map[string]string
			wantStatus int
			wantCode   string
		}{
			{name: "无身份头", headers: nil, wantStatus: http.StatusUnauthorized, wantCode: "AUTH_REQUIRED"},
			{name: "普通用户", headers: map[string]string{"X-Ffos-User": "alice", "X-Ffos-Role": "user"}, wantStatus: http.StatusForbidden, wantCode: "FORBIDDEN"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/registry/search?q=nginx", nil)
				for k, v := range tc.headers {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				app.Handler().ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
				}
				code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != tc.wantCode {
					t.Fatalf("code = %q, want %q", code, tc.wantCode)
				}
			})
		}
	})
}

// TestRegistryTagsHandler 验证 GET /api/registry/tags 的参数校验、调用与错误映射。
func TestRegistryTagsHandler(t *testing.T) {
	t.Run("正常获取标签", func(t *testing.T) {
		api := &fakeRegistryAPI{
			tagsResult: RegistryTagsResult{
				Total:    2,
				Page:     1,
				PageSize: 50,
				Results: []RegistryTag{
					{Name: "latest", Size: 123, UpdatedAt: 1700000000, Digest: "sha256:abc"},
					{Name: "1.25", Size: 456, UpdatedAt: 0, Digest: ""},
				},
			},
		}
		app := newRegistryTestApp(api)
		rec := serveAdmin(t, app, http.MethodGet, "/api/registry/tags?repository=nginx&page=1&pageSize=50", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var got RegistryTagsResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode tags response: %v", err)
		}
		if got.Total != 2 || len(got.Results) != 2 || got.Results[0].Name != "latest" || got.Results[0].UpdatedAt != 1700000000 {
			t.Fatalf("tags response = %+v", got)
		}
		calls := api.snapshotTagsCalls()
		if len(calls) != 1 || calls[0].repository != "nginx" || calls[0].page != 1 || calls[0].pageSize != 50 {
			t.Fatalf("tags calls = %+v", calls)
		}
	})

	t.Run("非法仓库或分页返回400", func(t *testing.T) {
		cases := []string{
			"/api/registry/tags",
			"/api/registry/tags?repository=",
			"/api/registry/tags?repository=Nginx",
			"/api/registry/tags?repository=library/nginx/extra",
			"/api/registry/tags?repository=../etc",
			"/api/registry/tags?repository=nginx&page=0",
			"/api/registry/tags?repository=nginx&pageSize=101",
			"/api/registry/tags?repository=" + strings.Repeat("a", 256),
		}
		for _, target := range cases {
			t.Run(target, func(t *testing.T) {
				api := &fakeRegistryAPI{}
				app := newRegistryTestApp(api)
				rec := serveAdmin(t, app, http.MethodGet, target, "")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
				}
				if calls := api.snapshotTagsCalls(); len(calls) != 0 {
					t.Fatalf("registry must not be called: %+v", calls)
				}
			})
		}
	})

	t.Run("错误映射", func(t *testing.T) {
		cases := []struct {
			name       string
			err        error
			wantStatus int
			wantCode   string
		}{
			{name: "上游404", err: &RegistryUpstreamError{StatusCode: http.StatusNotFound}, wantStatus: http.StatusNotFound, wantCode: "NOT_FOUND"},
			{name: "上游429", err: &RegistryUpstreamError{StatusCode: http.StatusTooManyRequests}, wantStatus: http.StatusTooManyRequests, wantCode: "RATE_LIMITED"},
			{name: "上游500", err: &RegistryUpstreamError{StatusCode: http.StatusInternalServerError}, wantStatus: http.StatusBadGateway, wantCode: "REGISTRY_ERROR"},
			{name: "超时", err: context.DeadlineExceeded, wantStatus: http.StatusServiceUnavailable, wantCode: "REGISTRY_UNAVAILABLE"},
			{name: "其他错误", err: errors.New("decode failed"), wantStatus: http.StatusBadGateway, wantCode: "REGISTRY_ERROR"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				api := &fakeRegistryAPI{tagsErr: tc.err}
				app := newRegistryTestApp(api)
				rec := serveAdmin(t, app, http.MethodGet, "/api/registry/tags?repository=nginx", "")
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != tc.wantCode || msg == "" {
					t.Fatalf("error = %q %q, want %q", code, msg, tc.wantCode)
				}
			})
		}
	})
}

// TestRegistryLogoHandler 验证 GET /api/registry/logo 的鉴权、参数校验、图标响应与错误映射。
func TestRegistryLogoHandler(t *testing.T) {
	pngData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	t.Run("返回图标并设置缓存与安全头", func(t *testing.T) {
		api := &fakeRegistryAPI{logoResult: RegistryLogo{Data: pngData, ContentType: "image/png"}}
		app := newRegistryTestApp(api)
		rec := serveAdmin(t, app, http.MethodGet, "/api/registry/logo?repository=nginx", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("Content-Type = %q, want image/png", got)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
			t.Fatalf("Cache-Control = %q", got)
		}
		if string(rec.Body.Bytes()) != string(pngData) {
			t.Fatalf("body = %x, want %x", rec.Body.Bytes(), pngData)
		}
		calls := api.snapshotLogoCalls()
		if len(calls) != 1 || calls[0] != "nginx" {
			t.Fatalf("logo calls = %+v", calls)
		}
	})

	t.Run("非法仓库返回400", func(t *testing.T) {
		for _, target := range []string{
			"/api/registry/logo",
			"/api/registry/logo?repository=",
			"/api/registry/logo?repository=Nginx",
			"/api/registry/logo?repository=../x",
		} {
			api := &fakeRegistryAPI{}
			app := newRegistryTestApp(api)
			rec := serveAdmin(t, app, http.MethodGet, target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("target %q status = %d, want 400", target, rec.Code)
			}
			if calls := api.snapshotLogoCalls(); len(calls) != 0 {
				t.Fatalf("target %q logo must not be called: %+v", target, calls)
			}
		}
	})

	t.Run("图标不存在或类型非法返回404", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			api  *fakeRegistryAPI
		}{
			{name: "未找到", api: &fakeRegistryAPI{logoErr: ErrRegistryLogoNotFound}},
			{name: "SVG拒绝", api: &fakeRegistryAPI{logoResult: RegistryLogo{Data: []byte("<svg/>"), ContentType: "image/svg+xml"}}},
			{name: "空数据", api: &fakeRegistryAPI{logoResult: RegistryLogo{ContentType: "image/png"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				app := newRegistryTestApp(tc.api)
				rec := serveAdmin(t, app, http.MethodGet, "/api/registry/logo?repository=nginx", "")
				if rec.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404 (body=%q)", rec.Code, rec.Body.String())
				}
				code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != "NOT_FOUND" {
					t.Fatalf("code = %q, want NOT_FOUND", code)
				}
			})
		}
	})

	t.Run("上游网络错误映射", func(t *testing.T) {
		cases := []struct {
			err        error
			wantStatus int
			wantCode   string
		}{
			{err: context.DeadlineExceeded, wantStatus: http.StatusServiceUnavailable, wantCode: "REGISTRY_UNAVAILABLE"},
			{err: &RegistryUpstreamError{StatusCode: http.StatusInternalServerError}, wantStatus: http.StatusBadGateway, wantCode: "REGISTRY_ERROR"},
		}
		for _, tc := range cases {
			api := &fakeRegistryAPI{logoErr: tc.err}
			app := newRegistryTestApp(api)
			rec := serveAdmin(t, app, http.MethodGet, "/api/registry/logo?repository=nginx", "")
			if rec.Code != tc.wantStatus {
				t.Fatalf("err %v status = %d, want %d", tc.err, rec.Code, tc.wantStatus)
			}
			code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
			if code != tc.wantCode {
				t.Fatalf("err %v code = %q, want %q", tc.err, code, tc.wantCode)
			}
		}
	})

	t.Run("图标接口要求管理员", func(t *testing.T) {
		api := &fakeRegistryAPI{}
		app := newRegistryTestApp(api)
		req := httptest.NewRequest(http.MethodGet, "/api/registry/logo?repository=nginx", nil)
		req.Header.Set("X-Ffos-User", "alice")
		req.Header.Set("X-Ffos-Role", "user")
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if calls := api.snapshotLogoCalls(); len(calls) != 0 {
			t.Fatalf("logo must not be called: %+v", calls)
		}
	})
}

// TestHubRegistryClientFetchLogo 验证仓库页面图标提取、域名限制、类型校验、缓存与失败路径。
func TestHubRegistryClientFetchLogo(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	var (
		mu       sync.Mutex
		requests []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/_/nginx":
			_, _ = io.WriteString(w, `<html><head><link rel="preload" as="image" href="/img/nginx.png"></head></html>`)
		case "/r/grafana/grafana":
			_, _ = io.WriteString(w, `<html><head><link as="image" rel="preload" href="/img/grafana.png"></head></html>`)
		case "/_/no-logo":
			_, _ = io.WriteString(w, `<html><head><title>no logo</title></head></html>`)
		case "/r/evil/logo":
			_, _ = io.WriteString(w, `<html><head><link rel="preload" as="image" href="https://evil.example.com/x.png"></head></html>`)
		case "/r/svg/logo":
			_, _ = io.WriteString(w, `<html><head><link rel="preload" as="image" href="/img/logo.svg"></head></html>`)
		case "/r/error/logo":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/img/nginx.png", "/img/grafana.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		case "/img/logo.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	client := newHubRegistryClient(upstream.URL+"/v2", upstream.URL, upstream.Client())

	logo, err := client.FetchLogo(context.Background(), "nginx")
	if err != nil {
		t.Fatalf("FetchLogo(nginx) error: %v", err)
	}
	if logo.ContentType != "image/png" || string(logo.Data) != string(png) {
		t.Fatalf("FetchLogo(nginx) = %q %x", logo.ContentType, logo.Data)
	}
	// 第二次调用应命中缓存，不重复请求上游。
	if _, err := client.FetchLogo(context.Background(), "nginx"); err != nil {
		t.Fatalf("cached FetchLogo(nginx) error: %v", err)
	}
	if _, err := client.FetchLogo(context.Background(), "grafana/grafana"); err != nil {
		t.Fatalf("FetchLogo(grafana/grafana) error: %v", err)
	}

	// 无图标、非白名单域名、SVG 类型均应返回 ErrRegistryLogoNotFound，且负缓存避免重复抓取。
	for _, repo := range []string{"no-logo", "evil/logo", "svg/logo"} {
		if _, err := client.FetchLogo(context.Background(), repo); !errors.Is(err, ErrRegistryLogoNotFound) {
			t.Fatalf("FetchLogo(%q) error = %v, want ErrRegistryLogoNotFound", repo, err)
		}
		if _, err := client.FetchLogo(context.Background(), repo); !errors.Is(err, ErrRegistryLogoNotFound) {
			t.Fatalf("cached FetchLogo(%q) error = %v, want ErrRegistryLogoNotFound", repo, err)
		}
	}
	var upstreamErr *RegistryUpstreamError
	if _, err := client.FetchLogo(context.Background(), "error/logo"); !errors.As(err, &upstreamErr) || upstreamErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("FetchLogo(error/logo) error = %v, want RegistryUpstreamError 500", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"/_/nginx", "/img/nginx.png", "/r/grafana/grafana", "/img/grafana.png", "/_/no-logo", "/r/evil/logo", "/r/svg/logo", "/img/logo.svg", "/r/error/logo"}
	if len(requests) != len(want) {
		t.Fatalf("requests = %v, want %v", requests, want)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Fatalf("request[%d] = %q, want %q", i, requests[i], want[i])
		}
	}
}

// TestHubRegistryClientRequestsAndMapping 验证 Docker Hub 客户端请求路径、参数和响应归一化。
func TestHubRegistryClientRequestsAndMapping(t *testing.T) {
	var (
		mu       sync.Mutex
		requests []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/search/repositories/":
			_, _ = io.WriteString(w, `{"count":2,"results":[
				{"repo_name":"nginx","short_description":"Official","star_count":10,"pull_count":20,"is_official":true,"is_automated":false},
				{"repo_name":"user/app","short_description":"App","star_count":3,"pull_count":4,"is_official":false,"is_automated":true}
			]}`)
		case "/v2/repositories/library/nginx/tags":
			_, _ = io.WriteString(w, `{"count":2,"results":[
				{"name":"latest","full_size":123,"last_updated":"2024-01-02T03:04:05.123Z","digest":"sha256:abc"},
				{"name":"bad-date","full_size":456,"last_updated":"not-a-time","digest":""}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	client := NewHubRegistryClient(upstream.URL+"/v2", upstream.Client())

	search, err := client.SearchRepositories(context.Background(), "nginx", 2, 5)
	if err != nil {
		t.Fatalf("SearchRepositories error: %v", err)
	}
	if search.Total != 2 || search.Page != 2 || search.PageSize != 5 || len(search.Results) != 2 {
		t.Fatalf("search result = %+v", search)
	}
	if search.Results[0].Name != "nginx" || !search.Results[0].Official || search.Results[0].Stars != 10 {
		t.Fatalf("first search item = %+v", search.Results[0])
	}
	if search.Results[1].Name != "user/app" || !search.Results[1].Automated {
		t.Fatalf("second search item = %+v", search.Results[1])
	}

	tags, err := client.ListTags(context.Background(), "nginx", 1, 50)
	if err != nil {
		t.Fatalf("ListTags error: %v", err)
	}
	if tags.Total != 2 || len(tags.Results) != 2 {
		t.Fatalf("tags result = %+v", tags)
	}
	if tags.Results[0].Name != "latest" || tags.Results[0].Size != 123 || tags.Results[0].Digest != "sha256:abc" {
		t.Fatalf("first tag = %+v", tags.Results[0])
	}
	wantTime, _ := time.Parse(time.RFC3339Nano, "2024-01-02T03:04:05.123Z")
	if tags.Results[0].UpdatedAt != wantTime.Unix() {
		t.Fatalf("updatedAt = %d, want %d", tags.Results[0].UpdatedAt, wantTime.Unix())
	}
	if tags.Results[1].UpdatedAt != 0 {
		t.Fatalf("bad date updatedAt = %d, want 0", tags.Results[1].UpdatedAt)
	}

	// 非官方仓库应保持 user/app 原路径，不再补 library/。
	_, _ = client.ListTags(context.Background(), "user/app", 1, 50)
	// 空关键词应转成 query=*，沿用 Docker Hub 默认搜索排序（与飞牛一致，不强制按下载量排序）。
	_, _ = client.SearchRepositories(context.Background(), "", 1, 20)
	mu.Lock()
	defer mu.Unlock()
	wantRequests := []string{
		"/v2/search/repositories/?page=2&page_size=5&query=nginx",
		"/v2/repositories/library/nginx/tags?page=1&page_size=50",
		"/v2/repositories/user/app/tags?page=1&page_size=50",
		"/v2/search/repositories/?page=1&page_size=20&query=%2A",
	}
	if len(requests) != len(wantRequests) {
		t.Fatalf("requests = %v, want %v", requests, wantRequests)
	}
	for i, want := range wantRequests {
		if requests[i] != want {
			t.Fatalf("request[%d] = %q, want %q", i, requests[i], want)
		}
	}
}

// TestHubRegistryClientErrors 验证上游错误状态与非 JSON 响应的错误包装。
func TestHubRegistryClientErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/search/repositories/":
			http.Error(w, "not found", http.StatusNotFound)
		default:
			_, _ = io.WriteString(w, `{"count":`)
		}
	}))
	defer upstream.Close()
	client := NewHubRegistryClient(upstream.URL+"/v2", upstream.Client())

	_, err := client.SearchRepositories(context.Background(), "nginx", 1, 20)
	var upstreamErr *RegistryUpstreamError
	if !errors.As(err, &upstreamErr) || upstreamErr.StatusCode != http.StatusNotFound {
		t.Fatalf("search error = %v, want RegistryUpstreamError 404", err)
	}
	if _, err := client.ListTags(context.Background(), "nginx", 1, 50); err == nil {
		t.Fatal("ListTags with malformed JSON must return error")
	}
}

// TestDaemonJSONProxyFunc 验证从 daemon.json 读取代理、no-proxy 匹配与无效配置回退。
func TestDaemonJSONProxyFunc(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.json")
	if err := os.WriteFile(path, []byte(`{
		"proxies": {
			"http-proxy": "http://proxy.internal:8080",
			"https-proxy": "http://secure-proxy.internal:8443",
			"no-proxy": "localhost,127.0.0.1,.internal.example.com"
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	proxy := daemonJSONProxyFunc(path)
	req, _ := http.NewRequest(http.MethodGet, "https://hub.docker.com/v2/search/repositories/", nil)
	got, err := proxy(req)
	if err != nil || got == nil || got.String() != "http://secure-proxy.internal:8443" {
		t.Fatalf("https proxy = %v, %v", got, err)
	}
	httpReq, _ := http.NewRequest(http.MethodGet, "http://hub.docker.com/v2/", nil)
	got, err = proxy(httpReq)
	if err != nil || got == nil || got.String() != "http://proxy.internal:8080" {
		t.Fatalf("http proxy = %v, %v", got, err)
	}
	noProxyReq, _ := http.NewRequest(http.MethodGet, "https://api.internal.example.com/", nil)
	got, err = proxy(noProxyReq)
	if err != nil || got != nil {
		t.Fatalf("no-proxy result = %v, %v, want nil", got, err)
	}

	missing := daemonJSONProxyFunc(filepath.Join(dir, "missing.json"))
	got, err = missing(req)
	if err != nil || got != nil {
		t.Fatalf("missing file proxy = %v, %v, want nil", got, err)
	}

	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte(`{"proxies":{"https-proxy":"ftp://bad"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := daemonJSONProxyFunc(badPath)
	got, err = bad(req)
	if err != nil || got != nil {
		t.Fatalf("invalid scheme proxy = %v, %v, want nil", got, err)
	}
}

// TestRegistryValidationHelpers 验证仓库名、分页与 no-proxy 匹配辅助函数。
func TestRegistryValidationHelpers(t *testing.T) {
	validRepos := []string{"nginx", "library/nginx", "user/my_app-1.0"}
	invalidRepos := []string{"", "Nginx", "user/", "/nginx", "user/a/b", "../x", "a..b/c", strings.Repeat("a", 256)}
	for _, repo := range validRepos {
		if !validRegistryRepository(repo) {
			t.Errorf("validRegistryRepository(%q) = false, want true", repo)
		}
	}
	for _, repo := range invalidRepos {
		if validRegistryRepository(repo) {
			t.Errorf("validRegistryRepository(%q) = true, want false", repo)
		}
	}
	if !matchesNoProxy("hub.docker.com", "*.docker.com,.docker.com") {
		t.Error("matchesNoProxy should match wildcard/suffix")
	}
	if matchesNoProxy("hub.docker.com", "localhost,internal") {
		t.Error("matchesNoProxy matched unrelated host")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/registry/search?q=x&page=3&pageSize=7", nil)
	page, size, err := parseRegistryPagination(req, 20, 50)
	if err != nil || page != 3 || size != 7 {
		t.Fatalf("pagination = %d/%d/%v, want 3/7/nil", page, size, err)
	}
	if _, _, err := parseRegistryPagination(httptest.NewRequest(http.MethodGet, "/?page=x", nil), 20, 50); err == nil {
		t.Fatal("invalid page must return error")
	}
}
