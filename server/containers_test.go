package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// dockerRecordedCall 记录假 DockerAPI 收到的一次调用，便于断言方法、路径与请求体。
type dockerRecordedCall struct {
	// Method 是调用来源（GET/POST/DELETE/Stream），便于在动作测试中区分。
	Method string
	// Path 是传给 DockerAPI 的路径（含 query）。
	Path string
	// Body 是传给 Post 的请求体；GET/DELETE 时为 nil。
	Body any
}

// recordingDockerAPI 是可记录调用的 DockerAPI 假实现。
// 未注入回调时返回明确错误，避免测试在漏配回调时静默通过。
type recordingDockerAPI struct {
	// mu 保护 calls 的并发安全访问。
	mu sync.Mutex
	// calls 按调用顺序记录所有 DockerAPI 调用。
	calls []dockerRecordedCall
	// getFunc 自定义 Get 行为。
	getFunc func(ctx context.Context, path string, out any) error
	// postFunc 自定义 Post 行为。
	postFunc func(ctx context.Context, path string, body any, out any) error
	// deleteFunc 自定义 Delete 行为。
	deleteFunc func(ctx context.Context, path string, out any) error
}

// record 追加一条调用记录。
func (f *recordingDockerAPI) record(method, path string, body any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, dockerRecordedCall{Method: method, Path: path, Body: body})
}

// snapshotCalls 返回调用记录副本，避免测试读取时持锁。
func (f *recordingDockerAPI) snapshotCalls() []dockerRecordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]dockerRecordedCall, len(f.calls))
	copy(out, f.calls)
	return out
}

// Get 实现 DockerAPI.Get。
func (f *recordingDockerAPI) Get(ctx context.Context, path string, out any) error {
	f.record(http.MethodGet, path, nil)
	if f.getFunc != nil {
		return f.getFunc(ctx, path, out)
	}
	return errors.New("unexpected Get call")
}

// Post 实现 DockerAPI.Post。
func (f *recordingDockerAPI) Post(ctx context.Context, path string, body any, out any) error {
	f.record(http.MethodPost, path, body)
	if f.postFunc != nil {
		return f.postFunc(ctx, path, body, out)
	}
	return errors.New("unexpected Post call")
}

// Delete 实现 DockerAPI.Delete。
func (f *recordingDockerAPI) Delete(ctx context.Context, path string, out any) error {
	f.record(http.MethodDelete, path, nil)
	if f.deleteFunc != nil {
		return f.deleteFunc(ctx, path, out)
	}
	return errors.New("unexpected Delete call")
}

// Stream 实现 DockerAPI.Stream（容器 REST 接口不应调用）。
func (f *recordingDockerAPI) Stream(ctx context.Context, method, path string, body any) (*http.Response, error) {
	f.record("STREAM", path, body)
	return nil, errors.New("unexpected Stream call")
}

// ApiVersion 实现 DockerAPI.ApiVersion。
func (f *recordingDockerAPI) ApiVersion(ctx context.Context) (string, error) {
	return "1.51", nil
}

// decodeFixture 把固定 JSON 解码到 out（out 为 nil 时忽略）。
func decodeFixture(out any, fixture string) error {
	if out == nil {
		return nil
	}
	return json.Unmarshal([]byte(fixture), out)
}

// newContainerTestApp 创建仅用于容器接口测试的 App。
func newContainerTestApp(docker DockerAPI) *App {
	return NewApp(docker, "", "")
}

// serveAdmin 以管理员身份发起请求并返回响应记录器。
func serveAdmin(t *testing.T, app *App, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("X-Ffos-User", "admin")
	req.Header.Set("X-Ffos-Role", "admin")
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	return rec
}

