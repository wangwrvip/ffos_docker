package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// composeTestProjectName 是 Compose 测试中常用的合法项目名。
const composeTestProjectName = "demo"

// composeTestFileContent 是写入 docker-compose.yml 的合法 YAML 示例内容。
const composeTestFileContent = "services:\n  web:\n    image: nginx:alpine\n"

// composeRunCall 记录一次 fake ComposeRunner 的调用参数。
type composeRunCall struct {
	// dir 是传给 runner 的项目目录。
	dir string
	// args 是传给 runner 的参数副本。
	args []string
}

// fakeComposeRunner 是测试用的 ComposeRunner 实现：
// 记录 Available/Run/StreamLogs 调用，并允许注入可用性错误与回调。
type fakeComposeRunner struct {
	// mu 保护以下所有字段的读写，避免测试协程与 WS 处理器协程竞争。
	mu sync.Mutex
	// availableErr 是 Available 返回的错误（nil 表示可用）。
	availableErr error
	// availableCount 是 Available 被调用的次数。
	availableCount int
	// runCalls 记录 Run 的调用。
	runCalls []composeRunCall
	// runFunc 可选地覆盖 Run 的返回值与错误。
	runFunc func(ctx context.Context, dir string, args []string) (ComposeResult, error)
	// streamCalls 记录 StreamLogs 的调用。
	streamCalls []composeRunCall
	// streamFunc 可选地覆盖 StreamLogs 的返回值与错误。
	streamFunc func(ctx context.Context, dir string, args []string) (io.ReadCloser, error)
}

// Available 实现 ComposeRunner.Available。
func (f *fakeComposeRunner) Available(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.availableCount++
	return f.availableErr
}

// Run 实现 ComposeRunner.Run，默认返回退出码 0 与空输出。
func (f *fakeComposeRunner) Run(ctx context.Context, projectDir string, args ...string) (ComposeResult, error) {
	copied := append([]string(nil), args...)
	f.mu.Lock()
	f.runCalls = append(f.runCalls, composeRunCall{dir: projectDir, args: copied})
	fn := f.runFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, projectDir, copied)
	}
	return ComposeResult{ExitCode: 0}, nil
}

// StreamLogs 实现 ComposeRunner.StreamLogs，默认返回空日志流。
func (f *fakeComposeRunner) StreamLogs(ctx context.Context, projectDir string, args ...string) (io.ReadCloser, error) {
	copied := append([]string(nil), args...)
	f.mu.Lock()
	f.streamCalls = append(f.streamCalls, composeRunCall{dir: projectDir, args: copied})
	fn := f.streamFunc
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, projectDir, copied)
	}
	return io.NopCloser(strings.NewReader("")), nil
}

// snapshot 以加锁方式返回当前记录的调用快照。
func (f *fakeComposeRunner) snapshot() (runs, streams []composeRunCall, availableCount int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]composeRunCall(nil), f.runCalls...),
		append([]composeRunCall(nil), f.streamCalls...),
		f.availableCount
}

// writeManagedComposeProject 在 dataDir/compose/<name>/ 下创建 docker-compose.yml，
// 返回项目目录与文件绝对路径，便于测试断言。
func writeManagedComposeProject(t *testing.T, dataDir, name, content string) (dir, file string) {
	t.Helper()
	dir = filepath.Join(dataDir, "compose", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create compose project dir: %v", err)
	}
	file = filepath.Join(dir, composeFileName)
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatalf("write compose file: %v", err)
	}
	return dir, file
}

