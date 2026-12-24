package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Docker Hub 公共 API 相关默认值。
const (
	// defaultRegistryAPIBaseURL 是 Docker Hub v2 公共 API 的默认根地址。
	defaultRegistryAPIBaseURL = "https://hub.docker.com/v2"
	// registryAPIEnv 可用于覆盖 Docker Hub API 根地址（测试或镜像代理环境）。
	registryAPIEnv = "FFOS_DOCKER_HUB_API"
	// defaultRegistryWebBaseURL 是 Docker Hub 网页根地址（用于获取仓库图标）。
	defaultRegistryWebBaseURL = "https://hub.docker.com"
	// registryWebEnv 可用于覆盖 Docker Hub 网页根地址（测试环境）。
	registryWebEnv = "FFOS_DOCKER_HUB_WEB"
	// defaultDaemonJSONPath 是读取 Docker 代理配置的默认 daemon.json 路径。
	defaultDaemonJSONPath = "/etc/docker/daemon.json"
	// registryRequestTimeout 是外部仓库 API 请求的超时时间。
	registryRequestTimeout = 15 * time.Second
	// registryMaxQueryRunes 是搜索关键词允许的最大字符数。
	registryMaxQueryRunes = 128
	// registryMaxRepositoryBytes 是仓库名允许的最大字节数。
	registryMaxRepositoryBytes = 255
	// defaultRegistrySearchPageSize 是仓库搜索默认每页条数。
	defaultRegistrySearchPageSize = 20
	// maxRegistrySearchPageSize 是仓库搜索每页最大条数。
	maxRegistrySearchPageSize = 50
	// defaultRegistryTagsPageSize 是标签列表默认每页条数。
	defaultRegistryTagsPageSize = 50
	// maxRegistryTagsPageSize 是标签列表每页最大条数。
	maxRegistryTagsPageSize = 100
	// maxRegistryPage 是分页参数允许的最大页码，防止异常请求。
	maxRegistryPage = 1000
	// maxRegistryResponseBytes 是仓库 API 响应体的最大读取字节数（4 MiB）。
	maxRegistryResponseBytes = 4 << 20
	// maxRegistryLogoPageBytes 是仓库网页读取上限（2 MiB）。
	maxRegistryLogoPageBytes = 2 << 20
	// maxRegistryLogoImageBytes 是仓库图标读取上限（2 MiB）。
	maxRegistryLogoImageBytes = 2 << 20
	// registryLogoCacheTTL 是仓库图标内存缓存有效期。
	registryLogoCacheTTL = 24 * time.Hour
	// registryLogoCacheMax 是仓库图标内存缓存最大条目数。
	registryLogoCacheMax = 256
)

// ErrRegistryLogoNotFound 表示仓库没有可用图标或上游返回 404。
var ErrRegistryLogoNotFound = errors.New("registry logo not found")