// TestListContainersMapping 验证 GET /api/containers：
//   - 调用 Docker /containers/json；
//   - all=1 时带 all=1 查询，all=0/缺省时不带；
//   - 结果归一化为前端契约字段（name 去前导 "/"、ports/labels 不为 null、composeProject 取自标签）。
func TestListContainersMapping(t *testing.T) {
	fixture := `[
		{
			"Id": "c1",
			"Names": ["/web"],
			"Image": "nginx:latest",
			"ImageID": "sha256:aaa",
			"Command": "nginx -g 'daemon off;'",
			"Created": 1700000000,
			"State": "running",
			"Status": "Up 2 hours",
			"Ports": [
				{"IP": "0.0.0.0", "PrivatePort": 80, "PublicPort": 8080, "Type": "tcp"},
				{"IP": "::", "PrivatePort": 53, "PublicPort": 5353, "Type": "udp"}
			],
			"Labels": {"com.docker.compose.project": "demo", "app": "web"}
		},
		{
			"Id": "c2",
			"Names": ["/worker"],
			"Image": "busybox",
			"ImageID": "sha256:bbb",
			"Command": "sleep 1d",
			"Created": 1700000100,
			"State": "exited",
			"Status": "Exited (0) 5 minutes ago",
			"Ports": null,
			"Labels": null
		}
	]`

	docker := &recordingDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			return decodeFixture(out, fixture)
		},
	}
	app := newContainerTestApp(docker)

	// all=1 应透传 all=1。
	rec := serveAdmin(t, app, http.MethodGet, "/api/containers?all=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	calls := docker.snapshotCalls()
	if len(calls) != 1 || calls[0].Path != "/containers/json?all=1" {
		t.Fatalf("docker calls = %+v, want single GET /containers/json?all=1", calls)
	}

	var got []struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Image   string `json:"image"`
		ImageID string `json:"imageId"`
		Command string `json:"command"`
		State   string `json:"state"`
		Status  string `json:"status"`
		Created int64  `json:"created"`
		Ports   []struct {
			IP          string `json:"ip"`
			PrivatePort uint16 `json:"privatePort"`
			PublicPort  uint16 `json:"publicPort"`
			Type        string `json:"type"`
		} `json:"ports"`
		Labels         map[string]string `json:"labels"`
		ComposeProject string            `json:"composeProject"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode list response: %v (body=%q)", err, rec.Body.String())
	}
	if len(got) != 2 {
		t.Fatalf("len(list) = %d, want 2", len(got))
	}
	c1 := got[0]
	if c1.ID != "c1" || c1.Name != "web" || c1.Image != "nginx:latest" || c1.ImageID != "sha256:aaa" {
		t.Fatalf("c1 basic fields = %+v", c1)
	}
	if c1.Command != "nginx -g 'daemon off;'" || c1.State != "running" || c1.Status != "Up 2 hours" {
		t.Fatalf("c1 command/state/status = %+v", c1)
	}
	if c1.Created != 1700000000 {
		t.Fatalf("c1.Created = %d, want 1700000000", c1.Created)
	}
	if len(c1.Ports) != 2 {
		t.Fatalf("c1.Ports = %+v, want 2", c1.Ports)
	}
	if p := c1.Ports[0]; p.IP != "0.0.0.0" || p.PrivatePort != 80 || p.PublicPort != 8080 || p.Type != "tcp" {
		t.Fatalf("c1.Ports[0] = %+v", p)
	}
	if p := c1.Ports[1]; p.IP != "::" || p.PrivatePort != 53 || p.PublicPort != 5353 || p.Type != "udp" {
		t.Fatalf("c1.Ports[1] = %+v", p)
	}
	if c1.ComposeProject != "demo" || c1.Labels["app"] != "web" {
		t.Fatalf("c1 composeProject/labels = %q / %+v", c1.ComposeProject, c1.Labels)
	}

	c2 := got[1]
	if c2.Name != "worker" || c2.ComposeProject != "" {
		t.Fatalf("c2 name/composeProject = %q / %q", c2.Name, c2.ComposeProject)
	}
	if c2.Ports == nil {
		t.Fatal("c2.Ports must be [] not null")
	}
	if c2.Labels == nil {
		t.Fatal("c2.Labels must be {} not null")
	}

	// all=0 时路径不应带 all=1。
	rec = serveAdmin(t, app, http.MethodGet, "/api/containers?all=0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("all=0 status = %d, want 200", rec.Code)
	}
	calls = docker.snapshotCalls()
	if len(calls) != 2 {
		t.Fatalf("calls after all=0 = %+v, want 2 calls", calls)
	}
	if strings.Contains(calls[1].Path, "all=1") {
		t.Fatalf("all=0 path = %q, must not contain all=1", calls[1].Path)
	}
	if calls[1].Path != "/containers/json" {
		t.Fatalf("all=0 path = %q, want /containers/json", calls[1].Path)
	}
}

// TestInspectContainerMapping 验证 GET /api/containers/{id} 的归一化映射：
// 节选字段、mounts、networks（按名称排序）、state 与 config；tty 等额外字段不影响响应。
func TestInspectContainerMapping(t *testing.T) {
	fixture := `{
		"Id": "c1",
		"Name": "/web",
		"Image": "sha256:imageid",
		"Created": "2024-05-01T10:00:00.000000000Z",
		"State": {
			"Status": "exited",
			"Running": false,
			"ExitCode": 137,
			"StartedAt": "2024-05-01T10:00:01Z",
			"FinishedAt": "2024-05-01T11:00:02Z"
		},
		"Config": {
			"Image": "nginx:latest",
			"Env": ["PATH=/usr/bin", "FOO=bar"],
			"Cmd": ["nginx", "-g", "daemon off;"],
			"Entrypoint": ["/docker-entrypoint.sh"],
			"Labels": {"com.docker.compose.project": "demo"},
			"Tty": true
		},
		"Mounts": [
			{"Source": "/host/data", "Destination": "/data", "Mode": "rw", "RW": true},
			{"Source": "/host/conf", "Destination": "/etc/conf", "Mode": "ro", "RW": false}
		],
		"NetworkSettings": {
			"Networks": {
				"bridge": {"IPAddress": "172.17.0.2"},
				"my_net": {"IPAddress": "172.20.0.3"}
			}
		}
	}`

	docker := &recordingDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			return decodeFixture(out, fixture)
		},
	}
	app := newContainerTestApp(docker)

	rec := serveAdmin(t, app, http.MethodGet, "/api/containers/web", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	calls := docker.snapshotCalls()
	if len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Path != "/containers/web/json" {
		t.Fatalf("docker calls = %+v, want single GET /containers/web/json", calls)
	}

	var got struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Image   string `json:"image"`
		ImageID string `json:"imageId"`
		Created string `json:"created"`
		State   struct {
			Running    bool   `json:"running"`
			Status     string `json:"status"`
			ExitCode   int    `json:"exitCode"`
			StartedAt  string `json:"startedAt"`
			FinishedAt string `json:"finishedAt"`
		} `json:"state"`
		Config struct {
			Env        []string          `json:"env"`
			Cmd        []string          `json:"cmd"`
			Entrypoint []string          `json:"entrypoint"`
			Labels     map[string]string `json:"labels"`
		} `json:"config"`
		Mounts []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Mode        string `json:"mode"`
			RW          bool   `json:"rw"`
		} `json:"mounts"`
		Networks []struct {
			Name      string `json:"name"`
			IPAddress string `json:"ipAddress"`
		} `json:"networks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode detail response: %v (body=%q)", err, rec.Body.String())
	}
	if got.ID != "c1" || got.Name != "web" || got.Image != "nginx:latest" || got.ImageID != "sha256:imageid" {
		t.Fatalf("detail basic fields = %+v", got)
	}
	if got.Created != "2024-05-01T10:00:00.000000000Z" {
		t.Fatalf("created = %q", got.Created)
	}
	if got.State.Running || got.State.Status != "exited" || got.State.ExitCode != 137 ||
		got.State.StartedAt != "2024-05-01T10:00:01Z" || got.State.FinishedAt != "2024-05-01T11:00:02Z" {
		t.Fatalf("state = %+v", got.State)
	}
	if len(got.Config.Env) != 2 || got.Config.Env[1] != "FOO=bar" {
		t.Fatalf("config.env = %+v", got.Config.Env)
	}
	if len(got.Config.Cmd) != 3 || len(got.Config.Entrypoint) != 1 || got.Config.Entrypoint[0] != "/docker-entrypoint.sh" {
		t.Fatalf("config cmd/entrypoint = %+v / %+v", got.Config.Cmd, got.Config.Entrypoint)
	}
	if got.Config.Labels["com.docker.compose.project"] != "demo" {
		t.Fatalf("config.labels = %+v", got.Config.Labels)
	}
	if len(got.Mounts) != 2 {
		t.Fatalf("mounts = %+v, want 2", got.Mounts)
	}
	if m := got.Mounts[0]; m.Source != "/host/data" || m.Destination != "/data" || m.Mode != "rw" || !m.RW {
		t.Fatalf("mounts[0] = %+v", m)
	}
	if m := got.Mounts[1]; m.Source != "/host/conf" || m.Destination != "/etc/conf" || m.Mode != "ro" || m.RW {
		t.Fatalf("mounts[1] = %+v", m)
	}
	if len(got.Networks) != 2 {
		t.Fatalf("networks = %+v, want 2", got.Networks)
	}
	// 网络按名称排序，保证输出稳定。
	if got.Networks[0].Name != "bridge" || got.Networks[0].IPAddress != "172.17.0.2" {
		t.Fatalf("networks[0] = %+v", got.Networks[0])
	}
	if got.Networks[1].Name != "my_net" || got.Networks[1].IPAddress != "172.20.0.3" {
		t.Fatalf("networks[1] = %+v", got.Networks[1])
	}
	// 响应不应泄露 tty 等未约定字段。
	if strings.Contains(rec.Body.String(), "tty") {
		t.Fatalf("detail response must not expose tty: %q", rec.Body.String())
	}
}

