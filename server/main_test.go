package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestHelloHandler 验证 /api/hello 返回状态码 200 与接入的 ffos 身份头。
func TestHelloHandler(t *testing.T) {
	srv := httptest.NewServer(newHandler(t.TempDir()))
	defer srv.Close()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/hello?x=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Ffos-User", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["user"] != "alice" || body["path"] != "/api/hello" {
		t.Fatalf("body = %+v", body)
	}
}