// registryRepositoryRe 校验 Docker Hub 仓库名（可选 namespace/name，均小写）。
// 只接受搜索返回或用户手动输入的规范仓库名，拒绝路径穿越与 URL 特殊字符。
var registryRepositoryRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]*[a-z0-9])?(/[a-z0-9]([a-z0-9._-]*[a-z0-9])?)?$`)

// WithRegistryAPI 覆盖 App 使用的镜像仓库查询实现（测试或替换依赖时使用）。
func WithRegistryAPI(api RegistryAPI) AppOption {
	return func(a *App) {
		if a != nil && api != nil {
			a.registry = api
		}
	}
}

// RegistryAPI 抽象外部镜像仓库（Docker Hub）的只读查询能力，便于测试注入。
type RegistryAPI interface {
	// SearchRepositories 按关键词分页搜索公开镜像仓库。
	SearchRepositories(ctx context.Context, query string, page, pageSize int) (RegistrySearchResult, error)
	// ListTags 分页列出指定仓库的标签。
	ListTags(ctx context.Context, repository string, page, pageSize int) (RegistryTagsResult, error)
	// FetchLogo 获取仓库图标（来自 Docker Hub 仓库页面）；无图标时返回 ErrRegistryLogoNotFound。
	FetchLogo(ctx context.Context, repository string) (RegistryLogo, error)
}

// RegistryLogo 是仓库图标二进制与内容类型。
type RegistryLogo struct {
	// Data 是图标字节数据。
	Data []byte
	// ContentType 是校验后的图片 MIME 类型（如 image/png）。
	ContentType string
}

// RegistryRepo 是 Docker Hub 仓库搜索结果的归一化条目。
type RegistryRepo struct {
	// Name 是仓库名（官方镜像为 "nginx"，其他为 "namespace/name"）。
	Name string `json:"name"`
	// ShortDescription 是仓库简介。
	ShortDescription string `json:"shortDescription"`
	// Stars 是 Docker Hub 星标数。
	Stars int `json:"stars"`
	// Pulls 是累计拉取次数。
	Pulls int64 `json:"pulls"`
	// Official 表示是否官方镜像。
	Official bool `json:"official"`
	// Automated 表示是否为自动化构建镜像。
	Automated bool `json:"automated"`
}

// RegistrySearchResult 是 GET /api/registry/search 的响应体。
type RegistrySearchResult struct {
	// Total 是匹配的仓库总数。
	Total int `json:"total"`
	// Page 是当前页码（从 1 开始）。
	Page int `json:"page"`
	// PageSize 是当前每页条数。
	PageSize int `json:"pageSize"`
	// Results 是当前页仓库列表，始终为数组。
	Results []RegistryRepo `json:"results"`
}

// RegistryTag 是仓库标签列表中的归一化条目。
type RegistryTag struct {
	// Name 是标签名（如 latest、1.25-alpine）。
	Name string `json:"name"`
	// Size 是镜像压缩包大小（字节）。
	Size int64 `json:"size"`
	// UpdatedAt 是最后更新时间（Unix 秒，解析失败为 0）。
	UpdatedAt int64 `json:"updatedAt"`
	// Digest 是标签对应镜像摘要（可能为空）。
	Digest string `json:"digest"`
}

// RegistryTagsResult 是 GET /api/registry/tags 的响应体。
type RegistryTagsResult struct {
	// Total 是标签总数。
	Total int `json:"total"`
	// Page 是当前页码（从 1 开始）。
	Page int `json:"page"`
	// PageSize 是当前每页条数。
	PageSize int `json:"pageSize"`
	// Results 是当前页标签列表，始终为数组。
	Results []RegistryTag `json:"results"`
}

// RegistryUpstreamError 表示 Docker Hub 返回非 2xx 状态码。
type RegistryUpstreamError struct {
	// StatusCode 是上游 HTTP 状态码。
	StatusCode int
}

// Error 实现 error 接口。
func (e *RegistryUpstreamError) Error() string {
	if e == nil {
		return "registry upstream error"
	}
	return fmt.Sprintf("registry upstream returned status %d", e.StatusCode)
}

// hubSearchResponse 是 Docker Hub 搜索接口的原始响应。
type hubSearchResponse struct {
	// Count 是匹配总数。
	Count int `json:"count"`
	// Results 是当前页结果。
	Results []hubSearchRepo `json:"results"`
}

// hubSearchRepo 是 Docker Hub 搜索结果条目。
type hubSearchRepo struct {
	RepoName         string `json:"repo_name"`
	ShortDescription string `json:"short_description"`
	StarCount        int    `json:"star_count"`
	PullCount        int64  `json:"pull_count"`
	IsOfficial       bool   `json:"is_official"`
	IsAutomated      bool   `json:"is_automated"`
}

// hubTagsResponse 是 Docker Hub 标签列表接口的原始响应。
type hubTagsResponse struct {
	Count   int      `json:"count"`
	Results []hubTag `json:"results"`
}

// hubTag 是 Docker Hub 标签条目。
type hubTag struct {
	Name        string `json:"name"`
	FullSize    int64  `json:"full_size"`
	LastUpdated string `json:"last_updated"`
	Digest      string `json:"digest"`
}

// HubRegistryClient 通过 Docker Hub v2 公共 API 搜索仓库与读取标签。
type HubRegistryClient struct {
	// baseURL 是 API 根地址（不含尾部斜杠）。
	baseURL string
	// webBaseURL 是 Docker Hub 网页根地址（不含尾部斜杠），用于解析仓库图标。
	webBaseURL string
	// hc 是带超时与代理配置的 HTTP 客户端。
	hc *http.Client
	// logoMu 保护 logoCache 的并发访问。
	logoMu sync.Mutex
	// logoCache 缓存仓库图标结果（含 404 负缓存）。
	logoCache map[string]registryLogoCacheEntry
}

// registryLogoCacheEntry 是单条图标缓存记录。
type registryLogoCacheEntry struct {
	// logo 是缓存的图标数据。
	logo RegistryLogo
	// notFound 表示该仓库没有可用图标。
	notFound bool
	// expires 是缓存过期时间。
	expires time.Time
}

// NewHubRegistryClient 创建 Docker Hub 客户端。
// 参数 baseURL 为空时读取 FFOS_DOCKER_HUB_API 环境变量，仍为空则使用默认 Docker Hub API；
// 参数 hc 为空时创建带超时与环境代理（缺少环境代理时回退读取 daemon.json 代理）的默认客户端。
func NewHubRegistryClient(baseURL string, hc *http.Client) *HubRegistryClient {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = strings.TrimSpace(os.Getenv(registryAPIEnv))
	}
	if base == "" {
		base = defaultRegistryAPIBaseURL
	}
	web := strings.TrimSpace(os.Getenv(registryWebEnv))
	if web == "" {
		web = defaultRegistryWebBaseURL
	}
	if hc == nil {
		hc = defaultRegistryHTTPClient()
	}
	return newHubRegistryClient(base, web, hc)
}

// newHubRegistryClient 使用显式 API 与网页根地址构造客户端（供测试注入 httptest 地址）。
func newHubRegistryClient(apiBase, webBase string, hc *http.Client) *HubRegistryClient {
	if hc == nil {
		hc = defaultRegistryHTTPClient()
	}
	return &HubRegistryClient{
		baseURL:    strings.TrimRight(apiBase, "/"),
		webBaseURL: strings.TrimRight(webBase, "/"),
		hc:         hc,
		logoCache:  make(map[string]registryLogoCacheEntry),
	}
}

// defaultRegistryHTTPClient 构造访问 Docker Hub 的默认 HTTP 客户端。
// 优先使用 HTTP(S)_PROXY 环境变量；未配置时回退读取 /etc/docker/daemon.json 的 proxies，
// 使 ffos 已配置的 Docker daemon 代理可直接复用（文件不可读或配置无效时静默直连）。
func defaultRegistryHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy:                 registryProxyFunc(),
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: registryRequestTimeout}
}

// registryProxyFunc 返回访问 Docker Hub 的代理选择函数。
// 环境变量已配置代理时沿用标准库行为；否则读取 daemon.json 中的 proxies 配置。
func registryProxyFunc() func(*http.Request) (*url.URL, error) {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			return http.ProxyFromEnvironment
		}
	}
	return daemonJSONProxyFunc(defaultDaemonJSONPath)
}

// daemonJSONProxies 是 /etc/docker/daemon.json 中 proxies 字段的结构。
type daemonJSONProxies struct {
	HTTPProxy  string `json:"http-proxy"`
	HTTPSProxy string `json:"https-proxy"`
	NoProxy    string `json:"no-proxy"`
}

// daemonJSONProxyFunc 返回基于 daemon.json 代理配置的选择函数。
// 每次请求重新读取文件，使 ffos 修改 daemon.json 代理设置后无需重启应用即可生效；
// 读取/解析失败或配置无效时返回直连（nil, nil），且不会在错误中暴露代理凭据。
func daemonJSONProxyFunc(path string) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		cfg, ok := readDaemonJSONProxies(path)
		if !ok || req == nil || req.URL == nil {
			return nil, nil
		}
		host := req.URL.Hostname()
		if host == "" || matchesNoProxy(host, cfg.NoProxy) {
			return nil, nil
		}
		raw := cfg.HTTPSProxy
		if req.URL.Scheme != "https" {
			raw = cfg.HTTPProxy
		}
		if raw == "" {
			raw = cfg.HTTPProxy
		}
		if raw == "" {
			return nil, nil
		}
		proxyURL, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || proxyURL.Host == "" ||
			(proxyURL.Scheme != "http" && proxyURL.Scheme != "https") {
			return nil, nil
		}
		return proxyURL, nil
	}
}

// readDaemonJSONProxies 读取并解析 daemon.json 的 proxies 配置。
func readDaemonJSONProxies(path string) (daemonJSONProxies, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return daemonJSONProxies{}, false
	}
	var parsed struct {
		Proxies daemonJSONProxies `json:"proxies"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return daemonJSONProxies{}, false
	}
	return parsed.Proxies, true
}

