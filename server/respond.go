package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
)

// maxRequestBodyBytes 是普通 JSON 请求体的最大字节数（1 MiB）。
const maxRequestBodyBytes = 1 << 20

// errorEnvelope 是统一的 JSON 错误响应信封：{"error":{"code","message"}}。
type errorEnvelope struct {
	Error errorBody `json:"error"`
}

// errorBody 是错误信封中的具体错误信息。
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON 以 JSON 形式写出响应。
// 当 v 为 nil 时只写状态码（用于 204 等无响应体场景）。
func writeJSON(w http.ResponseWriter, status int, v any) {
	if v == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError 写出统一 JSON 错误信封。
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: message}})
}

// decodeJSON 严格解码请求体到 dst：
//   - 请求体上限 1 MiB（超出返回 *http.MaxBytesError）；
//   - 拒绝未知字段（DisallowUnknownFields）；
//   - 拒绝尾随的第二个 JSON 值或多余字符。
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("request body is required")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	// 继续解码一个额外值：如果读到 io.EOF 说明请求体正好结束；否则拒绝。
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain a single JSON value")
		}
		return err
	}
	return nil
}

// dockerError 把 Docker 调用错误统一映射为 JSON 错误响应：
//   - *DockerHTTPError：404→404 NOT_FOUND、400→400 BAD_REQUEST、
//     409/304→409 CONFLICT、其余→502 DOCKER_ERROR；message 使用 Docker 返回的消息；
//   - 连接/网络错误（含 context 取消/超时）→503 DOCKER_UNAVAILABLE；
//   - 其它未知错误→502 DOCKER_ERROR。
func dockerError(w http.ResponseWriter, err error) {
	var httpErr *DockerHTTPError
	if errors.As(err, &httpErr) {
		message := strings.TrimSpace(httpErr.Message)
		switch httpErr.StatusCode {
		case http.StatusNotFound:
			writeError(w, http.StatusNotFound, "NOT_FOUND", fallbackMessage(message, "not found"))
		case http.StatusBadRequest:
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", fallbackMessage(message, "bad request"))
		case http.StatusConflict, http.StatusNotModified:
			writeError(w, http.StatusConflict, "CONFLICT", fallbackMessage(message, "conflict"))
		default:
			writeError(w, http.StatusBadGateway, "DOCKER_ERROR", fallbackMessage(message, "docker request failed"))
		}
		return
	}
	if isDockerUnavailable(err) {
		writeError(w, http.StatusServiceUnavailable, "DOCKER_UNAVAILABLE", "docker daemon unavailable")
		return
	}
	writeError(w, http.StatusBadGateway, "DOCKER_ERROR", "docker request failed")
}

// fallbackMessage 在 Docker 未返回可读消息时使用默认消息，避免响应中泄露内部错误。
func fallbackMessage(message, fallback string) string {
	if message != "" {
		return message
	}
	return fallback
}

// isDockerUnavailable 判断错误是否属于“Docker 连接不可用”类错误
// （网络拨号/读写失败、Unix socket 不存在、context 取消或超时等）。
func isDockerUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ENOENT) || errors.Is(err, net.ErrClosed) {
		return true
	}
	return false
}
