package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
)

// DockerAPI 抽象应用后端依赖的 Docker Engine API 操作，
// 便于测试注入假实现（Task 6–9 的 fake 可返回固定 ApiVersion "1.51"）。
type DockerAPI interface {
	// Get 发起带版本前缀的 GET 请求，并把 JSON 响应解码到 out（out 可为 nil 表示忽略响应体）。
	Get(ctx context.Context, path string, out any) error
	// Post 发起带版本前缀的 POST 请求（body 序列化为 JSON），并把 JSON 响应解码到 out。
	Post(ctx context.Context, path string, body any, out any) error
	// Delete 发起带版本前缀的 DELETE 请求，并把 JSON 响应解码到 out。
	Delete(ctx context.Context, path string, out any) error
	// Stream 发起带版本前缀的请求并返回原始响应，供日志/拉取等流式接口读取。
	Stream(ctx context.Context, method, path string, body any) (*http.Response, error)
	// ApiVersion 返回协商到的 Docker Engine API 版本（例如 "1.51"）。
	ApiVersion(ctx context.Context) (string, error)
}

// DockerHTTPError 表示 Docker daemon 返回了非 2xx 状态码。
type DockerHTTPError struct {
	// StatusCode 是 Docker Engine API 返回的 HTTP 状态码。
	StatusCode int
	// Message 是 Docker 错误响应体中的 message 字段（没有时为响应体文本）。
	Message string
}