// matchesNoProxy 判断主机是否命中 daemon.json 的 no-proxy 列表。
// 支持 "*"、精确主机名、前导点后缀（.example.com）与不带点的子域后缀匹配。
func matchesNoProxy(host, noProxy string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return false
	}
	for _, item := range strings.Split(noProxy, ",") {
		pattern := strings.ToLower(strings.TrimSpace(item))
		if pattern == "" {
			continue
		}
		if pattern == "*" {
			return true
		}
		if h, _, err := net.SplitHostPort(pattern); err == nil {
			pattern = h
		}
		// 支持 "*.example.com" 写法，归一化为 ".example.com" 后缀匹配。
		if strings.HasPrefix(pattern, "*.") {
			pattern = pattern[1:]
		}
		if strings.HasPrefix(pattern, ".") {
			if strings.HasSuffix(host, pattern) || host == strings.TrimPrefix(pattern, ".") {
				return true
			}
			continue
		}
		if host == pattern || strings.HasSuffix(host, "."+pattern) {
			return true
		}
	}
	return false
}

// hubRepositoryPath 把规范仓库名映射为 Docker Hub API 路径片段。
// 官方镜像只有单段名称时补上 "library/" 命名空间（如 nginx → library/nginx）。
func hubRepositoryPath(repository string) string {
	parts := strings.Split(repository, "/")
	if len(parts) == 1 {
		return "library/" + url.PathEscape(parts[0])
	}
	escaped := make([]string, 0, len(parts))
	for _, part := range parts {
		escaped = append(escaped, url.PathEscape(part))
	}
	return strings.Join(escaped, "/")
}