// TestListComposeProjectsManagedAndDiscovered 验证 GET /api/compose：
//   - 磁盘上存在 docker-compose.yml 的合法项目为 managed，未 up 也列出；
//   - 容器标签发现的外部项目为 managed=false 且 composeFile 为空；
//   - 容器按项目聚合，service 取自标签，runningCount 只统计 running 容器；
//   - 非 Compose 容器与非法名/无文件目录被忽略；
//   - 列表结果按项目名排序，空 containers 序列化为 [] 而非 null。
func TestListComposeProjectsManagedAndDiscovered(t *testing.T) {
	dataDir := t.TempDir()
	// demo 项目有运行中与已退出容器。
	writeManagedComposeProject(t, dataDir, composeTestProjectName, composeTestFileContent)
	// idle 项目只有管理文件、尚未 up，也应列出且 runningCount=0。
	writeManagedComposeProject(t, dataDir, "idle", composeTestFileContent)
	// 非法项目名（大写）即使有文件也不应被当作 managed 项目。
	if err := os.MkdirAll(filepath.Join(dataDir, "compose", "BadName"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "compose", "BadName", composeFileName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 缺少 docker-compose.yml 的目录不是 managed 项目。
	if err := os.MkdirAll(filepath.Join(dataDir, "compose", "nofile"), 0o700); err != nil {
		t.Fatal(err)
	}

	var gotPath string
	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			gotPath = path
			return decodeFixture(out, `[
				{"Id":"c1","Names":["/demo-web-1"],"State":"running","Status":"Up 1 minute","Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"web"}},
				{"Id":"c2","Names":["/demo-db-1"],"State":"exited","Status":"Exited (0)","Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"db"}},
				{"Id":"c3","Names":["/ext-app-1"],"State":"running","Status":"Up 5 seconds","Labels":{"com.docker.compose.project":"ext","com.docker.compose.service":"app"}},
				{"Id":"c4","Names":["/plain"],"State":"running","Status":"Up","Labels":{}}
			]`)
		},
	}
	app := NewApp(docker, dataDir, "", WithComposeRunner(&fakeComposeRunner{}))

	rec := serveAdmin(t, app, http.MethodGet, "/api/compose", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	if gotPath != "/containers/json?all=1" {
		t.Fatalf("docker Get path = %q, want /containers/json?all=1", gotPath)
	}

	var projects []ComposeProject
	if err := json.Unmarshal(rec.Body.Bytes(), &projects); err != nil {
		t.Fatalf("decode projects: %v (body=%q)", err, rec.Body.String())
	}
	// 按项目名排序应得到 demo、ext、idle；BadName 与 nofile 被忽略。
	gotNames := make([]string, 0, len(projects))
	byName := make(map[string]ComposeProject, len(projects))
	for _, p := range projects {
		gotNames = append(gotNames, p.Name)
		byName[p.Name] = p
	}
	if want := []string{"demo", "ext", "idle"}; !reflect.DeepEqual(gotNames, want) {
		t.Fatalf("project names = %v, want %v", gotNames, want)
	}

	demo := byName["demo"]
	if !demo.Managed || demo.ComposeFile != composeFileName {
		t.Fatalf("demo managed/composeFile = %v/%q, want true/%q", demo.Managed, demo.ComposeFile, composeFileName)
	}
	if demo.RunningCount != 1 {
		t.Fatalf("demo runningCount = %d, want 1", demo.RunningCount)
	}
	if len(demo.Containers) != 2 {
		t.Fatalf("demo containers = %+v, want 2", demo.Containers)
	}
	services := map[string]ComposeContainer{}
	for _, c := range demo.Containers {
		services[c.Service] = c
	}
	web, ok := services["web"]
	if !ok || web.ID != "c1" || web.Name != "demo-web-1" || web.State != "running" || web.Status != "Up 1 minute" {
		t.Fatalf("demo web container = %+v (found=%v)", web, ok)
	}
	db, ok := services["db"]
	if !ok || db.ID != "c2" || db.Name != "demo-db-1" || db.State != "exited" || db.Status != "Exited (0)" {
		t.Fatalf("demo db container = %+v (found=%v)", db, ok)
	}

	ext := byName["ext"]
	if ext.Managed || ext.ComposeFile != "" {
		t.Fatalf("ext managed/composeFile = %v/%q, want false/\"\"", ext.Managed, ext.ComposeFile)
	}
	if ext.RunningCount != 1 || len(ext.Containers) != 1 {
		t.Fatalf("ext runningCount/containers = %d/%+v, want 1 container", ext.RunningCount, ext.Containers)
	}
	if ext.Containers[0].Service != "app" || ext.Containers[0].Name != "ext-app-1" || ext.Containers[0].ID != "c3" {
		t.Fatalf("ext container = %+v", ext.Containers[0])
	}

	idle := byName["idle"]
	if !idle.Managed || idle.ComposeFile != composeFileName {
		t.Fatalf("idle managed/composeFile = %v/%q, want true/%q", idle.Managed, idle.ComposeFile, composeFileName)
	}
	if idle.RunningCount != 0 || len(idle.Containers) != 0 {
		t.Fatalf("idle runningCount/containers = %d/%+v, want 0/[]", idle.RunningCount, idle.Containers)
	}
	// 空容器列表必须序列化为 JSON 数组而不是 null。
	if !strings.Contains(rec.Body.String(), `"containers":[]`) {
		t.Fatalf("response should contain empty containers array, body=%q", rec.Body.String())
	}
}

// TestComposeRejectsSymlinkProjectDirectory 验证符号链接项目目录不会被当作 managed 项目：
//   - 扫描列表忽略该目录；
//   - 动作/删除接口返回 400 COMPOSE_NOT_MANAGED；
//   - 保存接口拒绝穿过符号链接写入外部目录，原外部文件保持不变。
func TestComposeRejectsSymlinkProjectDirectory(t *testing.T) {
	dataDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, composeFileName)
	if err := os.WriteFile(outsideFile, []byte(composeTestFileContent), 0o600); err != nil {
		t.Fatal(err)
	}
	composeDir := filepath.Join(dataDir, "compose")
	if err := os.MkdirAll(composeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(composeDir, "linked")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	if _, _, ok := managedComposeProject(dataDir, "linked"); ok {
		t.Fatal("managedComposeProject accepted symlink project directory")
	}
	projects, err := scanManagedComposeProjects(dataDir)
	if err != nil {
		t.Fatalf("scanManagedComposeProjects: %v", err)
	}
	if _, exists := projects["linked"]; exists {
		t.Fatal("scanManagedComposeProjects listed symlink project directory")
	}

	docker := &fakeDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			return decodeFixture(out, `[]`)
		},
	}
	app := NewApp(docker, dataDir, "", WithComposeRunner(&fakeComposeRunner{}))
	rec := serveAdmin(t, app, http.MethodGet, "/api/compose", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"linked"`) {
		t.Fatalf("list response should not contain symlink project: %q", rec.Body.String())
	}

	rec = serveAdmin(t, app, http.MethodPost, "/api/compose/linked/up", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("action status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
	}
	if code, _ := decodeErrorEnvelope(t, rec.Body.Bytes()); code != "COMPOSE_NOT_MANAGED" {
		t.Fatalf("action error code = %q, want COMPOSE_NOT_MANAGED", code)
	}

	body, err := json.Marshal(map[string]string{
		"name":        "linked",
		"composeFile": "services:\n  app:\n    image: busybox\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = serveAdmin(t, app, http.MethodPost, "/api/compose", string(body))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("save status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(outsideFile)
	if err != nil {
		t.Fatalf("read outside file: %v", err)
	}
	if string(got) != composeTestFileContent {
		t.Fatalf("outside compose file overwritten via symlink: %q", string(got))
	}
}

// TestSaveComposeProjectWritesFile 验证 POST /api/compose：
//   - 合法请求写入 dataDir/compose/<name>/docker-compose.yml，目录 0700、文件 0600；
//   - 非法项目名、空/空白内容、超过 1 MiB 的内容返回 400 BAD_REQUEST 且不创建项目文件；
//   - 再次保存同名项目会覆盖已有文件。
func TestSaveComposeProjectWritesFile(t *testing.T) {
	t.Run("valid save writes file with permissions", func(t *testing.T) {
		dataDir := t.TempDir()
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(&fakeComposeRunner{}))
		body, err := json.Marshal(map[string]string{
			"name":        composeTestProjectName,
			"composeFile": composeTestFileContent,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var resp struct {
			Name        string `json:"name"`
			ComposeFile string `json:"composeFile"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v (body=%q)", err, rec.Body.String())
		}
		if resp.Name != composeTestProjectName || resp.ComposeFile != composeFileName {
			t.Fatalf("response = %+v, want name=%q composeFile=%q", resp, composeTestProjectName, composeFileName)
		}

		dir := filepath.Join(dataDir, "compose", composeTestProjectName)
		file := filepath.Join(dir, composeFileName)
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read saved compose file: %v", err)
		}
		if string(got) != composeTestFileContent {
			t.Fatalf("saved content = %q, want %q", string(got), composeTestFileContent)
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat project dir: %v", err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Fatalf("project dir perm = %o, want 700", perm)
		}
		fileInfo, err := os.Stat(file)
		if err != nil {
			t.Fatalf("stat compose file: %v", err)
		}
		if perm := fileInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("compose file perm = %o, want 600", perm)
		}
	})

	t.Run("overwrite existing project file", func(t *testing.T) {
		dataDir := t.TempDir()
		writeManagedComposeProject(t, dataDir, composeTestProjectName, "services: {}\n")
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(&fakeComposeRunner{}))
		const updated = "services:\n  app:\n    image: busybox\n"
		body, err := json.Marshal(map[string]string{
			"name":        composeTestProjectName,
			"composeFile": updated,
		})
		if err != nil {
			t.Fatal(err)
		}
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose", string(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		got, err := os.ReadFile(filepath.Join(dataDir, "compose", composeTestProjectName, composeFileName))
		if err != nil {
			t.Fatalf("read overwritten compose file: %v", err)
		}
		if string(got) != updated {
			t.Fatalf("content = %q, want %q", string(got), updated)
		}
	})

	t.Run("invalid inputs rejected without writing", func(t *testing.T) {
		cases := []struct {
			name        string
			projectName string
			content     string
		}{
			{name: "dotdot name", projectName: "..", content: composeTestFileContent},
			{name: "uppercase name", projectName: "Demo", content: composeTestFileContent},
			{name: "slash name", projectName: "a/b", content: composeTestFileContent},
			{name: "leading hyphen name", projectName: "-demo", content: composeTestFileContent},
			{name: "empty name", projectName: "", content: composeTestFileContent},
			{name: "empty content", projectName: composeTestProjectName, content: ""},
			{name: "whitespace content", projectName: composeTestProjectName, content: " \n\t"},
			{name: "oversized content", projectName: composeTestProjectName, content: strings.Repeat("a", (1<<20)+1)},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dataDir := t.TempDir()
				app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(&fakeComposeRunner{}))
				body, err := json.Marshal(map[string]string{
					"name":        tc.projectName,
					"composeFile": tc.content,
				})
				if err != nil {
					t.Fatal(err)
				}
				rec := serveAdmin(t, app, http.MethodPost, "/api/compose", string(body))
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
				}
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != "BAD_REQUEST" || msg == "" {
					t.Fatalf("error = %q/%q, want BAD_REQUEST with message", code, msg)
				}
				// 任何非法请求都不应创建 compose 根目录或项目文件。
				if _, err := os.Stat(filepath.Join(dataDir, "compose")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("compose dir should not exist after rejected request, stat err=%v", err)
				}
			})
		}
	})
}

