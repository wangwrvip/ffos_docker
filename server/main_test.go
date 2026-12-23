package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// clearAppEnv 清空应用启动相关环境变量，保证各测试互不影响。
func clearAppEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"FFOS_APP_SOCKET",
		"FFOS_APP_PORT",
		"FFOS_APP_DATA_DIR",
		"FFOS_DOCKER_SOCKET",
	} {
		t.Setenv(key, "")
	}
}

// TestLoadConfigDefaults 验证未设置环境变量时的默认配置：
// 端口默认 18090、Docker socket 默认 /var/run/docker.sock、数据目录 data、静态目录 ui。
func TestLoadConfigDefaults(t *testing.T) {
	clearAppEnv(t)
	cfg := loadConfig()
	if cfg.socketPath != "" {
		t.Fatalf("socketPath = %q, want empty", cfg.socketPath)
	}
	if cfg.port != "18090" {
		t.Fatalf("port = %q, want 18090", cfg.port)
	}
	if cfg.dataDir != "data" {
		t.Fatalf("dataDir = %q, want data", cfg.dataDir)
	}
	if cfg.uiDir != "ui" {
		t.Fatalf("uiDir = %q, want ui", cfg.uiDir)
	}
	if cfg.dockerSocket != "/var/run/docker.sock" {
		t.Fatalf("dockerSocket = %q, want /var/run/docker.sock", cfg.dockerSocket)
	}
}

// TestLoadConfigEnvOverrides 验证环境变量覆盖默认值且 FFOS_APP_SOCKET 与 FFOS_APP_PORT 都被保留。
func TestLoadConfigEnvOverrides(t *testing.T) {
	clearAppEnv(t)
	t.Setenv("FFOS_APP_SOCKET", "/run/ff_os/apps/com.ffos.docker/app.sock")
	t.Setenv("FFOS_APP_PORT", "19090")
	t.Setenv("FFOS_APP_DATA_DIR", "/vol1/apps/docker")
	t.Setenv("FFOS_DOCKER_SOCKET", "/tmp/docker.sock")
	cfg := loadConfig()
	if cfg.socketPath != "/run/ff_os/apps/com.ffos.docker/app.sock" {
		t.Fatalf("socketPath = %q", cfg.socketPath)
	}
	if cfg.port != "19090" {
		t.Fatalf("port = %q, want 19090", cfg.port)
	}
	if cfg.dataDir != "/vol1/apps/docker" {
		t.Fatalf("dataDir = %q", cfg.dataDir)
	}
	if cfg.dockerSocket != "/tmp/docker.sock" {
		t.Fatalf("dockerSocket = %q", cfg.dockerSocket)
	}
}

// TestConfigListenUnixSocket 验证 Unix socket 监听会创建父目录并清理陈旧 socket 文件。
func TestConfigListenUnixSocket(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "run", "app.sock")
	// 预先放置一个陈旧文件，模拟上次异常退出残留。
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sockPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config{socketPath: sockPath, port: "18090"}
	ln, err := cfg.listen()
	if err != nil {
		t.Fatalf("listen() error = %v", err)
	}
	defer ln.Close()
	if ln.Addr().Network() != "unix" {
		t.Fatalf("listener network = %q, want unix", ln.Addr().Network())
	}
	if ln.Addr().String() != sockPath {
		t.Fatalf("listener address = %q, want %q", ln.Addr().String(), sockPath)
	}
	// Unix socket 必须为 0600，防止本机其他用户绕过网关伪造 X-Ffos-Role 管理员头。
	info, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatalf("lstat socket: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket perm = %o, want 600", got)
	}
}

// TestConfigListenTCP 验证未设置 socket 时监听 127.0.0.1:<port>。
func TestConfigListenTCP(t *testing.T) {
	cfg := config{port: "0"}
	ln, err := cfg.listen()
	if err != nil {
		t.Fatalf("listen() error = %v", err)
	}
	defer ln.Close()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address type = %T, want *net.TCPAddr", ln.Addr())
	}
	if !tcpAddr.IP.Equal(net.ParseIP("127.0.0.1")) {
		t.Fatalf("listener IP = %v, want 127.0.0.1", tcpAddr.IP)
	}
}