// getJSON 请求相对路径并解码 JSON 响应；非 2xx 返回 *RegistryUpstreamError。
func (c *HubRegistryClient) getJSON(ctx context.Context, relPath string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+relPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ffos-docker/0.1")
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// 丢弃（有限）响应体以复用连接，不把上游 HTML/错误细节暴露给前端。
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return &RegistryUpstreamError{StatusCode: resp.StatusCode}
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, maxRegistryResponseBytes))
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("decode registry response: %w", err)
	}
	return nil
}

// SearchRepositories 调用 Docker Hub 搜索接口并归一化结果。
// query 为空时使用 query=* 获取默认热门镜像列表，沿用 Docker Hub 默认搜索排序；
// 不追加 ordering=-pull_count，避免按可刷量的下载数排序而放大低质量镜像（与飞牛默认列表一致）。
func (c *HubRegistryClient) SearchRepositories(ctx context.Context, query string, page, pageSize int) (RegistrySearchResult, error) {
	params := url.Values{}
	if query == "" {
		// 空关键词使用通配查询；不指定 ordering，沿用 Docker Hub 默认相关度/推荐排序。
		params.Set("query", "*")
	} else {
		params.Set("query", query)
	}
	params.Set("page", strconv.Itoa(page))
	params.Set("page_size", strconv.Itoa(pageSize))
	var raw hubSearchResponse
	if err := c.getJSON(ctx, "/search/repositories/?"+params.Encode(), &raw); err != nil {
		return RegistrySearchResult{}, err
	}
	result := RegistrySearchResult{
		Total:    raw.Count,
		Page:     page,
		PageSize: pageSize,
		Results:  make([]RegistryRepo, 0, len(raw.Results)),
	}
	for _, item := range raw.Results {
		result.Results = append(result.Results, RegistryRepo{
			Name:             item.RepoName,
			ShortDescription: item.ShortDescription,
			Stars:            item.StarCount,
			Pulls:            item.PullCount,
			Official:         item.IsOfficial,
			Automated:        item.IsAutomated,
		})
	}
	return result, nil
}

