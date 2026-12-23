package main

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// 以下正则为容器/镜像/名称参数的白名单校验，与详细设计保持一致。
var (
	// idRe 匹配容器 id/name 以及网络名称：首字符为字母或数字，其余允许字母、数字、下划线、点、连字符。
	idRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	// imageRe 匹配镜像引用：允许仓库路径、标签、端口与摘要字符。
	imageRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]*$`)
	// capRe 匹配 Linux capability 名称：必须以大写字母开头，仅含大写字母、数字与下划线。
	capRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// 容器能力参数限制：名称最多 64 字节，单次最多携带 64 项，避免异常大请求。
const (
	maxCapabilityLength = 64
	maxCapabilityCount  = 64
)

// composeProjectLabel 是 Docker Compose 注入到容器上的项目名标签。
const composeProjectLabel = "com.docker.compose.project"

// 容器响应结构体（JSON 字段名是前端契约，改动需同步前端与文档）。

// ContainerPort 是容器端口映射的归一化表示。
type ContainerPort struct {
	// IP 是宿主机绑定地址（未绑定为空串）。
	IP string `json:"ip"`
	// PrivatePort 是容器内端口。
	PrivatePort uint16 `json:"privatePort"`
	// PublicPort 是宿主机公开端口（未公开为 0）。
	PublicPort uint16 `json:"publicPort"`
	// Type 是协议类型（tcp/udp/sctp）。
	Type string `json:"type"`
}

// ContainerSummary 是 GET /api/containers 列表中的单条容器摘要。
type ContainerSummary struct {
	// ID 是容器完整 id。
	ID string `json:"id"`
	// Name 是容器名（已去掉 Docker 返回的前导 "/"）。
	Name string `json:"name"`
	// Image 是创建容器时使用的镜像引用。
	Image string `json:"image"`
	// ImageID 是镜像内容摘要。
	ImageID string `json:"imageId"`
	// Command 是容器主命令文本。
	Command string `json:"command"`
	// State 是容器当前状态（running/exited/created 等）。
	State string `json:"state"`
	// Status 是人类可读状态文本。
	Status string `json:"status"`
	// Created 是创建时间（Unix 秒）。
	Created int64 `json:"created"`
	// Ports 是端口映射列表，始终为数组。
	Ports []ContainerPort `json:"ports"`
	// Labels 是容器标签映射，始终为对象。
	Labels map[string]string `json:"labels"`
	// ComposeProject 取自 com.docker.compose.project 标签，非 Compose 容器为空串。
	ComposeProject string `json:"composeProject"`
}

// ContainerState 是详情响应中的容器运行状态。
type ContainerState struct {
	// Running 表示容器是否正在运行。
	Running bool `json:"running"`
	// Status 是 Docker 状态文本（running/exited 等）。
	Status string `json:"status"`
	// ExitCode 是容器退出码。
	ExitCode int `json:"exitCode"`
	// StartedAt 是最近一次启动时间（RFC3339）。
	StartedAt string `json:"startedAt"`
	// FinishedAt 是最近一次停止时间（RFC3339）。
	FinishedAt string `json:"finishedAt"`
}

// ContainerConfig 是详情响应中的容器配置子集。
type ContainerConfig struct {
	// Env 是环境变量列表（KEY=VALUE），始终为数组。
	Env []string `json:"env"`
	// Cmd 是容器启动命令，始终为数组。
	Cmd []string `json:"cmd"`
	// Entrypoint 是入口点参数，始终为数组。
	Entrypoint []string `json:"entrypoint"`
	// Labels 是容器标签，始终为对象。
	Labels map[string]string `json:"labels"`
}

// ContainerMount 是详情响应中的挂载点。
type ContainerMount struct {
	// Source 是宿主机路径。
	Source string `json:"source"`
	// Destination 是容器内路径。
	Destination string `json:"destination"`
	// Mode 是挂载模式字符串（如 "rw"/"ro"）。
	Mode string `json:"mode"`
	// RW 表示是否可读写。
	RW bool `json:"rw"`
}

// ContainerNetwork 是详情响应中容器接入的网络及其地址。
type ContainerNetwork struct {
	// Name 是网络名称。
	Name string `json:"name"`
	// IPAddress 是容器在该网络中的 IPv4 地址。
	IPAddress string `json:"ipAddress"`
}

// ContainerDetail 是 GET /api/containers/{id} 的响应体。
type ContainerDetail struct {
	// ID 是容器完整 id。
	ID string `json:"id"`
	// Name 是容器名（已去掉前导 "/"）。
	Name string `json:"name"`
	// Image 是镜像引用（取 Config.Image）。
	Image string `json:"image"`
	// ImageID 是镜像内容摘要。
	ImageID string `json:"imageId"`
	// Created 是创建时间（RFC3339 字符串）。
	Created string `json:"created"`
	// State 是运行状态。
	State ContainerState `json:"state"`
	// Config 是环境变量/命令/入口点/标签。
	Config ContainerConfig `json:"config"`
	// Mounts 是挂载点列表，始终为数组。
	Mounts []ContainerMount `json:"mounts"`
	// Networks 是按名称排序的网络列表，始终为数组。
	Networks []ContainerNetwork `json:"networks"`
}

// ContainerStats 是 GET /api/containers/{id}/stats 的一次性资源统计响应。
type ContainerStats struct {
	// CPUPercent 是两次采样间的 CPU 使用率百分比。
	CPUPercent float64 `json:"cpuPercent"`
	// MemoryUsage 是当前内存使用量（已扣除 cache，单位字节）。
	MemoryUsage uint64 `json:"memoryUsage"`
	// MemoryLimit 是内存上限（单位字节）。
	MemoryLimit uint64 `json:"memoryLimit"`
	// MemoryPercent 是内存使用率百分比。
	MemoryPercent float64 `json:"memoryPercent"`
	// NetworkRx 是所有网络接口累计接收字节数。
	NetworkRx uint64 `json:"networkRx"`
	// NetworkTx 是所有网络接口累计发送字节数。
	NetworkTx uint64 `json:"networkTx"`
	// BlockRead 是累计块设备读取字节数。
	BlockRead uint64 `json:"blockRead"`
	// BlockWrite 是累计块设备写入字节数。
	BlockWrite uint64 `json:"blockWrite"`
	// PIDs 是容器内进程数。
	PIDs uint64 `json:"pids"`
}

// 创建容器请求结构体。

// ContainerPortMapping 是创建容器请求中的端口映射项。
type ContainerPortMapping struct {
	// HostIP 是宿主机绑定地址（可空，表示所有地址）。
	HostIP string `json:"hostIp,omitempty"`
	// HostPort 是宿主机端口（1-65535）。
	HostPort int `json:"hostPort"`
	// ContainerPort 是容器端口（1-65535）。
	ContainerPort int `json:"containerPort"`
	// Protocol 是协议（tcp/udp/sctp，缺省 tcp）。
	Protocol string `json:"protocol,omitempty"`
}

// ContainerVolumeMapping 是创建容器请求中的绑定挂载项。
type ContainerVolumeMapping struct {
	// HostPath 是宿主机绝对路径。
	HostPath string `json:"hostPath"`
	// ContainerPath 是容器内绝对路径。
	ContainerPath string `json:"containerPath"`
	// ReadOnly 为 true 时挂载为只读（:ro）。
	ReadOnly bool `json:"readOnly,omitempty"`
}

// CreateContainerRequest 是 POST /api/containers 的请求体。
type CreateContainerRequest struct {
	// Name 是容器名（必填，匹配 idRe）。
	Name string `json:"name"`
	// Image 是镜像引用（必填，匹配 imageRe）。
	Image string `json:"image"`
	// Cmd 覆盖容器启动命令。
	Cmd []string `json:"cmd,omitempty"`
	// Entrypoint 覆盖容器入口点。
	Entrypoint []string `json:"entrypoint,omitempty"`
	// Env 是环境变量列表，每项必须为 KEY=VALUE。
	Env []string `json:"env,omitempty"`
	// Ports 是端口映射列表。
	Ports []ContainerPortMapping `json:"ports,omitempty"`
	// Volumes 是绑定挂载列表。
	Volumes []ContainerVolumeMapping `json:"volumes,omitempty"`
	// RestartPolicy 是重启策略：no/always/on-failure/unless-stopped（缺省 no）。
	RestartPolicy string `json:"restartPolicy,omitempty"`
	// Network 是加入的网络名称（非空时写入 NetworkingConfig）。
	Network string `json:"network,omitempty"`
	// Labels 是附加到容器的标签。
	Labels map[string]string `json:"labels,omitempty"`
	// Memory 是内存上限（字节，非负）。
	Memory int64 `json:"memory,omitempty"`
	// NanoCpus 是 CPU 配额（纳核，非负）。
	NanoCpus int64 `json:"nanoCpus,omitempty"`
	// Privileged 表示是否以高权限模式运行容器（对应 Docker HostConfig.Privileged）。
	Privileged bool `json:"privileged,omitempty"`
	// CapAdd 是额外添加的 Linux capability 名称（大写，如 NET_ADMIN）。
	CapAdd []string `json:"capAdd,omitempty"`
	// CapDrop 是移除的 Linux capability 名称（大写，如 MKNOD）。
	CapDrop []string `json:"capDrop,omitempty"`
}

// 以下为调用 Docker Engine API 时使用的独立结构体（字段名对应 Docker 的 JSON 契约）。

// dockerContainerSummary 对应 GET /containers/json 返回的数组元素。
type dockerContainerSummary struct {
	// ID 是容器 id（Docker 字段名为 Id）。
	ID string `json:"Id"`
	// Names 是容器名列表，带前导 "/"。
	Names []string `json:"Names"`
	// Image 是镜像引用。
	Image string `json:"Image"`
	// ImageID 是镜像摘要。
	ImageID string `json:"ImageID"`
	// Command 是启动命令文本。
	Command string `json:"Command"`
	// Created 是创建时间 Unix 秒。
	Created int64 `json:"Created"`
	// State 是容器状态。
	State string `json:"State"`
	// Status 是人类可读状态。
	Status string `json:"Status"`
	// Ports 是端口列表。
	Ports []struct {
		// IP 是绑定地址。
		IP string `json:"IP"`
		// PrivatePort 是容器端口。
		PrivatePort uint16 `json:"PrivatePort"`
		// PublicPort 是宿主机端口。
		PublicPort uint16 `json:"PublicPort"`
		// Type 是协议。
		Type string `json:"Type"`
	} `json:"Ports"`
	// Labels 是容器标签。
	Labels map[string]string `json:"Labels"`
}

// dockerContainerInspect 对应 GET /containers/{id}/json 中本接口关心的字段子集。
// 结构体未列出的字段（如 Config.Tty、HostConfig 等）在解码时被忽略。
type dockerContainerInspect struct {
	// ID 是容器 id。
	ID string `json:"Id"`
	// Name 是容器名（带前导 "/"）。
	Name string `json:"Name"`
	// Image 是镜像摘要（容器 inspect 顶层 Image 为镜像 ID）。
	Image string `json:"Image"`
	// Created 是创建时间（RFC3339）。
	Created string `json:"Created"`
	// State 是运行状态。
	State struct {
		// Status 是状态文本。
		Status string `json:"Status"`
		// Running 是否运行中。
		Running bool `json:"Running"`
		// ExitCode 是退出码。
		ExitCode int `json:"ExitCode"`
		// StartedAt 是启动时间。
		StartedAt string `json:"StartedAt"`
		// FinishedAt 是结束时间。
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	// Config 是容器配置。
	Config struct {
		// Image 是镜像引用。
		Image string `json:"Image"`
		// Env 是环境变量。
		Env []string `json:"Env"`
		// Cmd 是命令。
		Cmd []string `json:"Cmd"`
		// Entrypoint 是入口点。
		Entrypoint []string `json:"Entrypoint"`
		// Labels 是标签。
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	// Mounts 是挂载点。
	Mounts []struct {
		// Source 是宿主机路径。
		Source string `json:"Source"`
		// Destination 是容器路径。
		Destination string `json:"Destination"`
		// Mode 是挂载模式。
		Mode string `json:"Mode"`
		// RW 是否可读写。
		RW bool `json:"RW"`
	} `json:"Mounts"`
	// NetworkSettings 是网络设置。
	NetworkSettings struct {
		// Networks 是网络名到网络详情的映射。
		Networks map[string]struct {
			// IPAddress 是容器在该网络中的 IPv4 地址。
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// dockerPortBinding 对应创建请求 HostConfig.PortBindings 的值元素。
type dockerPortBinding struct {
	// HostIP 是宿主机绑定地址。
	HostIP string `json:"HostIp"`
	// HostPort 是宿主机端口（Docker 要求字符串）。
	HostPort string `json:"HostPort"`
}

// dockerRestartPolicy 对应创建请求 HostConfig.RestartPolicy。
type dockerRestartPolicy struct {
	// Name 是策略名（no/always/on-failure/unless-stopped）。
	Name string `json:"Name"`
	// MaximumRetryCount 是 on-failure 的最大重试次数，此处固定 0。
	MaximumRetryCount int `json:"MaximumRetryCount"`
}

// dockerHostConfig 对应创建请求的 HostConfig。
type dockerHostConfig struct {
	// PortBindings 是容器端口键到宿主机绑定列表的映射。
	PortBindings map[string][]dockerPortBinding `json:"PortBindings,omitempty"`
	// Binds 是绑定挂载字符串列表（host:container[:ro]）。
	Binds []string `json:"Binds,omitempty"`
	// RestartPolicy 是重启策略，始终写入。
	RestartPolicy dockerRestartPolicy `json:"RestartPolicy"`
	// Memory 是内存上限（字节）。
	Memory int64 `json:"Memory,omitempty"`
	// NanoCpus 是 CPU 配额（纳核）；Docker 字段拼写为 NanoCpus。
	NanoCpus int64 `json:"NanoCpus,omitempty"`
	// Privileged 表示是否以高权限模式运行容器。
	Privileged bool `json:"Privileged,omitempty"`
	// CapAdd 是额外添加的 Linux capability 名称列表。
	CapAdd []string `json:"CapAdd,omitempty"`
	// CapDrop 是移除的 Linux capability 名称列表。
	CapDrop []string `json:"CapDrop,omitempty"`
}

// dockerNetworkingConfig 对应创建请求的 NetworkingConfig。
type dockerNetworkingConfig struct {
	// EndpointsConfig 是网络名到端点配置的映射；非空 network 时写入空对象。
	EndpointsConfig map[string]struct{} `json:"EndpointsConfig"`
}

// dockerContainerCreateRequest 是 POST /containers/create 的请求体。
type dockerContainerCreateRequest struct {
	// Image 是镜像引用。
	Image string `json:"Image"`
	// Cmd 是命令覆盖。
	Cmd []string `json:"Cmd,omitempty"`
	// Entrypoint 是入口点覆盖。
	Entrypoint []string `json:"Entrypoint,omitempty"`
	// Env 是环境变量。
	Env []string `json:"Env,omitempty"`
	// Labels 是容器标签。
	Labels map[string]string `json:"Labels,omitempty"`
	// ExposedPorts 是暴露端口键集合（containerPort/protocol）。
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	// HostConfig 是宿主机侧配置。
	HostConfig dockerHostConfig `json:"HostConfig"`
	// NetworkingConfig 是网络接入配置（未指定网络时为 nil 并被省略）。
	NetworkingConfig *dockerNetworkingConfig `json:"NetworkingConfig,omitempty"`
}

// dockerContainerCreateResponse 是 POST /containers/create 的响应。
type dockerContainerCreateResponse struct {
	// ID 是新容器 id。
	ID string `json:"Id"`
}

// dockerContainerStats 对应 GET /containers/{id}/stats?stream=false 的响应子集。
type dockerContainerStats struct {
	// CPUStats 是当前采样。
	CPUStats struct {
		// CPUUsage 是 CPU 累计时间。
		CPUUsage struct {
			// TotalUsage 是总 CPU 时间（纳秒）。
			TotalUsage uint64 `json:"total_usage"`
			// PercpuUsage 是各核 CPU 时间，online_cpus 缺失时用于回退。
			PercpuUsage []uint64 `json:"percpu_usage"`
		} `json:"cpu_usage"`
		// SystemCPUUsage 是宿主机总 CPU 时间。
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
		// OnlineCPUs 是在线 CPU 核数。
		OnlineCPUs uint64 `json:"online_cpus"`
	} `json:"cpu_stats"`
	// PreCPUStats 是上一次采样。
	PreCPUStats struct {
		// CPUUsage 是上一次 CPU 累计时间。
		CPUUsage struct {
			// TotalUsage 是总 CPU 时间。
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		// SystemCPUUsage 是上一次宿主机总 CPU 时间。
		SystemCPUUsage uint64 `json:"system_cpu_usage"`
	} `json:"precpu_stats"`
	// MemoryStats 是内存统计。
	MemoryStats struct {
		// Usage 是内存使用量（含 cache）。
		Usage uint64 `json:"usage"`
		// Limit 是内存上限。
		Limit uint64 `json:"limit"`
		// Stats 是细项统计（仅取 cache）。
		Stats struct {
			// Cache 是页缓存字节数。
			Cache uint64 `json:"cache"`
		} `json:"stats"`
	} `json:"memory_stats"`
	// Networks 是各网络接口流量统计。
	Networks map[string]struct {
		// RxBytes 是接收字节数。
		RxBytes uint64 `json:"rx_bytes"`
		// TxBytes 是发送字节数。
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	// BlkioStats 是块 IO 统计。
	BlkioStats struct {
		// IOServiceBytesRecursive 是按操作类型记录的字节数。
		IOServiceBytesRecursive []struct {
			// Op 是操作类型（read/write）。
			Op string `json:"op"`
			// Value 是字节数。
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	// PidsStats 是进程统计。
	PidsStats struct {
		// Current 是当前进程数。
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

// handleListContainers 处理 GET /api/containers：
// 调用 Docker /containers/json（all=1 时带 all=1 查询），并把结果归一化为前端契约。
func (a *App) handleListContainers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	path := "/containers/json"
	// 仅 all=1（兼容 true）时请求包含已停止容器；all=0/缺省保持 Docker 默认（仅运行中）。
	if all := r.URL.Query().Get("all"); all == "1" || strings.EqualFold(all, "true") {
		path += "?all=1"
	}

	var raw []dockerContainerSummary
	if err := a.docker.Get(ctx, path, &raw); err != nil {
		dockerError(w, err)
		return
	}

	// 始终返回 JSON 数组而不是 null。
	summaries := make([]ContainerSummary, 0, len(raw))
	for _, item := range raw {
		name := ""
		if len(item.Names) > 0 {
			// Docker 返回的名字带前导 "/"，契约要求去掉。
			name = strings.TrimPrefix(item.Names[0], "/")
		}
		ports := make([]ContainerPort, 0, len(item.Ports))
		for _, p := range item.Ports {
			ports = append(ports, ContainerPort{
				IP:          p.IP,
				PrivatePort: p.PrivatePort,
				PublicPort:  p.PublicPort,
				Type:        p.Type,
			})
		}
		labels := item.Labels
		if labels == nil {
			labels = map[string]string{}
		}
		summaries = append(summaries, ContainerSummary{
			ID:             item.ID,
			Name:           name,
			Image:          item.Image,
			ImageID:        item.ImageID,
			Command:        item.Command,
			State:          item.State,
			Status:         item.Status,
			Created:        item.Created,
			Ports:          ports,
			Labels:         labels,
			ComposeProject: labels[composeProjectLabel],
		})
	}

	writeJSON(w, http.StatusOK, summaries)
}

// handleInspectContainer 处理 GET /api/containers/{id}：
// 调用 Docker /containers/{id}/json 并映射为 ContainerDetail。
func (a *App) handleInspectContainer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}

	var raw dockerContainerInspect
	if err := a.docker.Get(ctx, "/containers/"+id+"/json", &raw); err != nil {
		dockerError(w, err)
		return
	}

	// 镜像引用优先取 Config.Image；缺失时退回顶层 Image（镜像 ID）。
	image := raw.Config.Image
	if image == "" {
		image = raw.Image
	}
	env := raw.Config.Env
	if env == nil {
		env = []string{}
	}
	cmd := raw.Config.Cmd
	if cmd == nil {
		cmd = []string{}
	}
	entrypoint := raw.Config.Entrypoint
	if entrypoint == nil {
		entrypoint = []string{}
	}
	labels := raw.Config.Labels
	if labels == nil {
		labels = map[string]string{}
	}

	mounts := make([]ContainerMount, 0, len(raw.Mounts))
	for _, m := range raw.Mounts {
		mounts = append(mounts, ContainerMount{
			Source:      m.Source,
			Destination: m.Destination,
			Mode:        m.Mode,
			RW:          m.RW,
		})
	}

	// 对网络名称排序，保证响应顺序稳定可测。
	networkNames := make([]string, 0, len(raw.NetworkSettings.Networks))
	for name := range raw.NetworkSettings.Networks {
		networkNames = append(networkNames, name)
	}
	sort.Strings(networkNames)
	networks := make([]ContainerNetwork, 0, len(networkNames))
	for _, name := range networkNames {
		networks = append(networks, ContainerNetwork{
			Name:      name,
			IPAddress: raw.NetworkSettings.Networks[name].IPAddress,
		})
	}

	writeJSON(w, http.StatusOK, ContainerDetail{
		ID:      raw.ID,
		Name:    strings.TrimPrefix(raw.Name, "/"),
		Image:   image,
		ImageID: raw.Image,
		Created: raw.Created,
		State: ContainerState{
			Running:    raw.State.Running,
			Status:     raw.State.Status,
			ExitCode:   raw.State.ExitCode,
			StartedAt:  raw.State.StartedAt,
			FinishedAt: raw.State.FinishedAt,
		},
		Config: ContainerConfig{
			Env:        env,
			Cmd:        cmd,
			Entrypoint: entrypoint,
			Labels:     labels,
		},
		Mounts:   mounts,
		Networks: networks,
	})
}

// handleCreateContainer 处理 POST /api/containers：
// 严格解码并校验请求，映射为 Docker /containers/create 请求体，成功返回 201 {"id": "..."}。
func (a *App) handleCreateContainer(w http.ResponseWriter, r *http.Request) {
	var req CreateContainerRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}

	dockerReq, errMsg := buildCreateContainerRequest(req)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", errMsg)
		return
	}

	path := "/containers/create?name=" + req.Name
	var resp dockerContainerCreateResponse
	if err := a.docker.Post(r.Context(), path, dockerReq, &resp); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": resp.ID})
}

// validateCapabilities 校验能力名称列表：数量与单项长度受限，且每项必须为
// 大写字母开头的 Linux capability 名称（如 NET_ADMIN）。校验通过返回空串，否则返回错误消息。
func validateCapabilities(field string, values []string) string {
	if len(values) > maxCapabilityCount {
		return "too many " + field + " entries"
	}
	for _, capability := range values {
		if len(capability) == 0 || len(capability) > maxCapabilityLength || !capRe.MatchString(capability) {
			return "invalid " + field + " entry"
		}
	}
	return ""
}

// buildCreateContainerRequest 校验创建容器请求并映射为 Docker API 请求体。
// 校验失败时返回非空错误消息（面向 400 响应），成功时错误消息为空。
func buildCreateContainerRequest(req CreateContainerRequest) (*dockerContainerCreateRequest, string) {
	// 容器名必填且必须满足路径参数白名单（复用 idRe）。
	if req.Name == "" || !idRe.MatchString(req.Name) {
		return nil, "invalid container name"
	}
	// 镜像引用必填且必须满足镜像白名单。
	if req.Image == "" || !imageRe.MatchString(req.Image) {
		return nil, "invalid image reference"
	}
	// 资源限制不能为负数。
	if req.Memory < 0 {
		return nil, "memory must not be negative"
	}
	if req.NanoCpus < 0 {
		return nil, "nanoCpus must not be negative"
	}
	// 重启策略只允许 Docker 定义的白名单，缺省为 no。
	restartPolicy := req.RestartPolicy
	switch restartPolicy {
	case "":
		restartPolicy = "no"
	case "no", "always", "on-failure", "unless-stopped":
	default:
		return nil, "invalid restartPolicy"
	}
	// 网络名非空时需满足白名单，避免把任意字符串写入 EndpointsConfig 键。
	if req.Network != "" && !idRe.MatchString(req.Network) {
		return nil, "invalid network name"
	}
	// 能力名称严格校验大写白名单格式，避免把任意字符串写入 HostConfig。
	if errMsg := validateCapabilities("capAdd", req.CapAdd); errMsg != "" {
		return nil, errMsg
	}
	if errMsg := validateCapabilities("capDrop", req.CapDrop); errMsg != "" {
		return nil, errMsg
	}
	// 环境变量逐项校验 KEY=VALUE：必须有 "=" 且键非空、不含换行/NUL。
	for _, item := range req.Env {
		idx := strings.IndexByte(item, '=')
		if idx <= 0 {
			return nil, "env entries must be KEY=VALUE"
		}
		if strings.ContainsAny(item[:idx], "\x00\r\n") {
			return nil, "env key contains invalid characters"
		}
	}

	out := &dockerContainerCreateRequest{
		Image:      req.Image,
		Cmd:        req.Cmd,
		Entrypoint: req.Entrypoint,
		Env:        req.Env,
		Labels:     req.Labels,
		HostConfig: dockerHostConfig{
			RestartPolicy: dockerRestartPolicy{
				Name:              restartPolicy,
				MaximumRetryCount: 0,
			},
			Memory:     req.Memory,
			NanoCpus:   req.NanoCpus,
			Privileged: req.Privileged,
			CapAdd:     req.CapAdd,
			CapDrop:    req.CapDrop,
		},
	}

	// 端口映射：同时写入顶层 ExposedPorts 与 HostConfig.PortBindings。
	if len(req.Ports) > 0 {
		out.ExposedPorts = make(map[string]struct{}, len(req.Ports))
		out.HostConfig.PortBindings = make(map[string][]dockerPortBinding, len(req.Ports))
		for _, p := range req.Ports {
			if p.HostPort < 1 || p.HostPort > 65535 {
				return nil, "hostPort must be between 1 and 65535"
			}
			if p.ContainerPort < 1 || p.ContainerPort > 65535 {
				return nil, "containerPort must be between 1 and 65535"
			}
			proto := strings.ToLower(strings.TrimSpace(p.Protocol))
			if proto == "" {
				proto = "tcp"
			}
			switch proto {
			case "tcp", "udp", "sctp":
			default:
				return nil, "invalid port protocol"
			}
			key := strconv.Itoa(p.ContainerPort) + "/" + proto
			out.ExposedPorts[key] = struct{}{}
			out.HostConfig.PortBindings[key] = append(out.HostConfig.PortBindings[key], dockerPortBinding{
				HostIP:   p.HostIP,
				HostPort: strconv.Itoa(p.HostPort),
			})
		}
	}

	// 绑定挂载：宿主机与容器路径都必须是绝对路径；只读时追加 ":ro"。
	if len(req.Volumes) > 0 {
		out.HostConfig.Binds = make([]string, 0, len(req.Volumes))
		for _, v := range req.Volumes {
			if !strings.HasPrefix(v.HostPath, "/") || strings.ContainsAny(v.HostPath, "\x00\r\n") {
				return nil, "volume hostPath must be an absolute path"
			}
			if !strings.HasPrefix(v.ContainerPath, "/") || strings.ContainsAny(v.ContainerPath, "\x00\r\n") {
				return nil, "volume containerPath must be an absolute path"
			}
			bind := v.HostPath + ":" + v.ContainerPath
			if v.ReadOnly {
				bind += ":ro"
			}
			out.HostConfig.Binds = append(out.HostConfig.Binds, bind)
		}
	}

	// 非空 network 通过 NetworkingConfig.EndpointsConfig 指定；HostConfig.NetworkMode 保持不设。
	if req.Network != "" {
		out.NetworkingConfig = &dockerNetworkingConfig{
			EndpointsConfig: map[string]struct{}{req.Network: {}},
		}
	}

	return out, ""
}

// handleContainerAction 处理 POST /api/containers/{id}/{action}：
// 仅允许 start/stop/restart（其余 action 返回 404 NOT_FOUND）；
// stop/restart 支持 ?t=<秒>（0-300）。成功返回 204。
func (a *App) handleContainerAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}
	action := r.PathValue("action")

	path := "/containers/" + id + "/" + action
	switch action {
	case "start":
		// start 不需要超时参数，忽略 t。
	case "stop", "restart":
		query, ok := containerActionTimeoutQuery(r)
		if !ok {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid timeout: t must be an integer between 0 and 300")
			return
		}
		if query != "" {
			path += "?" + query
		}
	default:
		// 未知 action 按不存在资源处理，与路由契约保持一致。
		writeError(w, http.StatusNotFound, "NOT_FOUND", "not found")
		return
	}

	if err := a.docker.Post(ctx, path, nil, nil); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

// containerActionTimeoutQuery 解析 stop/restart 的 ?t=<秒>：
// 返回形如 "t=10" 的查询串与 ok=true；未提供时返回空串与 true；
// 非法值（非整数、<0、>300、重复参数、空值）返回 ok=false。
func containerActionTimeoutQuery(r *http.Request) (string, bool) {
	values, present := r.URL.Query()["t"]
	if !present {
		return "", true
	}
	if len(values) != 1 || values[0] == "" {
		return "", false
	}
	seconds, err := strconv.Atoi(values[0])
	if err != nil || seconds < 0 || seconds > 300 {
		return "", false
	}
	return "t=" + strconv.Itoa(seconds), true
}

// handleRemoveContainer 处理 DELETE /api/containers/{id}?force=0|1：
// force=1 时带 ?force=1 强杀运行中的容器；成功返回 204。
func (a *App) handleRemoveContainer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}

	force, ok := parseForceQuery(r)
	if !ok {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid force: must be 0 or 1")
		return
	}

	path := "/containers/" + id
	if force {
		path += "?force=1"
	}
	if err := a.docker.Delete(ctx, path, nil); err != nil {
		dockerError(w, err)
		return
	}
	writeJSON(w, http.StatusNoContent, nil)
}

// parseForceQuery 解析 ?force=0|1；缺省或空值为 false，其他值返回 ok=false。
func parseForceQuery(r *http.Request) (bool, bool) {
	values, present := r.URL.Query()["force"]
	if !present {
		return false, true
	}
	if len(values) != 1 {
		return false, false
	}
	switch values[0] {
	case "", "0":
		return false, true
	case "1":
		return true, true
	default:
		return false, false
	}
}

// handleContainerStats 处理 GET /api/containers/{id}/stats：
// 请求 Docker stats?stream=false 并按契约计算 CPU%、内存、网络、块 IO 与 PIDs。
func (a *App) handleContainerStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if !idRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid container id")
		return
	}

	var raw dockerContainerStats
	if err := a.docker.Get(ctx, "/containers/"+id+"/stats?stream=false", &raw); err != nil {
		dockerError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, calculateContainerStats(raw))
}

// calculateContainerStats 按 Docker 统计公式计算前端展示字段：
//   - CPU%：cpuDelta/systemDelta*onlineCPUs*100（systemDelta<=0 或 cpuDelta<=0 时为 0）；
//   - 内存：usage-cache（cache 缺失或大于 usage 时取 usage），percent=usage/limit*100（limit<=0 时为 0）；
//   - 网络：各接口 rx_bytes/tx_bytes 求和；
//   - 块 IO：io_service_bytes_recursive 中 op 为 read/write 的 value 求和（大小写不敏感）；
//   - PIDs：pids_stats.current。
func calculateContainerStats(raw dockerContainerStats) ContainerStats {
	// CPU 使用率。
	cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage) - float64(raw.PreCPUStats.CPUUsage.TotalUsage)
	systemDelta := float64(raw.CPUStats.SystemCPUUsage) - float64(raw.PreCPUStats.SystemCPUUsage)
	cpuPercent := 0.0
	if systemDelta > 0 && cpuDelta > 0 {
		onlineCPUs := float64(raw.CPUStats.OnlineCPUs)
		// 某些 Docker 版本不返回 online_cpus，回退为 percpu_usage 长度。
		if onlineCPUs == 0 {
			onlineCPUs = float64(len(raw.CPUStats.CPUUsage.PercpuUsage))
		}
		if onlineCPUs > 0 {
			cpuPercent = cpuDelta / systemDelta * onlineCPUs * 100
		}
	}

	// 内存：扣除 cache；cache 缺失或异常大时使用原始 usage，避免无符号下溢。
	memoryUsage := raw.MemoryStats.Usage
	cache := raw.MemoryStats.Stats.Cache
	if cache > 0 && cache <= raw.MemoryStats.Usage {
		memoryUsage = raw.MemoryStats.Usage - cache
	}
	memoryLimit := raw.MemoryStats.Limit
	memoryPercent := 0.0
	if memoryLimit > 0 {
		memoryPercent = float64(memoryUsage) / float64(memoryLimit) * 100
	}

	// 网络流量求和。
	var networkRx, networkTx uint64
	for _, iface := range raw.Networks {
		networkRx += iface.RxBytes
		networkTx += iface.TxBytes
	}

	// 块 IO 按操作类型求和（读取与写入可能以不同大小写出现）。
	var blockRead, blockWrite uint64
	for _, entry := range raw.BlkioStats.IOServiceBytesRecursive {
		switch {
		case strings.EqualFold(entry.Op, "read"):
			blockRead += entry.Value
		case strings.EqualFold(entry.Op, "write"):
			blockWrite += entry.Value
		}
	}

	return ContainerStats{
		CPUPercent:    cpuPercent,
		MemoryUsage:   memoryUsage,
		MemoryLimit:   memoryLimit,
		MemoryPercent: memoryPercent,
		NetworkRx:     networkRx,
		NetworkTx:     networkTx,
		BlockRead:     blockRead,
		BlockWrite:    blockWrite,
		PIDs:          raw.PidsStats.Current,
	}
}
