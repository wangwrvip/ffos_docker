package main

import "net/http"

// dockerInfo 是 Docker /info 接口中本应用关心的字段子集。
type dockerInfo struct {
	// ServerVersion 是 Docker daemon 的版本号（如 "29.1.3"）。
	ServerVersion string `json:"ServerVersion"`
	// OSType 是 daemon 运行的操作系统类型（如 "linux"）。
	OSType string `json:"OSType"`
	// Architecture 是宿主 CPU 架构（如 "x86_64"）。
	Architecture string `json:"Architecture"`
	// DockerRootDir 是 Docker data-root 路径。
	DockerRootDir string `json:"DockerRootDir"`
	// Driver 是当前存储驱动（如 "overlay2"）。
	Driver string `json:"Driver"`
	// Containers 是容器总数。
	Containers int `json:"Containers"`
	// ContainersRunning 是运行中的容器数。
	ContainersRunning int `json:"ContainersRunning"`
	// Images 是镜像总数。
	Images int `json:"Images"`
	// RegistryConfig 包含镜像源配置（取其中的 Mirrors）。
	RegistryConfig struct {
		Mirrors []string `json:"Mirrors"`
	} `json:"RegistryConfig"`
}

// systemInfoResponse 是 GET /api/system/info 的响应体（前端契约字段）。
type systemInfoResponse struct {
	DockerVersion     string   `json:"dockerVersion"`
	APIVersion        string   `json:"apiVersion"`
	OS                string   `json:"os"`
	Arch              string   `json:"arch"`
	RootDir           string   `json:"rootDir"`
	StorageDriver     string   `json:"storageDriver"`
	Containers        int      `json:"containers"`
	ContainersRunning int      `json:"containersRunning"`
	Images            int      `json:"images"`
	RegistryMirrors   []string `json:"registryMirrors"`
}

// handleSystemInfo 处理 GET /api/system/info：
// 调用 Docker /info 取得版本、路径、存储驱动与统计信息，
// 并通过 DockerAPI.ApiVersion 填充客户端协商到的 API 版本。
func (a *App) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var info dockerInfo
	if err := a.docker.Get(ctx, "/info", &info); err != nil {
		dockerError(w, err)
		return
	}
	apiVersion, err := a.docker.ApiVersion(ctx)
	if err != nil {
		dockerError(w, err)
		return
	}

	mirrors := info.RegistryConfig.Mirrors
	// 保证前端始终拿到数组而不是 null。
	if mirrors == nil {
		mirrors = []string{}
	}

	writeJSON(w, http.StatusOK, systemInfoResponse{
		DockerVersion:     info.ServerVersion,
		APIVersion:        apiVersion,
		OS:                info.OSType,
		Arch:              info.Architecture,
		RootDir:           info.DockerRootDir,
		StorageDriver:     info.Driver,
		Containers:        info.Containers,
		ContainersRunning: info.ContainersRunning,
		Images:            info.Images,
		RegistryMirrors:   mirrors,
	})
}