// ListTags 调用 Docker Hub 标签接口并归一化结果。
func (c *HubRegistryClient) ListTags(ctx context.Context, repository string, page, pageSize int) (RegistryTagsResult, error) {
	params := url.Values{}
	params.Set("page", strconv.Itoa(page))
	params.Set("page_size", strconv.Itoa(pageSize))
	relPath := "/repositories/" + hubRepositoryPath(repository) + "/tags?" + params.Encode()
	var raw hubTagsResponse
	if err := c.getJSON(ctx, relPath, &raw); err != nil {
		return RegistryTagsResult{}, err
	}
	result := RegistryTagsResult{
		Total:    raw.Count,
		Page:     page,
		PageSize: pageSize,
		Results:  make([]RegistryTag, 0, len(raw.Results)),
	}
	for _, item := range raw.Results {
		var updatedAt int64
		if parsed, err := time.Parse(time.RFC3339Nano, item.LastUpdated); err == nil {
			updatedAt = parsed.Unix()
		}
		result.Results = append(result.Results, RegistryTag{
			Name:      item.Name,
			Size:      item.FullSize,
			UpdatedAt: updatedAt,
			Digest:    item.Digest,
		})
	}
	return result, nil
}

// logoPageURL 构造仓库在 Docker Hub 的网页地址（官方镜像用 /_/<name>，其他用 /r/<repo>）。
func (c *HubRegistryClient) logoPageURL(repository string) string {
	if !strings.Contains(repository, "/") {
		return c.webBaseURL + "/_/" + url.PathEscape(repository)
	}
	parts := strings.Split(repository, "/")
	escaped := make([]string, 0, len(parts))
	for _, part := range parts {
		escaped = append(escaped, url.PathEscape(part))
	}
	return c.webBaseURL + "/r/" + strings.Join(escaped, "/")
}

// FetchLogo 获取仓库图标：读取仓库网页中预加载的 logo/头像地址并拉取图片。
// 结果（含未找到）在内存缓存 registryLogoCacheTTL，避免每个页面请求重复抓取上游。
func (c *HubRegistryClient) FetchLogo(ctx context.Context, repository string) (RegistryLogo, error) {
	if logo, notFound, ok := c.cachedLogo(repository); ok {
		if notFound {
			return RegistryLogo{}, ErrRegistryLogoNotFound
		}
		return logo, nil
	}
	logo, err := c.fetchLogoUncached(ctx, repository)
	if err != nil {
		if errors.Is(err, ErrRegistryLogoNotFound) {
			c.storeLogo(repository, RegistryLogo{}, true)
		}
		return RegistryLogo{}, err
	}
	c.storeLogo(repository, logo, false)
	return logo, nil
}