// TestComposeActionsArgsAndManagedCheck 验证 POST /api/compose/{name}/{action}：
//   - up/down/stop/start/restart/build 构造固定 argv（up 追加 -d），项目目录与真实文件路径正确；
//   - 每次动作先调用 Available；runner 非零退出码仍返回 200 与 ComposeResult；
//   - 非 managed 项目返回 400 COMPOSE_NOT_MANAGED；CLI 不可用返回 503 COMPOSE_UNAVAILABLE；
//   - 非法名 400、未知动作 404、runner 执行错误（超时等）返回 502 COMPOSE_FAILED；
//   - 动作上下文带 120s 超时。
func TestComposeActionsArgsAndManagedCheck(t *testing.T) {
	dataDir := t.TempDir()
	dir, file := writeManagedComposeProject(t, dataDir, composeTestProjectName, composeTestFileContent)

	actions := []struct {
		action   string
		wantArgs []string
	}{
		{action: "up", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "up", "-d"}},
		{action: "down", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "down"}},
		{action: "stop", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "stop"}},
		{action: "start", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "start"}},
		{action: "restart", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "restart"}},
		{action: "build", wantArgs: []string{"-p", composeTestProjectName, "-f", file, "build"}},
	}
	for _, tc := range actions {
		t.Run(tc.action, func(t *testing.T) {
			var deadline time.Time
			var hasDeadline bool
			runner := &fakeComposeRunner{
				runFunc: func(ctx context.Context, projectDir string, args []string) (ComposeResult, error) {
					deadline, hasDeadline = ctx.Deadline()
					return ComposeResult{ExitCode: 7, Stdout: "out", Stderr: "err"}, nil
				},
			}
			app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
			rec := serveAdmin(t, app, http.MethodPost, "/api/compose/"+composeTestProjectName+"/"+tc.action, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
			}
			var result ComposeResult
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatalf("decode ComposeResult: %v (body=%q)", err, rec.Body.String())
			}
			if result.ExitCode != 7 || result.Stdout != "out" || result.Stderr != "err" {
				t.Fatalf("result = %+v, want exitCode=7 stdout=out stderr=err", result)
			}
			runs, _, availableCount := runner.snapshot()
			if availableCount != 1 {
				t.Fatalf("Available called %d times, want 1", availableCount)
			}
			if len(runs) != 1 {
				t.Fatalf("Run called %d times, want 1", len(runs))
			}
			if runs[0].dir != dir {
				t.Fatalf("Run dir = %q, want %q", runs[0].dir, dir)
			}
			if !reflect.DeepEqual(runs[0].args, tc.wantArgs) {
				t.Fatalf("Run args = %v, want %v", runs[0].args, tc.wantArgs)
			}
			if !hasDeadline {
				t.Fatal("Run context has no deadline, want ~120s timeout")
			}
			remaining := time.Until(deadline)
			if remaining <= 110*time.Second || remaining > 121*time.Second {
				t.Fatalf("Run context deadline in %s, want ~120s", remaining)
			}
		})
	}

	t.Run("non-managed project rejected", func(t *testing.T) {
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose/ext/up", "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_NOT_MANAGED" {
			t.Fatalf("error code = %q, want COMPOSE_NOT_MANAGED", code)
		}
		runs, _, _ := runner.snapshot()
		if len(runs) != 0 {
			t.Fatalf("Run called %d times for non-managed project, want 0", len(runs))
		}
	})

	t.Run("runner unavailable returns 503", func(t *testing.T) {
		runner := &fakeComposeRunner{availableErr: errors.New("docker compose not found")}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose/"+composeTestProjectName+"/up", "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_UNAVAILABLE" {
			t.Fatalf("error code = %q, want COMPOSE_UNAVAILABLE", code)
		}
		runs, _, availableCount := runner.snapshot()
		if availableCount != 1 {
			t.Fatalf("Available called %d times, want 1", availableCount)
		}
		if len(runs) != 0 {
			t.Fatalf("Run called %d times while unavailable, want 0", len(runs))
		}
	})

	t.Run("invalid project name returns 400", func(t *testing.T) {
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose/BadName/up", "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "BAD_REQUEST" {
			t.Fatalf("error code = %q, want BAD_REQUEST", code)
		}
	})

	t.Run("unknown action returns 404", func(t *testing.T) {
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose/"+composeTestProjectName+"/rm", "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "NOT_FOUND" {
			t.Fatalf("error code = %q, want NOT_FOUND", code)
		}
	})

	t.Run("runner error returns 502", func(t *testing.T) {
		runner := &fakeComposeRunner{
			runFunc: func(ctx context.Context, projectDir string, args []string) (ComposeResult, error) {
				return ComposeResult{ExitCode: 1, Stdout: "partial"}, context.DeadlineExceeded
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodPost, "/api/compose/"+composeTestProjectName+"/up", "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_FAILED" {
			t.Fatalf("error code = %q, want COMPOSE_FAILED", code)
		}
	})
}

// trackingReadCloser 包装字符串读取器并记录 Close 是否被调用。
type trackingReadCloser struct {
	io.Reader
	closeOnce sync.Once
	closed    chan struct{}
}

// newTrackingReadCloser 创建可观测 Close 的日志流。
func newTrackingReadCloser(content string) *trackingReadCloser {
	return &trackingReadCloser{
		Reader: strings.NewReader(content),
		closed: make(chan struct{}),
	}
}

// Close 关闭流并通知等待方。
func (r *trackingReadCloser) Close() error {
	r.closeOnce.Do(func() { close(r.closed) })
	return nil
}

// composeFailingReadCloser 先返回固定内容，再返回错误，用于验证日志流错误帧。
type composeFailingReadCloser struct {
	data []byte
	err  error
}

// Read 首次返回 data，随后返回 err。
func (r *composeFailingReadCloser) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

// Close 实现 io.Closer。
func (r *composeFailingReadCloser) Close() error { return nil }

// composeChunkedReadCloser 把固定内容按指定大小分多次 Read 返回，用于验证分块读取。
type composeChunkedReadCloser struct {
	// data 是剩余待返回的字节。
	data []byte
	// chunkSize 是每次 Read 最多返回的字节数。
	chunkSize int
}

// Read 每次最多返回 chunkSize 字节，数据耗尽后返回 io.EOF。
func (r *composeChunkedReadCloser) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := r.chunkSize
	if n <= 0 || n > len(p) {
		n = len(p)
	}
	if n > len(r.data) {
		n = len(r.data)
	}
	copy(p[:n], r.data[:n])
	r.data = r.data[n:]
	return n, nil
}

