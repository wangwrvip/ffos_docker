package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestListNetworks 验证 GET /api/networks：
//   - 调用 Docker GET /networks；
//   - 映射 id/name/driver/scope/subnet/gateway/containers；
//   - IPAM.Config 缺失时 subnet/gateway 为空串，Containers 为 nil 时数量为 0。
func TestListNetworks(t *testing.T) {
	fixture := `[
		{
			"Id": "net1",
			"Name": "bridge",
			"Driver": "bridge",
			"Scope": "local",
			"IPAM": {
				"Driver": "default",
				"Config": [{"Subnet": "172.17.0.0/16", "Gateway": "172.17.0.1"}]
			},
			"Containers": {
				"c1": {"Name": "web", "IPv4Address": "172.17.0.2/16"},
				"c2": {"Name": "db", "IPv4Address": "172.17.0.3/16"}
			}
		},
		{
			"Id": "net2",
			"Name": "mynet",
			"Driver": "macvlan",
			"Scope": "local",
			"IPAM": {"Config": []},
			"Containers": null
		}
	]`

	docker := &recordingDockerAPI{
		getFunc: func(ctx context.Context, path string, out any) error {
			if path != "/networks" {
				return errors.New("unexpected path: " + path)
			}
			return decodeFixture(out, fixture)
		},
	}
	app := NewApp(docker, "", "")
	rec := serveAdmin(t, app, http.MethodGet, "/api/networks", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	calls := docker.snapshotCalls()
	if len(calls) != 1 || calls[0].Method != http.MethodGet || calls[0].Path != "/networks" {
		t.Fatalf("docker calls = %+v, want single GET /networks", calls)
	}

	var got []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Driver     string `json:"driver"`
		Scope      string `json:"scope"`
		Subnet     string `json:"subnet"`
		Gateway    string `json:"gateway"`
		Containers int    `json:"containers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode network list: %v (body=%q)", err, rec.Body.String())
	}
	if len(got) != 2 {
		t.Fatalf("len(networks) = %d, want 2", len(got))
	}
	first := got[0]
	if first.ID != "net1" || first.Name != "bridge" || first.Driver != "bridge" || first.Scope != "local" {
		t.Fatalf("first network basic fields = %+v", first)
	}
	if first.Subnet != "172.17.0.0/16" || first.Gateway != "172.17.0.1" || first.Containers != 2 {
		t.Fatalf("first network ipam/containers = %+v", first)
	}
	second := got[1]
	if second.ID != "net2" || second.Name != "mynet" || second.Driver != "macvlan" || second.Scope != "local" {
		t.Fatalf("second network basic fields = %+v", second)
	}
	if second.Subnet != "" || second.Gateway != "" || second.Containers != 0 {
		t.Fatalf("second network ipam/containers = %+v, want empty/0", second)
	}
}

// TestCreateNetworkValidationAndMapping 验证 POST /api/networks：
//   - 合法请求映射为 Docker 网络创建请求体（默认 driver bridge；有 subnet 时写入 IPAM.Config）；
//   - 返回 201 {"id": "..."}；
//   - 非法 name/driver/subnet/JSON 返回 400 且不调用 Docker。
func TestCreateNetworkValidationAndMapping(t *testing.T) {
	t.Run("最小请求默认driver为bridge且不带IPAM", func(t *testing.T) {
		docker := &recordingDockerAPI{
			postFunc: func(ctx context.Context, path string, body any, out any) error {
				return decodeFixture(out, `{"Id":"net-123"}`)
			},
		}
		app := NewApp(docker, "", "")
		rec := serveAdmin(t, app, http.MethodPost, "/api/networks", `{"name":"mynet"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}
		var resp struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode create network response: %v", err)
		}
		if resp.ID != "net-123" {
			t.Fatalf("response id = %q, want net-123", resp.ID)
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Method != http.MethodPost || calls[0].Path != "/networks/create" {
			t.Fatalf("docker calls = %+v, want single POST /networks/create", calls)
		}
		raw, err := json.Marshal(calls[0].Body)
		if err != nil {
			t.Fatalf("marshal network create body: %v", err)
		}
		var body struct {
			Name   string `json:"Name"`
			Driver string `json:"Driver"`
			IPAM   *struct {
				Config []struct {
					Subnet string `json:"Subnet"`
				} `json:"Config"`
			} `json:"IPAM"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode network create body: %v (raw=%s)", err, raw)
		}
		if body.Name != "mynet" || body.Driver != "bridge" {
			t.Fatalf("Name/Driver = %q/%q, want mynet/bridge", body.Name, body.Driver)
		}
		if body.IPAM != nil {
			t.Fatalf("IPAM should be omitted when subnet empty: %s", raw)
		}
	})

	t.Run("指定driver与subnet", func(t *testing.T) {
		docker := &recordingDockerAPI{
			postFunc: func(ctx context.Context, path string, body any, out any) error {
				return decodeFixture(out, `{"Id":"net-456"}`)
			},
		}
		app := NewApp(docker, "", "")
		rec := serveAdmin(t, app, http.MethodPost, "/api/networks",
			`{"name":"mynet","driver":"macvlan","subnet":"10.20.0.0/24"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%q)", rec.Code, rec.Body.String())
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Path != "/networks/create" {
			t.Fatalf("docker calls = %+v, want single POST /networks/create", calls)
		}
		raw, err := json.Marshal(calls[0].Body)
		if err != nil {
			t.Fatalf("marshal network create body: %v", err)
		}
		var body struct {
			Name   string `json:"Name"`
			Driver string `json:"Driver"`
			IPAM   struct {
				Config []struct {
					Subnet string `json:"Subnet"`
				} `json:"Config"`
			} `json:"IPAM"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode network create body: %v (raw=%s)", err, raw)
		}
		if body.Name != "mynet" || body.Driver != "macvlan" {
			t.Fatalf("Name/Driver = %q/%q, want mynet/macvlan", body.Name, body.Driver)
		}
		if len(body.IPAM.Config) != 1 || body.IPAM.Config[0].Subnet != "10.20.0.0/24" {
			t.Fatalf("IPAM.Config = %+v, want subnet 10.20.0.0/24", body.IPAM.Config)
		}
	})

	t.Run("合法driver白名单", func(t *testing.T) {
		for _, driver := range []string{"bridge", "overlay", "macvlan", "ipvlan"} {
			docker := &recordingDockerAPI{
				postFunc: func(ctx context.Context, path string, body any, out any) error {
					return decodeFixture(out, `{"Id":"net-ok"}`)
				},
			}
			app := NewApp(docker, "", "")
			rec := serveAdmin(t, app, http.MethodPost, "/api/networks",
				`{"name":"mynet","driver":"`+driver+`"}`)
			if rec.Code != http.StatusCreated {
				t.Fatalf("driver %q status = %d, want 201 (body=%q)", driver, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("非法请求返回400且不调用Docker", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "name缺失", body: `{}`},
			{name: "name为空", body: `{"name":""}`},
			{name: "name以连字符开头", body: `{"name":"-bad"}`},
			{name: "name含斜杠", body: `{"name":"bad/name"}`},
			{name: "name含空格", body: `{"name":"bad name"}`},
			{name: "name超过128字节", body: `{"name":"` + strings.Repeat("a", 129) + `"}`},
			{name: "driver不在白名单", body: `{"name":"mynet","driver":"host"}`},
			{name: "driver大小写不符", body: `{"name":"mynet","driver":"Bridge"}`},
			{name: "subnet缺前缀", body: `{"name":"mynet","subnet":"10.0.0.0"}`},
			{name: "subnet非法", body: `{"name":"mynet","subnet":"not-a-cidr"}`},
			{name: "subnet地址非法", body: `{"name":"mynet","subnet":"999.0.0.0/24"}`},
			{name: "未知字段", body: `{"name":"mynet","unknown":true}`},
			{name: "非法JSON", body: `{`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				docker := &recordingDockerAPI{}
				app := NewApp(docker, "", "")
				rec := serveAdmin(t, app, http.MethodPost, "/api/networks", tc.body)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400 (body=%q)", rec.Code, rec.Body.String())
				}
				code, msg := decodeErrorEnvelope(t, rec.Body.Bytes())
				if code != "BAD_REQUEST" || msg == "" {
					t.Fatalf("error = %q %q, want BAD_REQUEST with message", code, msg)
				}
				if calls := docker.snapshotCalls(); len(calls) != 0 {
					t.Fatalf("docker must not be called: %+v", calls)
				}
			})
		}
	})
}

// TestDeleteNetwork 验证 DELETE /api/networks/{id}：
//   - 合法 id 调用 Docker DELETE /networks/{id} 并返回 204；
//   - 非法 id 返回 400 且不调用 Docker。
func TestDeleteNetwork(t *testing.T) {
	t.Run("删除网络", func(t *testing.T) {
		docker := &recordingDockerAPI{
			deleteFunc: func(ctx context.Context, path string, out any) error { return nil },
		}
		app := NewApp(docker, "", "")
		rec := serveAdmin(t, app, http.MethodDelete, "/api/networks/net-123", "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body=%q)", rec.Code, rec.Body.String())
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("body = %q, want empty", rec.Body.String())
		}
		calls := docker.snapshotCalls()
		if len(calls) != 1 || calls[0].Method != http.MethodDelete || calls[0].Path != "/networks/net-123" {
			t.Fatalf("docker calls = %+v, want single DELETE /networks/net-123", calls)
		}
	})

	t.Run("非法id返回400且不调用Docker", func(t *testing.T) {
		targets := []string{
			"/api/networks/-bad",
			"/api/networks/.hidden",
			"/api/networks/bad%20name",
			"/api/networks/" + strings.Repeat("a", 129),
		}
		for _, target := range targets {
			docker := &recordingDockerAPI{}
			app := NewApp(docker, "", "")
			rec := serveAdmin(t, app, http.MethodDelete, target, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400 (body=%q)", target, rec.Code, rec.Body.String())
			}
			code, _ := decodeErrorEnvelope(t, rec.Body.Bytes())
			if code != "BAD_REQUEST" {
				t.Fatalf("%s error code = %q, want BAD_REQUEST", target, code)
			}
			if calls := docker.snapshotCalls(); len(calls) != 0 {
				t.Fatalf("%s docker must not be called: %+v", target, calls)
			}
		}
	})
}