// cachedLogo 读取未过期的图标缓存。
func (c *HubRegistryClient) cachedLogo(repository string) (RegistryLogo, bool, bool) {
	c.logoMu.Lock()
	defer c.logoMu.Unlock()
	if c.logoCache == nil {
		c.logoCache = make(map[string]registryLogoCacheEntry)
		return RegistryLogo{}, false, false
	}
	entry, ok := c.logoCache[repository]
	if !ok {
		return RegistryLogo{}, false, false
	}
	if time.Now().After(entry.expires) {
		delete(c.logoCache, repository)
		return RegistryLogo{}, false, false
	}
	return entry.logo, entry.notFound, true
}

// storeLogo 写入图标缓存；超过上限时整体清空避免无界内存增长。
func (c *HubRegistryClient) storeLogo(repository string, logo RegistryLogo, notFound bool) {
	c.logoMu.Lock()
	defer c.logoMu.Unlock()
	if c.logoCache == nil {
		c.logoCache = make(map[string]registryLogoCacheEntry)
	}
	if len(c.logoCache) >= registryLogoCacheMax {
		c.logoCache = make(map[string]registryLogoCacheEntry)
	}
	c.logoCache[repository] = registryLogoCacheEntry{
		logo:     logo,
		notFound: notFound,
		expires:  time.Now().Add(registryLogoCacheTTL),
	}
}

// fetchLogoUncached 请求 Docker Hub 仓库页面并提取、下载首个可用图标。
func (c *HubRegistryClient) fetchLogoUncached(ctx context.Context, repository string) (RegistryLogo, error) {
	pageURL := c.logoPageURL(repository)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return RegistryLogo{}, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("User-Agent", "ffos-docker/0.1")
	resp, err := c.hc.Do(req)
	if err != nil {
		return RegistryLogo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound {
			return RegistryLogo{}, ErrRegistryLogoNotFound
		}
		return RegistryLogo{}, &RegistryUpstreamError{StatusCode: resp.StatusCode}
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, maxRegistryLogoPageBytes+1))
	if err != nil {
		return RegistryLogo{}, err
	}
	if len(page) > maxRegistryLogoPageBytes {
		return RegistryLogo{}, errors.New("registry logo page exceeds size limit")
	}
	logoURLs := c.extractLogoURLs(page, pageURL)
	if len(logoURLs) == 0 {
		return RegistryLogo{}, ErrRegistryLogoNotFound
	}
	var lastErr error
	for _, rawURL := range logoURLs {
		logo, err := c.fetchLogoImage(ctx, rawURL)
		if err == nil {
			return logo, nil
		}
		lastErr = err
		if !errors.Is(err, ErrRegistryLogoNotFound) && !errors.Is(err, errRegistryLogoInvalid) {
			// 网络等错误继续尝试候选地址，全部失败后返回最后一个错误。
			continue
		}
	}
	if lastErr != nil && !errors.Is(lastErr, ErrRegistryLogoNotFound) && !errors.Is(lastErr, errRegistryLogoInvalid) {
		return RegistryLogo{}, lastErr
	}
	return RegistryLogo{}, ErrRegistryLogoNotFound
}

// errRegistryLogoInvalid 表示候选图片不是受支持的图片类型或超过大小限制。
var errRegistryLogoInvalid = errors.New("invalid registry logo")

// logoPreloadRe 匹配网页中的 link 预加载标签；logoHrefRe 提取 href 属性。
var (
	logoPreloadRe = regexp.MustCompile(`(?i)<link\b[^>]*>`)
	logoHrefRe    = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
)