// Error 实现 error 接口，便于日志与调试输出。
func (e *DockerHTTPError) Error() string {
	if e == nil {
		return "docker http error"
	}
	if e.Message != "" {
		return fmt.Sprintf("docker returned status %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("docker returned status %d", e.StatusCode)
}

// DockerClient 通过 Unix socket 或测试用 base URL 访问 Docker Engine API。
type DockerClient struct {
	// socketPath 是 Unix socket 路径（通过 NewDockerClient 构造时有值，测试构造时可为空）。
	socketPath string
	// baseURL 是请求基地址（生产为 http://docker，测试为 httptest 地址）。
	baseURL string
	// hc 是普通 JSON 请求使用的 HTTP 客户端。
	hc *http.Client
	// streamHC 是流式请求（日志/拉取）使用的无超时客户端，复用同一 Transport。
	streamHC *http.Client

	// mu 保护 apiVersion 的读写。
	mu sync.Mutex
	// apiVersion 是缓存的 Docker API 版本（不带 v 前缀，如 "1.51"）。
	apiVersion string
}

// NewDockerClient 创建通过 Unix socket 访问 Docker daemon 的客户端。
func NewDockerClient(socketPath string) *DockerClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &DockerClient{
		socketPath: socketPath,
		baseURL:    "http://docker",
		hc:         &http.Client{Transport: transport},
		streamHC:   &http.Client{Transport: transport},
	}
}

// newDockerClientWithBaseURL 创建指向测试服务器 baseURL 的客户端，
// 供测试验证版本协商与错误映射；hc 为空时使用默认客户端。
func newDockerClientWithBaseURL(baseURL string, hc *http.Client) *DockerClient {
	if hc == nil {
		hc = &http.Client{}
	}
	streamHC := *hc
	// 流式请求不设置整体超时，由 context 控制生命周期。
	streamHC.Timeout = 0
	return &DockerClient{
		baseURL:  strings.TrimRight(baseURL, "/"),
		hc:       hc,
		streamHC: &streamHC,
	}
}

// Ping 调用 Docker 的 GET /_ping（不带版本前缀），返回响应体文本（通常为 "OK"）。
func (c *DockerClient) Ping(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", dockerHTTPErrorFromResponse(resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

// ApiVersion 返回协商到的 Docker Engine API 版本（例如 "1.51"）。
// 首次调用会请求 /_ping 读取 API-Version 响应头并缓存，后续调用直接返回缓存值。
func (c *DockerClient) ApiVersion(ctx context.Context) (string, error) {
	return c.ensureAPIVersion(ctx)
}

// ensureAPIVersion 确保已协商 API 版本并返回（不带 v 前缀）。
func (c *DockerClient) ensureAPIVersion(ctx context.Context) (string, error) {
	c.mu.Lock()
	if c.apiVersion != "" {
		version := c.apiVersion
		c.mu.Unlock()
		return version, nil
	}
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", dockerHTTPErrorFromResponse(resp)
	}
	// 读完并丢弃响应体，便于连接复用。
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	version := strings.TrimSpace(resp.Header.Get("API-Version"))
	if version == "" {
		return "", errors.New("docker ping response missing API-Version header")
	}

	c.mu.Lock()
	if c.apiVersion == "" {
		c.apiVersion = version
	}
	version = c.apiVersion
	c.mu.Unlock()
	return version, nil
}

// apiVersionPrefix 返回请求路径的版本前缀（如 "/v1.51"），需要时先完成版本协商。
func (c *DockerClient) apiVersionPrefix(ctx context.Context) (string, error) {
	version, err := c.ensureAPIVersion(ctx)
	if err != nil {
		return "", err
	}
	return "/v" + version, nil
}

// Get 发起 GET 请求并解码 JSON 响应到 out。
func (c *DockerClient) Get(ctx context.Context, path string, out any) error {
	return c.requestJSON(ctx, c.hc, http.MethodGet, path, nil, out)
}

// Post 发起 POST 请求（body 序列化为 JSON）并解码 JSON 响应到 out。
func (c *DockerClient) Post(ctx context.Context, path string, body any, out any) error {
	return c.requestJSON(ctx, c.hc, http.MethodPost, path, body, out)
}

// Delete 发起 DELETE 请求并解码 JSON 响应到 out。
func (c *DockerClient) Delete(ctx context.Context, path string, out any) error {
	return c.requestJSON(ctx, c.hc, http.MethodDelete, path, nil, out)
}

// Stream 发起流式请求并返回原始响应（调用方负责关闭 Body）。
// 使用无整体超时的 streamHC，由 ctx 控制取消；非 2xx 返回 *DockerHTTPError。
func (c *DockerClient) Stream(ctx context.Context, method, path string, body any) (*http.Response, error) {
	hc := c.streamHC
	if hc == nil {
		hc = c.hc
	}
	return c.do(ctx, hc, method, path, body)
}

// requestJSON 发起请求并解码响应体；out 为 nil 或响应体为空时允许无内容。
func (c *DockerClient) requestJSON(ctx context.Context, hc *http.Client, method, path string, body, out any) error {
	resp, err := c.do(ctx, hc, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode docker response: %w", err)
	}
	return nil
}

// do 构造并发送带 API 版本前缀的请求；非 2xx 响应会读取并关闭响应体后返回 *DockerHTTPError。
func (c *DockerClient) do(ctx context.Context, hc *http.Client, method, path string, body any) (*http.Response, error) {
	prefix, err := c.apiVersionPrefix(ctx)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode docker request body: %w", err)
		}
		reader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+prefix+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		httpErr := dockerHTTPErrorFromResponse(resp)
		_ = resp.Body.Close()
		return nil, httpErr
	}
	return resp, nil
}

// dockerHTTPErrorFromResponse 读取并关闭响应体，构造 *DockerHTTPError。
// 优先解析 Docker 标准错误 JSON 的 message 字段；否则回退为截断的响应体文本。
func dockerHTTPErrorFromResponse(resp *http.Response) *DockerHTTPError {
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	message := ""
	if len(data) > 0 {
		var payload struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &payload); err == nil && payload.Message != "" {
			message = payload.Message
		} else {
			message = strings.TrimSpace(string(data))
			if len(message) > 512 {
				message = message[:512]
			}
		}
	}
	return &DockerHTTPError{StatusCode: resp.StatusCode, Message: message}
}
