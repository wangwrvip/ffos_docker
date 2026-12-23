package main

import (
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// defaultPort 是未设置 FFOS_APP_SOCKET 且未设置 FFOS_APP_PORT 时的默认 TCP 端口。
	defaultPort = "18090"
	// defaultDockerSocket 是未设置 FFOS_DOCKER_SOCKET 时的默认 Docker Unix socket。
	defaultDockerSocket = "/var/run/docker.sock"
	// defaultUIDir 是前端构建产物相对应用工作目录的默认路径。
	defaultUIDir = "ui"
	// defaultDataDir 是未设置 FFOS_APP_DATA_DIR 时的默认数据目录。
	defaultDataDir = "data"
)

// config 保存应用启动所需的全部环境配置。
type config struct {
	// socketPath 是 FFOS_APP_SOCKET；非空时优先通过 Unix socket 提供服务。
	socketPath string
	// port 是 FFOS_APP_PORT（未设置时为 defaultPort），仅未使用 Unix socket 时生效。
	port string
	// dataDir 是 FFOS_APP_DATA_DIR（未设置时为 defaultDataDir）。
	dataDir string
	// uiDir 是前端静态资源目录。
	uiDir string
	// dockerSocket 是 FFOS_DOCKER_SOCKET（默认 /var/run/docker.sock）。
	dockerSocket string
}

// loadConfig 从进程环境变量读取配置。
func loadConfig() config {
	return loadConfigFromEnv(os.Getenv)
}

// loadConfigFromEnv 使用可注入的 getenv 读取配置，便于单元测试。
// 优先级：FFOS_APP_SOCKET 优先于 FFOS_APP_PORT；未设置端口时默认 127.0.0.1:18090。
func loadConfigFromEnv(getenv func(string) string) config {
	socketPath := strings.TrimSpace(getenv("FFOS_APP_SOCKET"))
	port := strings.TrimSpace(getenv("FFOS_APP_PORT"))
	if port == "" {
		port = defaultPort
	}
	dataDir := strings.TrimSpace(getenv("FFOS_APP_DATA_DIR"))
	if dataDir == "" {
		dataDir = defaultDataDir
	}
	dockerSocket := strings.TrimSpace(getenv("FFOS_DOCKER_SOCKET"))
	if dockerSocket == "" {
		dockerSocket = defaultDockerSocket
	}
	return config{
		socketPath:   socketPath,
		port:         port,
		dataDir:      dataDir,
		uiDir:        defaultUIDir,
		dockerSocket: dockerSocket,
	}
}

// listen 根据配置创建监听器：
//   - 设置了 FFOS_APP_SOCKET 时创建 Unix socket（自动建目录并删除陈旧 socket 文件）；
//   - 否则监听 127.0.0.1:<port>。
func (c config) listen() (net.Listener, error) {
	if c.socketPath != "" {
		if err := os.MkdirAll(filepath.Dir(c.socketPath), 0o755); err != nil {
			return nil, err
		}
		// 删除上次运行残留的 socket 文件；不存在时的错误无需处理。
		_ = os.Remove(c.socketPath)
		return net.Listen("unix", c.socketPath)
	}
	return net.Listen("tcp", "127.0.0.1:"+c.port)
}

// main 组装 Docker 客户端与 App，监听 Unix socket 或本地端口并启动 HTTP 服务。
func main() {
	cfg := loadConfig()
	docker := NewDockerClient(cfg.dockerSocket)
	app := NewApp(docker, cfg.dataDir, cfg.uiDir)

	listener, err := cfg.listen()
	if err != nil {
		log.Fatalf("listen failed: %v", err)
	}
	log.Printf("ffos docker app listening on %s", listener.Addr())
	if err := http.Serve(listener, app.Handler()); err != nil {
		log.Fatalf("serve failed: %v", err)
	}
}