// extractLogoURLs 从仓库网页中提取 rel=preload/as=image 的图片地址，
// 并过滤为允许的 Docker 图标/头像域名（cloudfront、gravatar、githubusercontent、同网页主机）。
func (c *HubRegistryClient) extractLogoURLs(page []byte, pageURL string) []string {
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	webHost := strings.ToLower(base.Hostname())
	seen := make(map[string]bool)
	var urls []string
	for _, tag := range logoPreloadRe.FindAllString(string(page), -1) {
		lower := strings.ToLower(tag)
		if !strings.Contains(lower, `rel="preload"`) || !strings.Contains(lower, `as="image"`) {
			continue
		}
		match := logoHrefRe.FindStringSubmatch(tag)
		if len(match) != 2 {
			continue
		}
		raw := stdhtml.UnescapeString(strings.TrimSpace(match[1]))
		if raw == "" {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if !parsed.IsAbs() {
			parsed = base.ResolveReference(parsed)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if !allowedLogoHost(host, webHost) {
			continue
		}
		key := parsed.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		urls = append(urls, key)
		if len(urls) >= 5 {
			break
		}
	}
	return urls
}

// allowedLogoHost 限制图标抓取域名，避免将仓库页面中的任意 URL 当作 SSRF 目标。
func allowedLogoHost(host, webHost string) bool {
	if host == "" {
		return false
	}
	if host == webHost || host == "gravatar.com" || strings.HasSuffix(host, ".gravatar.com") ||
		strings.HasSuffix(host, ".cloudfront.net") || host == "raw.githubusercontent.com" ||
		strings.HasSuffix(host, ".githubusercontent.com") {
		return true
	}
	return false
}

// fetchLogoImage 下载并校验单个图标 URL，返回受支持图片类型的数据。
func (c *HubRegistryClient) fetchLogoImage(ctx context.Context, rawURL string) (RegistryLogo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return RegistryLogo{}, errRegistryLogoInvalid
	}
	req.Header.Set("Accept", "image/*")
	req.Header.Set("User-Agent", "ffos-docker/0.1")
	resp, err := c.hc.Do(req)
	if err != nil {
		return RegistryLogo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
			return RegistryLogo{}, ErrRegistryLogoNotFound
		}
		return RegistryLogo{}, &RegistryUpstreamError{StatusCode: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRegistryLogoImageBytes+1))
	if err != nil {
		return RegistryLogo{}, err
	}
	if len(data) == 0 || len(data) > maxRegistryLogoImageBytes {
		return RegistryLogo{}, errRegistryLogoInvalid
	}
	contentType, ok := approvedLogoContentType(resp.Header.Get("Content-Type"), data)
	if !ok {
		return RegistryLogo{}, errRegistryLogoInvalid
	}
	return RegistryLogo{Data: data, ContentType: contentType}, nil
}

// approvedLogoContentType 校验图标为受支持的位图类型（拒绝 SVG 等可能含脚本的格式）。
func approvedLogoContentType(header string, data []byte) (string, bool) {
	contentType := strings.TrimSpace(header)
	if contentType != "" {
		if mediaType, _, err := mime.ParseMediaType(contentType); err == nil {
			contentType = mediaType
		}
	} else if len(data) > 0 {
		contentType = http.DetectContentType(data)
	}
	contentType = strings.ToLower(contentType)
	switch contentType {
	case "image/png", "image/jpeg", "image/webp", "image/gif", "image/x-icon", "image/vnd.microsoft.icon":
		return contentType, true
	default:
		return "", false
	}
}

// handleRegistryLogo 处理 GET /api/registry/logo：
// 校验仓库名后返回仓库图标二进制（前端 <img> 使用）；无图标返回 404。
func (a *App) handleRegistryLogo(w http.ResponseWriter, r *http.Request) {
	repository := strings.TrimSpace(r.URL.Query().Get("repository"))
	if !validRegistryRepository(repository) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid repository")
		return
	}
	logo, err := a.registry.FetchLogo(r.Context(), repository)
	if err != nil {
		if errors.Is(err, ErrRegistryLogoNotFound) {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "repository logo not found")
			return
		}
		registryError(w, err)
		return
	}
	contentType, ok := approvedLogoContentType(logo.ContentType, logo.Data)
	if !ok || len(logo.Data) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "repository logo not found")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(logo.Data)
}