// Close 实现 io.Closer。
func (r *composeChunkedReadCloser) Close() error { return nil }

// TestComposeLogsWS 验证 WS GET /api/compose/{name}/logs：
//   - managed 项目升级后调用 StreamLogs 并传固定参数；
//   - 合并输出逐行推 log 帧（stream=stdout），结束时推 end 并关闭 reader；
//   - 默认 tail/tail 参数与 --follow 开关正确；
//   - 非 managed 项目在升级前返回 400 COMPOSE_NOT_MANAGED；
//   - CLI 不可用返回 503 COMPOSE_UNAVAILABLE；
//   - 日志流错误推 error 帧（COMPOSE_FAILED）。
func TestComposeLogsWS(t *testing.T) {
	dataDir := t.TempDir()
	dir, file := writeManagedComposeProject(t, dataDir, composeTestProjectName, composeTestFileContent)

	t.Run("streams log lines and end frame", func(t *testing.T) {
		stream := newTrackingReadCloser("line one\nline two\n")
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return stream, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1&tail=200")
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 2 {
			t.Fatalf("log count = %d, want 2 (%+v)", len(logs), logs)
		}
		if logs[0].Type != "log" || logs[0].Stream != "stdout" || logs[0].Text != "line one" {
			t.Fatalf("logs[0] = %+v, want stdout line one", logs[0])
		}
		if logs[1].Type != "log" || logs[1].Stream != "stdout" || logs[1].Text != "line two" {
			t.Fatalf("logs[1] = %+v, want stdout line two", logs[1])
		}

		// 即使客户端已收到 end，服务端清理协程可能稍晚关闭 reader，这里短暂等待。
		select {
		case <-stream.closed:
		case <-time.After(time.Second):
			t.Fatal("StreamLogs reader was not closed after stream end")
		}

		_, streams, availableCount := runner.snapshot()
		if availableCount != 1 {
			t.Fatalf("Available called %d times, want 1", availableCount)
		}
		if len(streams) != 1 {
			t.Fatalf("StreamLogs called %d times, want 1", len(streams))
		}
		if streams[0].dir != dir {
			t.Fatalf("StreamLogs dir = %q, want %q", streams[0].dir, dir)
		}
		wantArgs := []string{"-p", composeTestProjectName, "-f", file, "logs", "--tail", "200", "--follow", "--no-color"}
		if !reflect.DeepEqual(streams[0].args, wantArgs) {
			t.Fatalf("StreamLogs args = %v, want %v", streams[0].args, wantArgs)
		}
	})

	t.Run("follow false omits follow flag", func(t *testing.T) {
		stream := newTrackingReadCloser("only line\n")
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return stream, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=0&tail=50")
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 1 || logs[0].Text != "only line" {
			t.Fatalf("logs = %+v, want one 'only line'", logs)
		}
		_, streams, _ := runner.snapshot()
		if len(streams) != 1 {
			t.Fatalf("StreamLogs called %d times, want 1", len(streams))
		}
		wantArgs := []string{"-p", composeTestProjectName, "-f", file, "logs", "--tail", "50", "--no-color"}
		if !reflect.DeepEqual(streams[0].args, wantArgs) {
			t.Fatalf("StreamLogs args = %v, want %v", streams[0].args, wantArgs)
		}
	})

	t.Run("overlong line without newline is truncated to maxLogLineBytes", func(t *testing.T) {
		// 超过单行上限且全程没有换行；分块返回以模拟管道逐段到达。
		longLine := strings.Repeat("a", maxLogLineBytes*2+123)
		stream := &composeChunkedReadCloser{data: []byte(longLine), chunkSize: 4096}
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return stream, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1&tail=10")
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 1 {
			t.Fatalf("log count = %d, want 1 truncated line", len(logs))
		}
		if len(logs[0].Text) != maxLogLineBytes {
			t.Fatalf("truncated line length = %d, want %d", len(logs[0].Text), maxLogLineBytes)
		}
		if logs[0].Stream != "stdout" || logs[0].Text != strings.Repeat("a", maxLogLineBytes) {
			t.Fatalf("truncated line stream/content mismatch: stream=%q len=%d", logs[0].Stream, len(logs[0].Text))
		}
	})

	t.Run("overlong line discards remainder until newline", func(t *testing.T) {
		// 超长行之后应有换行，再跟一条正常行；截断后剩余部分必须被丢弃直到换行。
		content := strings.Repeat("b", maxLogLineBytes+100) + "\nafter\n"
		stream := &composeChunkedReadCloser{data: []byte(content), chunkSize: 1024}
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return stream, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1&tail=10")
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 2 {
			t.Fatalf("log count = %d, want truncated line + after", len(logs))
		}
		if len(logs[0].Text) != maxLogLineBytes {
			t.Fatalf("truncated line length = %d, want %d", len(logs[0].Text), maxLogLineBytes)
		}
		if logs[1].Text != "after" {
			t.Fatalf("line after overlong = %q, want after", logs[1].Text)
		}
	})

	t.Run("multi-chunk stream and EOF flush partial line", func(t *testing.T) {
		// 按 3 字节分块，覆盖跨块的行与文件末尾无换行的残留行。
		content := "first\nsecond part\nfinal-no-newline"
		stream := &composeChunkedReadCloser{data: []byte(content), chunkSize: 3}
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return stream, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1&tail=10")
		logs := readLogFrames(t, conn, 2*time.Second)
		if len(logs) != 3 {
			t.Fatalf("log count = %d, want 3 (%+v)", len(logs), logs)
		}
		wantTexts := []string{"first", "second part", "final-no-newline"}
		for i, want := range wantTexts {
			if logs[i].Type != "log" || logs[i].Stream != "stdout" || logs[i].Text != want {
				t.Fatalf("logs[%d] = %+v, want stdout %q", i, logs[i], want)
			}
		}
	})

	t.Run("non-managed project rejected before upgrade", func(t *testing.T) {
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/compose/ext/logs?follow=1", "")
		if err == nil {
			_ = conn.Close()
			t.Fatal("websocket upgrade unexpectedly succeeded for non-managed project")
		}
		if resp == nil {
			t.Fatalf("missing HTTP response: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read error body: %v", err)
		}
		code, _ := decodeErrorEnvelope(t, body)
		if code != "COMPOSE_NOT_MANAGED" {
			t.Fatalf("error code = %q, want COMPOSE_NOT_MANAGED", code)
		}
		if _, streams, _ := runner.snapshot(); len(streams) != 0 {
			t.Fatalf("StreamLogs called %d times, want 0", len(streams))
		}
	})

	t.Run("unavailable runner rejected before upgrade", func(t *testing.T) {
		runner := &fakeComposeRunner{availableErr: errors.New("missing")}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn, resp, err := dialWSWithOrigin(srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1", "")
		if err == nil {
			_ = conn.Close()
			t.Fatal("websocket upgrade unexpectedly succeeded when CLI unavailable")
		}
		if resp == nil {
			t.Fatalf("missing HTTP response: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read error body: %v", err)
		}
		code, _ := decodeErrorEnvelope(t, body)
		if code != "COMPOSE_UNAVAILABLE" {
			t.Fatalf("error code = %q, want COMPOSE_UNAVAILABLE", code)
		}
	})

	t.Run("stream error sends error frame", func(t *testing.T) {
		streamErr := errors.New("compose logs failed")
		runner := &fakeComposeRunner{
			streamFunc: func(ctx context.Context, projectDir string, args []string) (io.ReadCloser, error) {
				return &composeFailingReadCloser{data: []byte("partial\n"), err: streamErr}, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		srv := httptest.NewServer(app.Handler())
		defer srv.Close()

		conn := dialAdminWS(t, srv.URL, "/api/compose/"+composeTestProjectName+"/logs?follow=1&tail=10")
		if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("read first frame: %v", err)
		}
		var first wsLogTestMessage
		if err := json.Unmarshal(data, &first); err != nil {
			t.Fatalf("decode first frame %q: %v", data, err)
		}
		if first.Type != "log" || first.Text != "partial" {
			t.Fatalf("first frame = %+v, want log partial", first)
		}
		_, data, err = conn.ReadMessage()
		if err != nil {
			t.Fatalf("read error frame: %v", err)
		}
		var second wsLogTestMessage
		if err := json.Unmarshal(data, &second); err != nil {
			t.Fatalf("decode error frame %q: %v", data, err)
		}
		if second.Type != "error" || second.Code != "COMPOSE_FAILED" || second.Message == "" {
			t.Fatalf("second frame = %+v, want error COMPOSE_FAILED", second)
		}
	})
}

// TestDeleteCompose 验证 DELETE /api/compose/{name}：
//   - 运行 down 并返回 ComposeResult；
//   - files=1 时在 down 后删除项目目录（即使 down 退出码非零）；
//   - 未带 files=1 时保留项目目录；
//   - 非 managed 项目 400 COMPOSE_NOT_MANAGED、CLI 不可用 503 COMPOSE_UNAVAILABLE、
//     非法 files 参数 400 BAD_REQUEST、runner 执行错误 502 COMPOSE_FAILED 且不删除目录。
func TestDeleteCompose(t *testing.T) {
	newManagedSetup := func(t *testing.T) (dataDir, dir, file string) {
		t.Helper()
		dataDir = t.TempDir()
		dir, file = writeManagedComposeProject(t, dataDir, composeTestProjectName, composeTestFileContent)
		return dataDir, dir, file
	}

	t.Run("files=1 runs down and removes project dir", func(t *testing.T) {
		dataDir, dir, file := newManagedSetup(t)
		runner := &fakeComposeRunner{
			runFunc: func(ctx context.Context, projectDir string, args []string) (ComposeResult, error) {
				return ComposeResult{ExitCode: 0, Stdout: "removed", Stderr: ""}, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName+"?files=1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var result ComposeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode ComposeResult: %v (body=%q)", err, rec.Body.String())
		}
		if result.ExitCode != 0 || result.Stdout != "removed" {
			t.Fatalf("result = %+v, want exitCode=0 stdout=removed", result)
		}
		runs, _, availableCount := runner.snapshot()
		if availableCount != 1 {
			t.Fatalf("Available called %d times, want 1", availableCount)
		}
		if len(runs) != 1 {
			t.Fatalf("Run called %d times, want 1", len(runs))
		}
		if runs[0].dir != dir {
			t.Fatalf("Run dir = %q, want %q", runs[0].dir, dir)
		}
		wantArgs := []string{"-p", composeTestProjectName, "-f", file, "down"}
		if !reflect.DeepEqual(runs[0].args, wantArgs) {
			t.Fatalf("Run args = %v, want %v", runs[0].args, wantArgs)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("project dir should be removed, stat err=%v", err)
		}
	})

	t.Run("without files keeps project dir", func(t *testing.T) {
		dataDir, dir, file := newManagedSetup(t)
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("project dir should remain without files=1: %v", err)
		}
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("compose file should remain without files=1: %v", err)
		}
		runs, _, _ := runner.snapshot()
		if len(runs) != 1 {
			t.Fatalf("Run called %d times, want 1", len(runs))
		}
		wantArgs := []string{"-p", composeTestProjectName, "-f", file, "down"}
		if !reflect.DeepEqual(runs[0].args, wantArgs) {
			t.Fatalf("Run args = %v, want %v", runs[0].args, wantArgs)
		}
	})

	t.Run("nonzero down exit still removes dir with files=1", func(t *testing.T) {
		dataDir, dir, _ := newManagedSetup(t)
		runner := &fakeComposeRunner{
			runFunc: func(ctx context.Context, projectDir string, args []string) (ComposeResult, error) {
				return ComposeResult{ExitCode: 2, Stderr: "some containers gone"}, nil
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName+"?files=1", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
		}
		var result ComposeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode ComposeResult: %v", err)
		}
		if result.ExitCode != 2 || result.Stderr != "some containers gone" {
			t.Fatalf("result = %+v, want exitCode=2 stderr preserved", result)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("project dir should be removed even when down exits nonzero, stat err=%v", err)
		}
	})

	t.Run("non-managed rejected", func(t *testing.T) {
		dataDir := t.TempDir()
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/ext?files=1", "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_NOT_MANAGED" {
			t.Fatalf("error code = %q, want COMPOSE_NOT_MANAGED", code)
		}
		if runs, _, _ := runner.snapshot(); len(runs) != 0 {
			t.Fatalf("Run called %d times, want 0", len(runs))
		}
	})

	t.Run("runner unavailable returns 503 and keeps dir", func(t *testing.T) {
		dataDir, dir, _ := newManagedSetup(t)
		runner := &fakeComposeRunner{availableErr: errors.New("missing")}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName+"?files=1", "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_UNAVAILABLE" {
			t.Fatalf("error code = %q, want COMPOSE_UNAVAILABLE", code)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("project dir should remain when CLI unavailable: %v", err)
		}
	})

	t.Run("runner error returns 502 and keeps dir", func(t *testing.T) {
		dataDir, dir, _ := newManagedSetup(t)
		runner := &fakeComposeRunner{
			runFunc: func(ctx context.Context, projectDir string, args []string) (ComposeResult, error) {
				return ComposeResult{ExitCode: 1}, errors.New("command failed to start")
			},
		}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName+"?files=1", "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "COMPOSE_FAILED" {
			t.Fatalf("error code = %q, want COMPOSE_FAILED", code)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("project dir should remain when down fails: %v", err)
		}
	})

	t.Run("invalid files query rejected", func(t *testing.T) {
		dataDir, dir, _ := newManagedSetup(t)
		runner := &fakeComposeRunner{}
		app := NewApp(&fakeDockerAPI{}, dataDir, "", WithComposeRunner(runner))
		rec := serveAdmin(t, app, http.MethodDelete, "/api/compose/"+composeTestProjectName+"?files=2", "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
		}
		code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
		if code != "BAD_REQUEST" {
			t.Fatalf("error code = %q, want BAD_REQUEST", code)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("project dir should remain for invalid query: %v", err)
		}
		if runs, _, _ := runner.snapshot(); len(runs) != 0 {
			t.Fatalf("Run called %d times, want 0", len(runs))
		}
	})
}