// TestCreateContainerValidationAndMapping 验证 POST /api/containers：
// 合法请求按契约映射到 Docker /containers/create；非法参数返回 400 BAD_REQUEST 且不调用 Docker。
func TestCreateContainerValidationAndMapping(t *testing.T) {
	t.Run("合法创建请求映射", func(t *testing.T) {
		docker := &recordingDockerAPI{
			postFunc: func(ctx context.Context, path string, body any, out any) error {
				return decodeFixture(out, `{"Id":"created-id","Warnings":[]}`)
			},
		}
		app := newContainerTestApp(docker)

		reqBody := `{
			"name": "web",
			"image": "nginx:latest",
			"cmd": ["nginx", "-g", "daemon off;"],
			"entrypoint": ["/docker-entrypoint.sh"],
			"env": ["FOO=bar", "EMPTY="],
			"ports": [
				{"hostIp": "127.0.0.1", "hostPort": 8080, "containerPort": 80, "protocol": "tcp"},
				{"hostPort": 5353, "containerPort": 53, "protocol": "udp"}
			],
			"volumes": [
				{"hostPath": "/host/data", "containerPath": "/data"},
				{"hostPath": "/host/conf", "containerPath": "/etc/conf", "readOnly": true}
			],
			"restartPolicy": "unless-stopped",
			"network": "mynet",
			"labels": {"app": "web"},
			"memory": 536870912,
			"nanoCpus": 1500000000,
			"privileged": true,
			"capAdd": ["NET_ADMIN", "SYS_TIME"],
			"capDrop": ["MKNOD"]
		}`
		rec := serveAdmin(t, app, http.MethodPost, "/api/containers", reqBody)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}

		var resp struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode create response: %v", err)
		}
		if resp.ID != "created-id" {
			t.Fatalf("response id = %q, want created-id", resp.ID)
		}

		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Method != http.MethodPost {
			t.Fatalf("docker calls = %+v, want single POST", calls)
		}
		if calls[0].Path != "/containers/create?name=web" {
			t.Fatalf("docker path = %q, want /containers/create?name=web", calls[0].Path)
		}

		// 把传给假 Docker 的 body 序列化后按 Docker API 的 JSON 契约校验。
		raw, err := json.Marshal(calls[0].Body)
		if err != nil {
			t.Fatalf("marshal docker create body: %v", err)
		}
		var body struct {
			Image        string              `json:"Image"`
			Cmd          []string            `json:"Cmd"`
			Entrypoint   []string            `json:"Entrypoint"`
			Env          []string            `json:"Env"`
			Labels       map[string]string   `json:"Labels"`
			ExposedPorts map[string]struct{} `json:"ExposedPorts"`
			HostConfig   struct {
				PortBindings map[string][]struct {
					HostIP   string `json:"HostIp"`
					HostPort string `json:"HostPort"`
				} `json:"PortBindings"`
				Binds         []string `json:"Binds"`
				RestartPolicy struct {
					Name              string `json:"Name"`
					MaximumRetryCount int    `json:"MaximumRetryCount"`
				} `json:"RestartPolicy"`
				Memory     int64    `json:"Memory"`
				NanoCpus   int64    `json:"NanoCpus"`
				Privileged bool     `json:"Privileged"`
				CapAdd     []string `json:"CapAdd"`
				CapDrop    []string `json:"CapDrop"`
			} `json:"HostConfig"`
			NetworkingConfig struct {
				EndpointsConfig map[string]map[string]any `json:"EndpointsConfig"`
			} `json:"NetworkingConfig"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode docker create body: %v (raw=%s)", err, raw)
		}
		if body.Image != "nginx:latest" {
			t.Fatalf("Image = %q", body.Image)
		}
		if len(body.Cmd) != 3 || body.Cmd[0] != "nginx" || len(body.Entrypoint) != 1 || body.Entrypoint[0] != "/docker-entrypoint.sh" {
			t.Fatalf("Cmd/Entrypoint = %+v / %+v", body.Cmd, body.Entrypoint)
		}
		if len(body.Env) != 2 || body.Env[0] != "FOO=bar" || body.Env[1] != "EMPTY=" {
			t.Fatalf("Env = %+v", body.Env)
		}
		if body.Labels["app"] != "web" {
			t.Fatalf("Labels = %+v", body.Labels)
		}
		if _, ok := body.ExposedPorts["80/tcp"]; !ok {
			t.Fatalf("ExposedPorts missing 80/tcp: %+v", body.ExposedPorts)
		}
		if _, ok := body.ExposedPorts["53/udp"]; !ok {
			t.Fatalf("ExposedPorts missing 53/udp: %+v", body.ExposedPorts)
		}

		pbTCP := body.HostConfig.PortBindings["80/tcp"]
		if len(pbTCP) != 1 || pbTCP[0].HostIP != "127.0.0.1" || pbTCP[0].HostPort != "8080" {
			t.Fatalf("PortBindings[80/tcp] = %+v", pbTCP)
		}
		pbUDP := body.HostConfig.PortBindings["53/udp"]
		if len(pbUDP) != 1 || pbUDP[0].HostIP != "" || pbUDP[0].HostPort != "5353" {
			t.Fatalf("PortBindings[53/udp] = %+v", pbUDP)
		}
		if len(body.HostConfig.Binds) != 2 || body.HostConfig.Binds[0] != "/host/data:/data" || body.HostConfig.Binds[1] != "/host/conf:/etc/conf:ro" {
			t.Fatalf("Binds = %+v", body.HostConfig.Binds)
		}
		if body.HostConfig.RestartPolicy.Name != "unless-stopped" || body.HostConfig.RestartPolicy.MaximumRetryCount != 0 {
			t.Fatalf("RestartPolicy = %+v", body.HostConfig.RestartPolicy)
		}
		if body.HostConfig.Memory != 536870912 || body.HostConfig.NanoCpus != 1500000000 {
			t.Fatalf("Memory/NanoCpus = %d / %d", body.HostConfig.Memory, body.HostConfig.NanoCpus)
		}
		if !body.HostConfig.Privileged {
			t.Fatal("HostConfig.Privileged = false, want true")
		}
		if len(body.HostConfig.CapAdd) != 2 || body.HostConfig.CapAdd[0] != "NET_ADMIN" || body.HostConfig.CapAdd[1] != "SYS_TIME" {
			t.Fatalf("HostConfig.CapAdd = %+v", body.HostConfig.CapAdd)
		}
		if len(body.HostConfig.CapDrop) != 1 || body.HostConfig.CapDrop[0] != "MKNOD" {
			t.Fatalf("HostConfig.CapDrop = %+v", body.HostConfig.CapDrop)
		}
		if _, ok := body.NetworkingConfig.EndpointsConfig["mynet"]; !ok {
			t.Fatalf("NetworkingConfig.EndpointsConfig missing mynet: %+v", body.NetworkingConfig.EndpointsConfig)
		}
		// HostConfig 不应设置 NetworkMode（按任务约定通过 NetworkingConfig 指定网络）。
		var rawMap map[string]any
		if err := json.Unmarshal(raw, &rawMap); err != nil {
			t.Fatalf("decode raw body map: %v", err)
		}
		hostConfig, ok := rawMap["HostConfig"].(map[string]any)
		if !ok {
			t.Fatalf("HostConfig missing: %s", raw)
		}
		if _, exists := hostConfig["NetworkMode"]; exists {
			t.Fatalf("HostConfig.NetworkMode must not be set: %s", raw)
		}
	})

	t.Run("最小请求默认值", func(t *testing.T) {
		docker := &recordingDockerAPI{
			postFunc: func(ctx context.Context, path string, body any, out any) error {
				return decodeFixture(out, `{"Id":"minimal-id"}`)
			},
		}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodPost, "/api/containers", `{"name":"min","image":"alpine"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Path != "/containers/create?name=min" {
			t.Fatalf("docker calls = %+v", calls)
		}
		raw, _ := json.Marshal(calls[0].Body)
		var body struct {
			HostConfig struct {
				RestartPolicy struct {
					Name              string `json:"Name"`
					MaximumRetryCount int    `json:"MaximumRetryCount"`
				} `json:"RestartPolicy"`
			} `json:"HostConfig"`
			NetworkingConfig *json.RawMessage `json:"NetworkingConfig"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body.HostConfig.RestartPolicy.Name != "no" || body.HostConfig.RestartPolicy.MaximumRetryCount != 0 {
			t.Fatalf("default RestartPolicy = %+v", body.HostConfig.RestartPolicy)
		}
		if body.NetworkingConfig != nil {
			t.Fatalf("NetworkingConfig should be omitted when network empty: %s", raw)
		}
	})

	t.Run("非法请求返回400且不调用Docker", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "name含斜杠", body: `{"name":"bad/name","image":"nginx"}`},
			{name: "name含空格", body: `{"name":"bad name","image":"nginx"}`},
			{name: "name为空", body: `{"name":"","image":"nginx"}`},
			{name: "image为空", body: `{"name":"web","image":""}`},
			{name: "image含空格", body: `{"name":"web","image":"nginx latest"}`},
			{name: "image字符非法", body: `{"name":"web","image":"nginx$latest"}`},
			{name: "hostPort为0", body: `{"name":"web","image":"nginx","ports":[{"hostPort":0,"containerPort":80}]}`},
			{name: "containerPort为0", body: `{"name":"web","image":"nginx","ports":[{"hostPort":8080,"containerPort":0}]}`},
			{name: "hostPort超界", body: `{"name":"web","image":"nginx","ports":[{"hostPort":70000,"containerPort":80}]}`},
			{name: "containerPort超界", body: `{"name":"web","image":"nginx","ports":[{"hostPort":8080,"containerPort":70000}]}`},
			{name: "协议非法", body: `{"name":"web","image":"nginx","ports":[{"hostPort":8080,"containerPort":80,"protocol":"icmp"}]}`},
			{name: "host相对路径", body: `{"name":"web","image":"nginx","volumes":[{"hostPath":"data","containerPath":"/data"}]}`},
			{name: "容器相对路径", body: `{"name":"web","image":"nginx","volumes":[{"hostPath":"/data","containerPath":"data"}]}`},
			{name: "env缺等号", body: `{"name":"web","image":"nginx","env":["NO_EQUAL"]}`},
			{name: "env键为空", body: `{"name":"web","image":"nginx","env":["=value"]}`},
			{name: "restartPolicy非法", body: `{"name":"web","image":"nginx","restartPolicy":"sometimes"}`},
			{name: "memory为负", body: `{"name":"web","image":"nginx","memory":-1}`},
			{name: "nanoCpus为负", body: `{"name":"web","image":"nginx","nanoCpus":-1}`},
			{name: "capAdd小写", body: `{"name":"web","image":"nginx","capAdd":["net_admin"]}`},
			{name: "capAdd空项", body: `{"name":"web","image":"nginx","capAdd":[""]}`},
			{name: "capAdd非法字符", body: `{"name":"web","image":"nginx","capAdd":["NET-ADMIN"]}`},
			{name: "capDrop小写", body: `{"name":"web","image":"nginx","capDrop":["mknod"]}`},
			{name: "capAdd超长", body: `{"name":"web","image":"nginx","capAdd":["A1234567890123456789012345678901234567890123456789012345678901234"]}`},
			{name: "未知字段", body: `{"name":"web","image":"nginx","unknown":true}`},
			{name: "非法JSON", body: `{`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				docker := &recordingDockerAPI{
					postFunc: func(ctx context.Context, path string, body any, out any) error {
						return errors.New("should not call docker")
					},
				}
				app := newContainerTestApp(docker)
				rec := serveAdmin(t, app, http.MethodPost, "/api/containers", tc.body)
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
					t.Fatalf("docker must not be called, calls = %+v", calls)
				}
			})
		}
	})
}

// TestContainerActionsAndRemove 验证 start/stop/restart/delete 的 Docker 方法、路径与查询参数，
// 以及 204 响应、非法 t/force/action/id 的校验和错误映射。
func TestContainerActionsAndRemove(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		target     string
		wantMethod string
		wantPath   string
		wantStatus int
	}{
		{name: "start", method: http.MethodPost, target: "/api/containers/web/start", wantMethod: http.MethodPost, wantPath: "/containers/web/start", wantStatus: http.StatusNoContent},
		{name: "stop默认", method: http.MethodPost, target: "/api/containers/web/stop", wantMethod: http.MethodPost, wantPath: "/containers/web/stop", wantStatus: http.StatusNoContent},
		{name: "stop带t", method: http.MethodPost, target: "/api/containers/web/stop?t=10", wantMethod: http.MethodPost, wantPath: "/containers/web/stop?t=10", wantStatus: http.StatusNoContent},
		{name: "stop t为0", method: http.MethodPost, target: "/api/containers/web/stop?t=0", wantMethod: http.MethodPost, wantPath: "/containers/web/stop?t=0", wantStatus: http.StatusNoContent},
		{name: "stop t为300", method: http.MethodPost, target: "/api/containers/web/stop?t=300", wantMethod: http.MethodPost, wantPath: "/containers/web/stop?t=300", wantStatus: http.StatusNoContent},
		{name: "restart带t", method: http.MethodPost, target: "/api/containers/web/restart?t=30", wantMethod: http.MethodPost, wantPath: "/containers/web/restart?t=30", wantStatus: http.StatusNoContent},
		{name: "delete默认", method: http.MethodDelete, target: "/api/containers/web", wantMethod: http.MethodDelete, wantPath: "/containers/web", wantStatus: http.StatusNoContent},
		{name: "delete force0", method: http.MethodDelete, target: "/api/containers/web?force=0", wantMethod: http.MethodDelete, wantPath: "/containers/web", wantStatus: http.StatusNoContent},
		{name: "delete force1", method: http.MethodDelete, target: "/api/containers/web?force=1", wantMethod: http.MethodDelete, wantPath: "/containers/web?force=1", wantStatus: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docker := &recordingDockerAPI{
				postFunc: func(ctx context.Context, path string, body any, out any) error {
					if body != nil {
						t.Errorf("Post body = %#v, want nil", body)
					}
					return nil
				},
				deleteFunc: func(ctx context.Context, path string, out any) error { return nil },
			}
			app := newContainerTestApp(docker)
			rec := serveAdmin(t, app, tc.method, tc.target, "")
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("body = %q, want empty", rec.Body.String())
			}
			calls := docker.snapshotCalls()
			if len(calls) != 1 {
				t.Fatalf("calls = %+v, want 1", calls)
			}
			if calls[0].Method != tc.wantMethod || calls[0].Path != tc.wantPath {
				t.Fatalf("call = %s %s, want %s %s", calls[0].Method, calls[0].Path, tc.wantMethod, tc.wantPath)
			}
		})
	}

	t.Run("非法t和force返回400且不调用Docker", func(t *testing.T) {
		for _, tc := range []struct{ method, target string }{
			{http.MethodPost, "/api/containers/web/stop?t=-1"},
			{http.MethodPost, "/api/containers/web/stop?t=301"},
			{http.MethodPost, "/api/containers/web/stop?t=abc"},
			{http.MethodPost, "/api/containers/web/restart?t=301"},
			{http.MethodDelete, "/api/containers/web?force=2"},
			{http.MethodDelete, "/api/containers/web?force=yes"},
		} {
			docker := &recordingDockerAPI{}
			app := newContainerTestApp(docker)
			rec := serveAdmin(t, app, tc.method, tc.target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s status = %d, want 400 (body=%q)", tc.method, tc.target, rec.Code, rec.Body.String())
			}
			if code, _ := decodeErrorEnvelope(t, rec.Body.Bytes()); code != "BAD_REQUEST" {
				t.Fatalf("%s %s code = %q, want BAD_REQUEST", tc.method, tc.target, code)
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("%s %s must not call docker: %+v", tc.method, tc.target, calls)
			}
		}
	})

	t.Run("非法action返回404且不调用Docker", func(t *testing.T) {
		docker := &recordingDockerAPI{}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodPost, "/api/containers/web/pause", "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%q)", rec.Code, rec.Body.String())
		}
		if code, _ := decodeErrorEnvelope(t, rec.Body.Bytes()); code != "NOT_FOUND" {
			t.Fatalf("error code = %q, want NOT_FOUND", code)
		}
		if calls := docker.snapshotCalls(); len(calls) != 0 {
			t.Fatalf("docker must not be called: %+v", calls)
		}
	})

	t.Run("非法路径id返回400", func(t *testing.T) {
		for _, tc := range []struct{ method, target string }{
			{http.MethodGet, "/api/containers/-bad"},
			{http.MethodPost, "/api/containers/-bad/start"},
			{http.MethodDelete, "/api/containers/-bad"},
			{http.MethodGet, "/api/containers/-bad/stats"},
			{http.MethodGet, "/api/containers/.hidden"},
		} {
			docker := &recordingDockerAPI{}
			app := newContainerTestApp(docker)
			rec := serveAdmin(t, app, tc.method, tc.target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s status = %d, want 400 (body=%q)", tc.method, tc.target, rec.Code, rec.Body.String())
			}
			if code, _ := decodeErrorEnvelope(t, rec.Body.Bytes()); code != "BAD_REQUEST" {
				t.Fatalf("%s %s code = %q, want BAD_REQUEST", tc.method, tc.target, code)
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("%s %s must not call docker: %+v", tc.method, tc.target, calls)
			}
		}
	})

	t.Run("Docker 304映射为409 CONFLICT", func(t *testing.T) {
		docker := &recordingDockerAPI{
			postFunc: func(ctx context.Context, path string, body any, out any) error {
				return &DockerHTTPError{StatusCode: http.StatusNotModified, Message: "container is not running"}
			},
		}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodPost, "/api/containers/web/stop", "")
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409 (body=%q)", rec.Code, rec.Body.String())
		}
		code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "CONFLICT" || msg != "container is not running" {
			t.Fatalf("error = %q %q, want CONFLICT / container is not running", code, msg)
		}
	})

	t.Run("Docker 404映射为404 NOT_FOUND", func(t *testing.T) {
		docker := &recordingDockerAPI{
			deleteFunc: func(ctx context.Context, path string, out any) error {
				return &DockerHTTPError{StatusCode: http.StatusNotFound, Message: "No such container: web"}
			},
		}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodDelete, "/api/containers/web", "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%q)", rec.Code, rec.Body.String())
		}
		code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "NOT_FOUND" || msg != "No such container: web" {
			t.Fatalf("error = %q %q", code, msg)
		}
	})
}

// TestContainerStatsCalculation 验证 GET /api/containers/{id}/stats：
// 按固定 stats JSON 计算公式化字段，并覆盖 systemDelta<=0/limit=0/cache 缺失等边界。
func TestContainerStatsCalculation(t *testing.T) {
	t.Run("正常统计数据", func(t *testing.T) {
		fixture := `{
			"cpu_stats": {
				"cpu_usage": {"total_usage": 2500000000, "percpu_usage": [1, 2, 3, 4]},
				"system_cpu_usage": 10000000000,
				"online_cpus": 4
			},
			"precpu_stats": {
				"cpu_usage": {"total_usage": 1500000000},
				"system_cpu_usage": 8000000000
			},
			"memory_stats": {
				"usage": 1000,
				"limit": 4000,
				"stats": {"cache": 200}
			},
			"networks": {
				"eth0": {"rx_bytes": 100, "tx_bytes": 200},
				"eth1": {"rx_bytes": 50, "tx_bytes": 60}
			},
			"blkio_stats": {
				"io_service_bytes_recursive": [
					{"op": "read", "value": 400},
					{"op": "write", "value": 600},
					{"op": "read", "value": 100}
				]
			},
			"pids_stats": {"current": 9}
		}`
		docker := &recordingDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				return decodeFixture(out, fixture)
			},
		}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodGet, "/api/containers/web/stats", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Path != "/containers/web/stats?stream=false" {
			t.Fatalf("docker calls = %+v, want GET /containers/web/stats?stream=false", calls)
		}

		var got struct {
			CPUPercent    float64 `json:"cpuPercent"`
			MemoryUsage   uint64  `json:"memoryUsage"`
			MemoryLimit   uint64  `json:"memoryLimit"`
			MemoryPercent float64 `json:"memoryPercent"`
			NetworkRx     uint64  `json:"networkRx"`
			NetworkTx     uint64  `json:"networkTx"`
			BlockRead     uint64  `json:"blockRead"`
			BlockWrite    uint64  `json:"blockWrite"`
			Pids          uint64  `json:"pids"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode stats: %v (body=%q)", err, rec.Body.String())
		}
		// cpuDelta=1e9, systemDelta=2e9, onlineCPUs=4 => 0.5*4*100 = 200。
		if math.Abs(got.CPUPercent-200) > 1e-9 {
			t.Fatalf("cpuPercent = %v, want 200", got.CPUPercent)
		}
		if got.MemoryUsage != 800 || got.MemoryLimit != 4000 {
			t.Fatalf("memoryUsage/memoryLimit = %d / %d, want 800 / 4000", got.MemoryUsage, got.MemoryLimit)
		}
		if math.Abs(got.MemoryPercent-20) > 1e-9 {
			t.Fatalf("memoryPercent = %v, want 20", got.MemoryPercent)
		}
		if got.NetworkRx != 150 || got.NetworkTx != 260 {
			t.Fatalf("networkRx/networkTx = %d / %d, want 150 / 260", got.NetworkRx, got.NetworkTx)
		}
		if got.BlockRead != 500 || got.BlockWrite != 600 {
			t.Fatalf("blockRead/blockWrite = %d / %d, want 500 / 600", got.BlockRead, got.BlockWrite)
		}
		if got.Pids != 9 {
			t.Fatalf("pids = %d, want 9", got.Pids)
		}
	})

	t.Run("systemDelta为0且无cache/limit", func(t *testing.T) {
		fixture := `{
			"cpu_stats": {
				"cpu_usage": {"total_usage": 2000},
				"system_cpu_usage": 1000,
				"online_cpus": 2
			},
			"precpu_stats": {
				"cpu_usage": {"total_usage": 1000},
				"system_cpu_usage": 1000
			},
			"memory_stats": {"usage": 1234, "limit": 0},
			"blkio_stats": {"io_service_bytes_recursive": [{"op": "Read", "value": 10}, {"op": "Write", "value": 20}]},
			"pids_stats": {"current": 1}
		}`
		docker := &recordingDockerAPI{
			getFunc: func(ctx context.Context, path string, out any) error {
				return decodeFixture(out, fixture)
			},
		}
		app := newContainerTestApp(docker)
		rec := serveAdmin(t, app, http.MethodGet, "/api/containers/web/stats", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var got map[string]float64
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode stats: %v", err)
		}
		if got["cpuPercent"] != 0 {
			t.Fatalf("cpuPercent = %v, want 0", got["cpuPercent"])
		}
		if got["memoryUsage"] != 1234 || got["memoryPercent"] != 0 {
			t.Fatalf("memoryUsage/memoryPercent = %v / %v, want 1234 / 0", got["memoryUsage"], got["memoryPercent"])
		}
		if got["networkRx"] != 0 || got["networkTx"] != 0 {
			t.Fatalf("network = %v/%v, want 0/0", got["networkRx"], got["networkTx"])
		}
		if got["blockRead"] != 10 || got["blockWrite"] != 20 {
			t.Fatalf("block IO = %v/%v, want 10/20", got["blockRead"], got["blockWrite"])
		}
		if got["pids"] != 1 {
			t.Fatalf("pids = %v, want 1", got["pids"])
		}
	})
}

// TestContainerRoutesRequireAdmin 验证所有容器路由都经过管理员鉴权中间件：
// 无身份头返回 401 AUTH_REQUIRED，普通用户返回 403 FORBIDDEN，且不调用 Docker。
func TestContainerRoutesRequireAdmin(t *testing.T) {
	routes := []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "/api/containers", ""},
		{http.MethodPost, "/api/containers", `{"name":"web","image":"nginx"}`},
		{http.MethodGet, "/api/containers/web", ""},
		{http.MethodPost, "/api/containers/web/start", ""},
		{http.MethodDelete, "/api/containers/web", ""},
		{http.MethodGet, "/api/containers/web/stats", ""},
	}
	for _, rt := range routes {
		for _, tc := range []struct {
			name       string
			headers    map[string]string
			wantStatus int
			wantCode   string
		}{
			{name: "无身份头", headers: nil, wantStatus: http.StatusUnauthorized, wantCode: "AUTH_REQUIRED"},
			{name: "普通用户", headers: map[string]string{"X-Ffos-User": "alice", "X-Ffos-Role": "user"}, wantStatus: http.StatusForbidden, wantCode: "FORBIDDEN"},
		} {
			t.Run(rt.method+" "+rt.target+" "+tc.name, func(t *testing.T) {
				docker := &recordingDockerAPI{}
				app := newContainerTestApp(docker)
				var reader io.Reader
				if rt.body != "" {
					reader = strings.NewReader(rt.body)
				}
				req := httptest.NewRequest(rt.method, rt.target, reader)
				for k, v := range tc.headers {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				app.Handler().ServeHTTP(rec, req)
				if rec.Code != tc.wantStatus {
					t.Fatalf("status = %d, want %d (body=%q)", rec.Code, tc.wantStatus, rec.Body.String())
				}
				code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != tc.wantCode {
					t.Fatalf("code = %q, want %q", code, tc.wantCode)
				}
				if calls := docker.snapshotCalls(); len(calls) != 0 {
					t.Fatalf("docker must not be called: %+v", calls)
				}
			})
		}
	}
}