// validRegistryRepository 校验 Docker Hub 仓库名是否合法。
func validRegistryRepository(repository string) bool {
	return repository != "" &&
		len(repository) <= registryMaxRepositoryBytes &&
		!strings.Contains(repository, "..") &&
		registryRepositoryRe.MatchString(repository)
}

// parseRegistryPagination 解析 page/pageSize 查询参数。
// 参数 defaultSize 为缺省每页条数；maxSize 为每页最大值；返回错误时调用方统一回 400。
func parseRegistryPagination(r *http.Request, defaultSize, maxSize int) (page, pageSize int, err error) {
	page, pageSize = 1, defaultSize
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > maxRegistryPage {
			return 0, 0, errors.New("invalid page")
		}
		page = parsed
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("pageSize")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > maxSize {
			return 0, 0, errors.New("invalid pageSize")
		}
		pageSize = parsed
	}
	return page, pageSize, nil
}

// validRegistryQuery 校验搜索关键词：原始值不含控制字符，去除首尾空白后长度不超过上限。
// 空字符串合法，表示请求默认的热门镜像列表（沿用 Docker Hub 默认推荐排序）。
func validRegistryQuery(raw string) bool {
	for _, r := range raw {
		if unicode.IsControl(r) {
			return false
		}
	}
	return utf8.RuneCountInString(strings.TrimSpace(raw)) <= registryMaxQueryRunes
}

// handleRegistrySearch 处理 GET /api/registry/search：
// 校验关键词与分页后查询 Docker Hub 公开仓库并返回归一化列表。
func (a *App) handleRegistrySearch(w http.ResponseWriter, r *http.Request) {
	rawQuery := r.URL.Query().Get("q")
	if !validRegistryQuery(rawQuery) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid search query")
		return
	}
	query := strings.TrimSpace(rawQuery)
	page, pageSize, err := parseRegistryPagination(r, defaultRegistrySearchPageSize, maxRegistrySearchPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid pagination parameters")
		return
	}
	result, err := a.registry.SearchRepositories(r.Context(), query, page, pageSize)
	if err != nil {
		registryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// handleRegistryTags 处理 GET /api/registry/tags：
// 校验仓库名与分页后查询 Docker Hub 标签列表。
func (a *App) handleRegistryTags(w http.ResponseWriter, r *http.Request) {
	repository := strings.TrimSpace(r.URL.Query().Get("repository"))
	if !validRegistryRepository(repository) {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid repository")
		return
	}
	page, pageSize, err := parseRegistryPagination(r, defaultRegistryTagsPageSize, maxRegistryTagsPageSize)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "invalid pagination parameters")
		return
	}
	result, err := a.registry.ListTags(r.Context(), repository, page, pageSize)
	if err != nil {
		registryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// registryError 把仓库 API 调用错误映射为统一 JSON 错误响应：
// 上游 404→404 NOT_FOUND、429→429 RATE_LIMITED、其他非 2xx→502 REGISTRY_ERROR；
// 网络/超时/取消→503 REGISTRY_UNAVAILABLE；其余→502 REGISTRY_ERROR。
func registryError(w http.ResponseWriter, err error) {
	var upstream *RegistryUpstreamError
	if errors.As(err, &upstream) {
		switch upstream.StatusCode {
		case http.StatusNotFound:
			writeError(w, http.StatusNotFound, "NOT_FOUND", "registry resource not found")
		case http.StatusTooManyRequests:
			writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "registry rate limit exceeded")
		default:
			writeError(w, http.StatusBadGateway, "REGISTRY_ERROR", "registry request failed")
		}
		return
	}
	if isRegistryUnavailable(err) {
		writeError(w, http.StatusServiceUnavailable, "REGISTRY_UNAVAILABLE", "registry service unavailable")
		return
	}
	writeError(w, http.StatusBadGateway, "REGISTRY_ERROR", "registry request failed")
}

// isRegistryUnavailable 判断错误是否属于仓库服务网络不可用类错误。
func isRegistryUnavailable(err error) bool {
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
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
