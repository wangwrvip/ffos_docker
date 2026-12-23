package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// decodeErrorEnvelope 解码统一错误信封 {"error":{"code","message"}}。
func decodeErrorEnvelope(t *testing.T, body []byte) (string, string) {
	t.Helper()
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v (body=%q)", err, string(body))
	}
	return envelope.Error.Code, envelope.Error.Message
}

// TestRequireAdmin 验证管理员鉴权中间件的各种头组合：
// 无头/缺角色/缺用户名 → 401 AUTH_REQUIRED；非管理员角色 → 403 FORBIDDEN；管理员 → 放行并写入用户名。
func TestRequireAdmin(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := userFromContext(r.Context()); got != "admin" {
			t.Errorf("userFromContext() = %q, want admin", got)
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := requireAdmin(next)

	cases := []struct {
		name       string
		headers    map[string]string
		wantStatus int
		wantCode   string
	}{
		{name: "无任何身份头", headers: nil, wantStatus: http.StatusUnauthorized, wantCode: "AUTH_REQUIRED"},
		{name: "普通用户", headers: map[string]string{"X-Ffos-User": "alice", "X-Ffos-Role": "user"}, wantStatus: http.StatusForbidden, wantCode: "FORBIDDEN"},
		{name: "仅角色为 user", headers: map[string]string{"X-Ffos-Role": "user"}, wantStatus: http.StatusForbidden, wantCode: "FORBIDDEN"},
		{name: "有角色缺用户名", headers: map[string]string{"X-Ffos-Role": "admin"}, wantStatus: http.StatusUnauthorized, wantCode: "AUTH_REQUIRED"},
		{name: "伪造用户名无角色", headers: map[string]string{"X-Ffos-User": "admin"}, wantStatus: http.StatusUnauthorized, wantCode: "AUTH_REQUIRED"},
		{name: "管理员", headers: map[string]string{"X-Ffos-User": "admin", "X-Ffos-Role": "admin"}, wantStatus: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/system/info", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantCode != "" {
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != tc.wantCode {
					t.Fatalf("error code = %q, want %q", code, tc.wantCode)
				}
				if msg == "" {
					t.Fatal("error message must not be empty")
				}
			}
		})
	}
}

// TestStaticSPAFallbackAndSubpath 验证静态资源托管：
// 根路径、静态子路径与未知前端路由的回退行为，/api 未知路由不回退 HTML，路径穿越不能读取 uiDir 外文件。
func TestStaticSPAFallbackAndSubpath(t *testing.T) {
	parent := t.TempDir()
	uiDir := filepath.Join(parent, "ui")
	if err := os.MkdirAll(filepath.Join(uiDir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html>index-page</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "assets", "x.js"), []byte("console.log('asset')"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 在 uiDir 外放一个秘密文件，用于验证路径穿越不会读取越界文件。
	if err := os.WriteFile(filepath.Join(parent, "secret.txt"), []byte("TOP-SECRET-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}

	app := NewApp(&fakeDockerAPI{}, t.TempDir(), uiDir)
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	get := func(rawURL string) (*http.Response, string) {
		t.Helper()
		resp, err := srv.Client().Get(rawURL)
		if err != nil {
			t.Fatalf("GET %s error = %v", rawURL, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body of %s: %v", rawURL, err)
		}
		return resp, string(body)
	}

	// 根路径返回 index.html。
	resp, body := get(srv.URL + "/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "index-page") {
		t.Fatalf("GET / = %d %q, want 200 index-page", resp.StatusCode, body)
	}

	// 静态子路径返回对应文件。
	resp, body = get(srv.URL + "/assets/x.js")
	if resp.StatusCode != http.StatusOK || body != "console.log('asset')" {
		t.Fatalf("GET /assets/x.js = %d %q, want asset content", resp.StatusCode, body)
	}

	// 未知前端路由回退到 index.html（支持 hash/SPA 路由）。
	resp, body = get(srv.URL + "/containers")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "index-page") {
		t.Fatalf("GET /containers = %d %q, want 200 index-page fallback", resp.StatusCode, body)
	}

	// /api/ 下未知路由必须返回 JSON 404，不回退 HTML。
	resp, body = get(srv.URL + "/api/unknown")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /api/unknown status = %d, want 404", resp.StatusCode)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/unknown Content-Type = %q, want application/json", resp.Header.Get("Content-Type"))
	}
	if code, _ := decodeErrorEnvelope(t, []byte(body)); code != "NOT_FOUND" {
		t.Fatalf("GET /api/unknown code = %q, want NOT_FOUND", code)
	}
	if strings.Contains(body, "index-page") {
		t.Fatalf("GET /api/unknown must not fall back to HTML: %q", body)
	}

	// 含 .. 的路径不能读取 uiDir 外文件。
	for _, p := range []string{
		srv.URL + "/../secret.txt",
		srv.URL + "/..%2fsecret.txt",
		srv.URL + "/assets/../../secret.txt",
	} {
		resp, body = get(p)
		if strings.Contains(body, "TOP-SECRET-TOKEN") {
			t.Fatalf("GET %s leaked outside file", p)
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404", p, resp.StatusCode)
		}
	}

	// ui/index.html 缺失时回退失败返回 404 JSON。
	emptyUI := t.TempDir()
	emptyApp := NewApp(&fakeDockerAPI{}, t.TempDir(), emptyUI)
	emptySrv := httptest.NewServer(emptyApp.Handler())
	defer emptySrv.Close()
	emptyResp, err := emptySrv.Client().Get(emptySrv.URL + "/containers")
	if err != nil {
		t.Fatal(err)
	}
	defer emptyResp.Body.Close()
	emptyBody, err := io.ReadAll(emptyResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if emptyResp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing index status = %d, want 404", emptyResp.StatusCode)
	}
	if code, _ := decodeErrorEnvelope(t, emptyBody); code != "NOT_FOUND" {
		t.Fatalf("missing index code = %q, want NOT_FOUND", code)
	}
}

// TestDecodeJSONLimitsAndUnknownFields 验证 decodeJSON 的严格解码行为：
// 拒绝未知字段、尾随内容与超过 1 MiB 的请求体，同时正常解码合法 JSON。
func TestDecodeJSONLimitsAndUnknownFields(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	t.Run("合法请求", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"demo"}`))
		var p payload
		if err := decodeJSON(rec, req, &p); err != nil {
			t.Fatalf("decodeJSON error = %v", err)
		}
		if p.Name != "demo" {
			t.Fatalf("Name = %q, want demo", p.Name)
		}
	})

	t.Run("未知字段", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"demo","extra":1}`))
		var p payload
		if err := decodeJSON(rec, req, &p); err == nil {
			t.Fatal("decodeJSON error = nil, want error for unknown field")
		}
	})

	t.Run("尾随内容", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"demo"} {"name":"again"}`))
		var p payload
		if err := decodeJSON(rec, req, &p); err == nil {
			t.Fatal("decodeJSON error = nil, want error for trailing content")
		}
	})

	t.Run("超过 1 MiB", func(t *testing.T) {
		big := fmt.Sprintf(`{"name":"%s"}`, strings.Repeat("a", (1<<20)+16))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big))
		var p payload
		if err := decodeJSON(rec, req, &p); err == nil {
			t.Fatal("decodeJSON error = nil, want error for oversized body")
		}
	})
}