// writeExecutableScript 在临时目录写入带 0700 权限的测试脚本。
func writeExecutableScript(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-docker")
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

// TestComposeCLIRunAndStreamLogs 验证真实 ComposeCLI 的进程封装：
//   - 缺少 docker 二进制时 Available/Run/StreamLogs 返回错误；
//   - Available 执行 `docker compose version` 并反映退出码；
//   - Run 固定加 `compose` 前缀、在项目目录执行，非零退出返回 ComposeResult 与 nil error；
//   - StreamLogs 合并 stdout/stderr 输出，Close 后可安全重复调用。
func TestComposeCLIRunAndStreamLogs(t *testing.T) {
	t.Run("missing binary returns errors", func(t *testing.T) {
		cli := &ComposeCLI{bin: ""}
		if err := cli.Available(context.Background()); err == nil {
			t.Fatal("Available should fail when docker binary is missing")
		}
		if _, err := cli.Run(context.Background(), t.TempDir(), "-p", "demo", "up"); err == nil {
			t.Fatal("Run should fail when docker binary is missing")
		}
		if _, err := cli.StreamLogs(context.Background(), t.TempDir(), "-p", "demo", "logs"); err == nil {
			t.Fatal("StreamLogs should fail when docker binary is missing")
		}
	})

	t.Run("available and run use compose prefix and project dir", func(t *testing.T) {
		script := writeExecutableScript(t, `#!/bin/sh
if [ "$1" = "compose" ] && [ "$2" = "version" ]; then
  echo "Docker Compose version v2.29.0"
  exit 0
fi
echo "stdout:$*"
echo "stderr:$(pwd)" >&2
exit 3
`)
		cli := &ComposeCLI{bin: script}
		if err := cli.Available(context.Background()); err != nil {
			t.Fatalf("Available error = %v, want nil", err)
		}
		projectDir := t.TempDir()
		result, err := cli.Run(context.Background(), projectDir, "-p", "demo", "-f", "docker-compose.yml", "up", "-d")
		if err != nil {
			t.Fatalf("Run error = %v, want nil for nonzero exit", err)
		}
		if result.ExitCode != 3 {
			t.Fatalf("ExitCode = %d, want 3", result.ExitCode)
		}
		wantStdout := "stdout:compose -p demo -f docker-compose.yml up -d\n"
		if result.Stdout != wantStdout {
			t.Fatalf("Stdout = %q, want %q", result.Stdout, wantStdout)
		}
		wantStderr := "stderr:" + projectDir + "\n"
		if result.Stderr != wantStderr {
			t.Fatalf("Stderr = %q, want %q", result.Stderr, wantStderr)
		}
	})

	t.Run("stream logs merges output and close is idempotent", func(t *testing.T) {
		script := writeExecutableScript(t, `#!/bin/sh
if [ "$1" = "compose" ] && [ "$2" = "version" ]; then
  echo "failure" >&2
  exit 1
fi
echo "first"
echo "second-stderr" >&2
echo "third"
exit 0
`)
		cli := &ComposeCLI{bin: script}
		if err := cli.Available(context.Background()); err == nil {
			t.Fatal("Available should fail when docker compose version exits nonzero")
		}
		projectDir := t.TempDir()
		reader, err := cli.StreamLogs(context.Background(), projectDir, "-p", "demo", "logs")
		if err != nil {
			t.Fatalf("StreamLogs error = %v", err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("read stream: %v", err)
		}
		text := string(data)
		for _, want := range []string{"first\n", "second-stderr\n", "third\n"} {
			if !strings.Contains(text, want) {
				t.Fatalf("stream output %q missing %q", text, want)
			}
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("first Close error = %v", err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("second Close error = %v", err)
		}
	})
}
