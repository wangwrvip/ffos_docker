package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
)

// defaultPort 是本地直接运行且未设置 FFOS_APP_SOCKET/FFOS_APP_PORT 时的默认端口。
const defaultPort = "18090"

// newHandler 构建服务应用的 HTTP 处理器：
// /api/hello 返回收到的 ffos 模拟身份头与路径；其余路径从 uiDir 提供静态资源。
// 参数 uiDir 为前端目录（相对应用工作目录）；返回 http.Handler。
func newHandler(uiDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/hello", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"message": "hello from ffos app",
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"userId":  r.Header.Get("X-Ffos-User-Id"),
			"user":    r.Header.Get("X-Ffos-User"),
			"role":    r.Header.Get("X-Ffos-Role"),
			"appId":   r.Header.Get("X-Ffos-App-Id"),
			"prefix":  r.Header.Get("X-Forwarded-Prefix"),
		})
	})
	mux.Handle("/", http.FileServer(http.Dir(uiDir)))
	return mux
}

// main 根据 ffos 注入的环境变量监听 Unix socket 或 127.0.0.1 端口并启动 HTTP 服务。
func main() {
	handler := newHandler(filepath.Join(".", "ui"))
	var (
		ln  net.Listener
		err error
	)
	if socket := os.Getenv("FFOS_APP_SOCKET"); socket != "" {
		_ = os.MkdirAll(filepath.Dir(socket), 0o755)
		_ = os.Remove(socket)
		ln, err = net.Listen("unix", socket)
	} else {
		port := os.Getenv("FFOS_APP_PORT")
		if port == "" {
			port = defaultPort
		}
		ln, err = net.Listen("tcp", "127.0.0.1:"+port)
	}
	if err != nil {
		log.Fatalf("listen failed: %v", err)
	}
	log.Printf("ffos app listening on %s", ln.Addr())
	if err := http.Serve(ln, handler); err != nil {
		log.Fatalf("serve failed: %v", err)
	}
}
