package main

import (
	"encoding/json"
	"net"
	"net/http"
)

// maxNetworkNameLength 是网络名称/路径参数 id 允许的最大字节数。
const maxNetworkNameLength = 128

// NetworkSummary 是 GET /api/networks 列表中的单条网络摘要。
// JSON 字段名是前端契约，改动需同步前端与文档。
type NetworkSummary struct {
	// ID 是网络完整 id。
	ID string `json:"id"`
	// Name 是网络名称。
	Name string `json:"name"`
	// Driver 是网络驱动（bridge/overlay/macvlan/ipvlan 等）。
	Driver string `json:"driver"`
	// Scope 是网络作用域（local/swarm 等）。
	Scope string `json:"scope"`
	// Subnet 是 IPAM.Config 首项的子网 CIDR；无配置时为空串。
	Subnet string `json:"subnet"`
	// Gateway 是 IPAM.Config 首项的网关地址；无配置时为空串。
	Gateway string `json:"gateway"`
	// Containers 是接入该网络的容器数量。
	Containers int `json:"containers"`
}

// CreateNetworkRequest 是 POST /api/networks 的请求体。
type CreateNetworkRequest struct {
	// Name 是网络名称（必填，满足 idRe 且不超过 128 字节）。
	Name string `json:"name"`
	// Driver 是网络驱动，缺省 bridge，白名单 bridge/overlay/macvlan/ipvlan。
	Driver string `json:"driver"`
	// Subnet 是可选的子网 CIDR；非空时必须能通过 net.ParseCIDR 校验。
	Subnet string `json:"subnet"`
}

// dockerNetwork 对应 Docker GET /networks 返回数组的元素（仅保留本接口关心的字段）。
type dockerNetwork struct {
	// ID 是网络 id（Docker 字段名为 Id）。
	ID string `json:"Id"`
	// Name 是网络名称。
	Name string `json:"Name"`
	// Driver 是网络驱动。
	Driver string `json:"Driver"`
	// Scope 是网络作用域。
	Scope string `json:"Scope"`
	// IPAM 是 IP 地址管理配置。
	IPAM struct {
		// Config 是子网配置列表；可能为空或 null。
		Config []struct {
			// Subnet 是子网 CIDR。
			Subnet string `json:"Subnet"`
			// Gateway 是网关地址。
			Gateway string `json:"Gateway"`
		} `json:"Config"`
	} `json:"IPAM"`
	// Containers 是接入该网络的容器 map；为空时数量为 0。
	Containers map[string]json.RawMessage `json:"Containers"`
}

// dockerNetworkCreateRequest 是 POST /networks 的请求体。
type dockerNetworkCreateRequest struct {
	// Name 是网络名称。
	Name string `json:"Name"`
	// Driver 是网络驱动。
	Driver string `json:"Driver"`
	// IPAM 是可选 IPAM 配置；未指定 subnet 时为 nil 并被省略。
	IPAM *dockerIPAM `json:"IPAM,omitempty"`
}

// dockerIPAM 对应 Docker 创建网络请求中的 IPAM 配置。
type dockerIPAM struct {
	// Config 是子网配置列表。
	Config []dockerIPAMConfig `json:"Config"`
}

// dockerIPAMConfig 对应 IPAM.Config 的单项。
type dockerIPAMConfig struct {
	// Subnet 是子网 CIDR。
	Subnet string `json:"Subnet"`
}

// dockerNetworkCreateResponse 是 POST /networks 的响应。
type dockerNetworkCreateResponse struct {
	// ID 是新建网络 id（Docker 字段名为 Id）。
	ID string `json:"Id"`
}

// validNetworkName 校验网络名称/路径 id：满足 idRe 且长度不超过 128 字节。
func validNetworkName(name string) bool {
	return name != "" && len(name) <= maxNetworkNameLength && idRe.MatchString(name)
}

// validNetworkDriver 判断驱动是否在支持的白名单内。
func validNetworkDriver(driver string) bool {
	switch driver {
	case "bridge", "overlay", "macvlan", "ipvlan":
		return true
	default:
		return false
	}
}

// handleListNetworks 处理 GET /api/networks：
// 调用 Docker GET /networks 并映射 IPAM 首项、容器数量等字段。
func (a *App) handleListNetworks(w http.ResponseWriter, r *http.Request) {
	var raw []dockerNetwork
	if err := a.docker.Get(r.Context(), "/networks", &raw); err != nil {
		dockerError(w, err)
		return
	}

	// 始终返回 JSON 数组而不是 null。
	networks := make([]NetworkSummary, 0, len(raw))
	for _, item := range raw {
		subnet, gateway := "", ""
		// 无 IPAM 配置时保持空串；有配置时取首项。
		if len(item.IPAM.Config) > 0 {
			subnet = item.IPAM.Config[0].Subnet
			gateway = item.IPAM.Config[0].Gateway
		}
		networks = append(networks, NetworkSummary{
			ID:         item.ID,
			Name:       item.Name,
			Driver:     item.Driver,
			Scope:      item.Scope,
			Subnet:     subnet,
			Gateway:    gateway,
			Containers: len(item.Containers),
		})
	}
	writeJSON(w, http.StatusOK, networks)
}

// handleCreateNetwork 处理 POST /api/networks：
// 严格解码并校验请求后调用 Docker POST /networks/create，成功返回 201 {"id": "..."}。
func (a *App) handleCreateNetwork(w http.ResponseWriter, r *http.Request) {
	var req CreateNetworkRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	dockerReq, errMsg := buildCreateNetworkRequest(req)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", errMsg)
		return
	}

	var resp dockerNetworkCreateResponse
	// Docker Engine API 创建网络端点为 POST /networks/create（POST /networks 会返回 404）。
	if err := a.docker.Post(r.Context(), "/networks/create", dockerReq, &resp); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": resp.ID})
}

// buildCreateNetworkRequest 校验创建网络请求并映射为 Docker API 请求体。
// 校验失败时返回非空错误消息（面向 400 响应），成功时错误消息为空。
func buildCreateNetworkRequest(req CreateNetworkRequest) (*dockerNetworkCreateRequest, string) {
	if !validNetworkName(req.Name) {
		return nil, "invalid network name"
	}
	driver := req.Driver
	if driver == "" {
		driver = "bridge"
	}
	if !validNetworkDriver(driver) {
		return nil, "invalid network driver"
	}
	// 子网非空时必须能解析为合法 CIDR，避免把任意字符串写入 IPAM.Config。
	if req.Subnet != "" {
		if _, _, err := net.ParseCIDR(req.Subnet); err != nil {
			return nil, "invalid subnet"
		}
	}

	out := &dockerNetworkCreateRequest{
		Name:   req.Name,
		Driver: driver,
	}
	if req.Subnet != "" {
		out.IPAM = &dockerIPAM{
			Config: []dockerIPAMConfig{{Subnet: req.Subnet}},
		}
	}
	return out, ""
}

// handleDeleteNetwork 处理 DELETE /api/networks/{id}：
// 校验 id 后调用 Docker DELETE /networks/{id}，成功返回 204。
func (a *App) handleDeleteNetwork(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validNetworkName(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid network id")
		return
	}

	if err := a.docker.Delete(r.Context(), "/networks/"+id, nil); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}
