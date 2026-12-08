package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
)

// ErrRateLimited 表示源站限流（HTTP 420 / 429），调用方应暂停而不是重试。
var ErrRateLimited = errors.New("短剧源站触发限流")

type DramaEpisode struct {
	EpisodeNo int    `json:"episode_no"`
	Title     string `json:"title"`
	PlayURL   string `json:"play_url"`
	SizeBytes int64  `json:"size_bytes"`
}

// PlayInfo 是播放接口解析出的单集播放信息；Headers 来自 cdn.headers，下载/转封装时必须透传。
type PlayInfo struct {
	URL     string
	Headers map[string]string
}

type ProbeReport struct {
	BaseURL     string   `json:"base_url"`
	CatalogPath string   `json:"catalog_path"`
	DetailPath  string   `json:"detail_path"`
	PlayPath    string   `json:"play_path"`
	CatalogSize int      `json:"catalog_size"`
	SampleKeys  []string `json:"sample_keys"`
}

// 与参考实现一致的候选路由（按优先级排列）
var (
	defaultCatalogPaths  = []string{"/api/videos", "/api/dramas", "/api/drama/list", "/api/video/list", "/api/list"}
	defaultDetailPaths   = []string{"/api/videos/{id}", "/api/videos/{id}/episodes", "/api/drama/detail", "/api/detail"}
	defaultPlayPaths     = []string{"/api/play", "/api/videos/{id}/episodes/{ep}/playback", "/api/videos/{id}/play"}
	probeHealthPaths     = []string{"/api/health", "/api/site/categories/video"}
	listContainerKeys    = []string{"items", "list", "dramas", "rows", "records", "results", "videos", "series", "books", "episodes", "chapters"}
	episodeContainerKeys = []string{"episodes", "chapters", "play_list", "videos"}
	episodeNoKeys        = []string{"ep_num", "episode", "ep", "episode_num", "episode_no", "index", "sort", "num", "chapter_num", "seq"}
	episodeURLKeys       = []string{"video_url", "play_url", "proxy_url", "url", "mp4_url", "download_url", "src", "stream_url"}
	titleKeys            = []string{"title", "name", "drama_name", "book_name", "series_name"}
	dramaIDKeys          = []string{"id", "drama_id", "book_id", "series_id", "vid", "shortplay_id", "code"}
	totalKeys            = []string{"total_episodes", "episode_count", "episodes_count", "chapters_count", "last_episode", "total"}
	coverKeys            = []string{"cover", "poster", "cover_url", "poster_url", "thumb", "img", "image"}
	synopsisKeys         = []string{"description", "intro", "summary", "desc", "synopsis", "plot"}
	digitRe              = regexp.MustCompile(`(\d{1,4})`)
)

type Client struct {
	cfg     config.SystemSettings
	httpCli *http.Client
}

func NewClient(cfg config.SystemSettings) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(cfg.DramaProxyURL) != "" {
		if pu, err := url.Parse(strings.TrimSpace(cfg.DramaProxyURL)); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &Client{
		cfg: cfg,
		httpCli: &http.Client{
			Timeout:   30 * time.Second,
			Transport: tr,
		},
	}
}

// userAgent 源站要求把暗号放进 UA：HGClient/<SOURCE_APP_SECRET>
func (c *Client) userAgent() string {
	secret := strings.TrimSpace(c.cfg.DramaAccessCode)
	if secret == "" {
		return "HGClient/"
	}
	return "HGClient/" + secret
}

func (c *Client) bases() []string {
	var list []string
	if u := strings.TrimRight(strings.TrimSpace(c.cfg.DramaPrimaryURL), "/"); u != "" {
		list = append(list, u)
	}
	if u := strings.TrimRight(strings.TrimSpace(c.cfg.DramaBackupURL), "/"); u != "" {
		list = append(list, u)
	}
	return list
}

func (c *Client) maxPages() int {
	n := c.cfg.DramaCatalogMaxPages
	if n <= 0 {
		n = 500
	}
	if n > 1000 {
		n = 1000
	}
	return n
}

func (c *Client) streamQuality() string {
	q := strings.TrimSpace(c.cfg.DramaStreamQuality)
	if q == "" {
		return "main"
	}
	return q
}

// doJSON 统一发起源站请求（携带 UA 暗号），返回解析后的任意 JSON 结构。
func (c *Client) doJSON(ctx context.Context, method, rawURL string, query url.Values, body any) (any, error) {
	target := rawURL
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent())
	req.Header.Set("Accept", "application/json, */*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// 420 是源站自定义的限流码，与 429 同等对待
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 420 {
		return nil, ErrRateLimited
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("源站接口 %s 返回 HTTP %d", pathOf(target), resp.StatusCode)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("源站接口 %s 返回的不是合法 JSON：%w", pathOf(target), err)
	}
	return payload, nil
}

// FetchCatalog 按页拉取整份云端短剧清单（清单 B）。
func (c *Client) FetchCatalog(ctx context.Context) ([]config.CloudDrama, error) {
	return c.FetchCatalogWithProgress(ctx, 0, nil)
}

// FetchCatalogWithProgress 支持自定义最大页数与实时翻页进度回调（onProgress: 当前页, 总页数, 已获取部数）。
func (c *Client) FetchCatalogWithProgress(ctx context.Context, maxPageOverride int, onProgress func(page, totalPages, fetched int)) ([]config.CloudDrama, error) {
	bases := c.bases()
	if len(bases) == 0 {
		return nil, errors.New("未配置短剧源站地址")
	}
	configured := strings.TrimSpace(c.cfg.DramaListEndpoint)
	var lastErr error
	for _, base := range bases {
		catalogPath := configured
		if catalogPath == "" {
			path, _, err := c.probeCatalog(ctx, base)
			if err != nil {
				lastErr = err
				continue
			}
			catalogPath = path
		}
		limit := c.maxPages()
		if maxPageOverride > 0 && maxPageOverride < limit {
			limit = maxPageOverride
		}
		dramas, err := c.fetchCatalogWithLimit(ctx, base, catalogPath, limit, onProgress)
		if err == nil && len(dramas) > 0 {
			return dramas, nil
		}
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrRateLimited) {
				return nil, err
			}
		}
		// 配置的路径可能已失效：探测一次备用路径再试
		if alt, _, perr := c.probeCatalog(ctx, base); perr == nil && alt != "" && alt != catalogPath {
			if dramas, err2 := c.fetchCatalogWithLimit(ctx, base, alt, limit, onProgress); err2 == nil && len(dramas) > 0 {
				return dramas, nil
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("拉取云端短剧清单失败")
	}
	return nil, lastErr
}

func (c *Client) fetchCatalogWithBase(ctx context.Context, base, catalogPath string) ([]config.CloudDrama, error) {
	return c.fetchCatalogWithLimit(ctx, base, catalogPath, c.maxPages(), nil)
}

func (c *Client) fetchCatalogWithLimit(ctx context.Context, base, catalogPath string, pageLimit int, onProgress func(page, totalPages, fetched int)) ([]config.CloudDrama, error) {
	byKey := make(map[string]config.CloudDrama)
	var lastErr error
	for page := 1; page <= pageLimit; page++ {
		payload, err := c.doJSON(ctx, http.MethodGet, base+ensureLeadingSlash(catalogPath), url.Values{"page": []string{strconv.Itoa(page)}}, nil)
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrRateLimited) {
				return nil, err
			}
			break
		}
		items, hasMore, totalPages := extractListWithTotal(payload)
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			if drama, ok := normalizeDrama(base, item); ok {
				if _, exists := byKey[drama.NormalizedKey]; !exists {
					byKey[drama.NormalizedKey] = drama
				}
			}
		}
		if onProgress != nil {
			estTotal := totalPages
			if estTotal <= 0 || estTotal > pageLimit {
				estTotal = pageLimit
			}
			onProgress(page, estTotal, len(byKey))
		}
		if !hasMore {
			break
		}
	}
	out := make([]config.CloudDrama, 0, len(byKey))
	for _, d := range byKey {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	if len(out) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return out, nil
}

// FetchEpisodes 拉取单部短剧的完整分集列表（详情接口，多候选兜底）。
func (c *Client) FetchEpisodes(ctx context.Context, dramaID string) ([]DramaEpisode, error) {
	bases := c.bases()
	if len(bases) == 0 {
		return nil, errors.New("未配置短剧源站")
	}
	candidates := c.detailPaths()
	var lastErr error
	for _, base := range bases {
		for _, tpl := range candidates {
			for _, attempt := range detailAttempts(tpl, dramaID) {
				payload, err := c.doJSON(ctx, http.MethodGet, base+attempt.path, attempt.query, nil)
				if err != nil {
					lastErr = err
					if errors.Is(err, ErrRateLimited) {
						return nil, err
					}
					continue
				}
				if eps := parseEpisodes(base, payload); len(eps) > 0 {
					return eps, nil
				}
			}
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("源站未返回短剧 %s 的分集数据", dramaID)
	}
	return nil, lastErr
}

// ResolvePlay 调用播放接口换取单集播放地址（优先 main 流）与 CDN 请求头。
func (c *Client) ResolvePlay(ctx context.Context, dramaID string, epNo int) (PlayInfo, error) {
	if strings.TrimSpace(dramaID) == "" {
		return PlayInfo{}, errors.New("缺少源站剧集 ID，无法换取播放地址")
	}
	if epNo <= 0 {
		return PlayInfo{}, errors.New("缺少有效集号，无法换取播放地址")
	}
	idVal := any(dramaID)
	if n, err := strconv.Atoi(dramaID); err == nil {
		idVal = n
	}
	var lastErr error
	for _, base := range c.bases() {
		for _, tpl := range c.playPaths() {
			path := tpl
			body := map[string]any{"id": idVal, "ep": epNo}
			if strings.Contains(path, "{id}") {
				path = strings.ReplaceAll(path, "{id}", url.PathEscape(dramaID))
				if strings.Contains(path, "{ep}") {
					path = strings.ReplaceAll(path, "{ep}", strconv.Itoa(epNo))
					body = map[string]any{}
				} else {
					body = map[string]any{"ep": epNo}
				}
			}
			payload, err := c.doJSON(ctx, http.MethodPost, base+path, nil, body)
			if err != nil {
				lastErr = err
				if errors.Is(err, ErrRateLimited) {
					return PlayInfo{}, err
				}
				continue
			}
			if info := parsePlay(base, payload, c.streamQuality()); info.URL != "" {
				return info, nil
			}
			lastErr = fmt.Errorf("播放接口 %s 未返回可用的流地址", path)
		}
	}
	if lastErr == nil {
		lastErr = errors.New("未解析到播放地址")
	}
	return PlayInfo{}, lastErr
}

// Probe 探测可用的清单/详情/播放路由，供网页「一键自动探测」使用。
func (c *Client) Probe(ctx context.Context) (ProbeReport, error) {
	bases := c.bases()
	if len(bases) == 0 {
		return ProbeReport{}, errors.New("请先填写短剧源站主地址")
	}
	var lastErr error
	for _, base := range bases {
		for _, p := range probeHealthPaths {
			if _, err := c.doJSON(ctx, http.MethodGet, base+p, nil, nil); err != nil && errors.Is(err, ErrRateLimited) {
				return ProbeReport{}, err
			}
		}
		report := ProbeReport{BaseURL: base}
		path, sample, err := c.probeCatalog(ctx, base)
		if err != nil || path == "" {
			if err != nil {
				lastErr = err
			} else {
				lastErr = fmt.Errorf("未在 %s 探测到可用的目录接口", base)
			}
			continue
		}
		report.CatalogPath = path
		report.SampleKeys = sample

		dramas, err := c.fetchCatalogWithLimit(ctx, base, path, 2, nil)
		if err == nil {
			report.CatalogSize = len(dramas)
		}
		if len(dramas) > 0 {
			if eps, eerr := c.FetchEpisodes(ctx, dramas[0].DramaID); eerr == nil && len(eps) > 0 {
				report.DetailPath = "ok"
				if play, perr := c.ResolvePlay(ctx, dramas[0].DramaID, eps[0].EpisodeNo); perr == nil && play.URL != "" {
					report.PlayPath = "ok"
				}
			}
		}
		return report, nil
	}
	if lastErr == nil {
		lastErr = errors.New("未能探测到可用接口，请检查源站地址、暗号或代理设置")
	}
	return ProbeReport{}, lastErr
}

func (c *Client) probeCatalog(ctx context.Context, base string) (string, []string, error) {
	candidates := c.catalogPaths()
	var lastErr error
	for _, path := range candidates {
		payload, err := c.doJSON(ctx, http.MethodGet, base+ensureLeadingSlash(path), url.Values{"page": []string{"1"}}, nil)
		if err != nil {
			lastErr = err
			if errors.Is(err, ErrRateLimited) {
				return "", nil, err
			}
			continue
		}
		items, _ := extractList(payload)
		if len(items) > 0 {
			return path, sortedKeys(items[0]), nil
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("目录接口均未返回数据（已尝试 %d 个候选路径）", len(candidates))
	}
	return "", nil, lastErr
}

func (c *Client) catalogPaths() []string {
	if p := strings.TrimSpace(c.cfg.DramaListEndpoint); p != "" {
		return []string{p}
	}
	return defaultCatalogPaths
}

func (c *Client) detailPaths() []string {
	if p := strings.TrimSpace(c.cfg.DramaDetailEndpoint); p != "" {
		return []string{p}
	}
	return defaultDetailPaths
}

func (c *Client) playPaths() []string {
	if p := strings.TrimSpace(c.cfg.DramaPlayEndpoint); p != "" {
		return []string{p}
	}
	return defaultPlayPaths
}

type detailAttempt struct {
	path  string
	query url.Values
}

func detailAttempts(tpl, dramaID string) []detailAttempt {
	tpl = ensureLeadingSlash(tpl)
	if strings.Contains(tpl, "{id}") {
		if dramaID == "" {
			return nil
		}
		return []detailAttempt{{path: strings.ReplaceAll(tpl, "{id}", url.PathEscape(dramaID))}}
	}
	if dramaID == "" {
		return nil
	}
	attempts := []detailAttempt{
		{path: tpl, query: url.Values{"id": []string{dramaID}}},
		{path: tpl, query: url.Values{"video_id": []string{dramaID}}},
		{path: tpl, query: url.Values{"drama_id": []string{dramaID}}},
		{path: strings.TrimRight(tpl, "/") + "/" + url.PathEscape(dramaID)},
	}
	return attempts
}

func normalizeDrama(base string, item map[string]any) (config.CloudDrama, bool) {
	title := firstStr(item, titleKeys...)
	if title == "" {
		return config.CloudDrama{}, false
	}
	dramaID := firstStr(item, dramaIDKeys...)
	total := firstInt(item, totalKeys...)
	normalizedKey := naming.NormalizeKey(title)

	// 若目录里直接带了分集数组，用最大集号兜底总数
	for _, key := range episodeContainerKeys {
		if list, ok := item[key].([]any); ok && len(list) > 0 {
			if max := maxEpisodeNo(list); max > total {
				total = max
			}
			break
		}
	}

	drama := config.CloudDrama{
		DramaID:       dramaID,
		Title:         title,
		NormalizedKey: normalizedKey,
		TotalEpisodes: total,
		Status:        endedStatus(item, title),
		CoverURL:      resolveURL(base, firstStr(item, coverKeys...)),
		Synopsis:      firstStr(item, synopsisKeys...),
		UpdatedAt:     time.Now().Format(time.RFC3339),
	}
	return drama, true
}

func parseEpisodes(base string, payload any) []DramaEpisode {
	var rawItems []map[string]any

	// 1) 详情对象内的分集容器
	if obj := dataObject(payload); obj != nil {
		for _, key := range append(append([]string{}, episodeContainerKeys...), listContainerKeys...) {
			if list, ok := obj[key].([]any); ok {
				rawItems = mapsFrom(list)
				break
			}
		}
	}
	// 2) 通用列表
	if len(rawItems) == 0 {
		rawItems, _ = extractList(payload)
	}

	eps := make([]DramaEpisode, 0, len(rawItems))
	for i, item := range rawItems {
		if ep, ok := normalizeEpisode(base, item, i+1); ok {
			eps = append(eps, ep)
		}
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].EpisodeNo < eps[j].EpisodeNo })
	return eps
}

func normalizeEpisode(base string, item map[string]any, fallbackIndex int) (DramaEpisode, bool) {
	no := firstInt(item, episodeNoKeys...)
	title := firstStr(item, "title", "name", "episode_title", "chapter_name")
	if no <= 0 && title != "" {
		if m := digitRe.FindStringSubmatch(title); len(m) > 1 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				no = n
			}
		}
	}
	if no <= 0 {
		no = fallbackIndex
	}
	playURL := resolveURL(base, firstStr(item, episodeURLKeys...))
	// 既没有集号特征也没有播放地址，说明这一条不是分集
	if playURL == "" && no <= 0 {
		return DramaEpisode{}, false
	}
	return DramaEpisode{
		EpisodeNo: no,
		Title:     title,
		PlayURL:   playURL,
		SizeBytes: int64(firstInt(item, "size", "size_bytes", "file_size")),
	}, true
}

func parsePlay(base string, payload any, quality string) PlayInfo {
	obj := dataObject(payload)
	if obj == nil {
		return PlayInfo{}
	}
	info := PlayInfo{Headers: map[string]string{}}
	if cdn, ok := obj["cdn"].(map[string]any); ok {
		if headers, ok := cdn["headers"].(map[string]any); ok {
			for k, v := range headers {
				if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
					info.Headers[k] = s
				}
			}
		}
	}
	rawURL := ""
	if streams, ok := obj["streams"].(map[string]any); ok {
		for _, key := range []string{quality, "main", "hevc", "preview"} {
			if s, ok := streams[key].(string); ok && strings.TrimSpace(s) != "" {
				rawURL = strings.TrimSpace(s)
				break
			}
		}
	}
	if rawURL == "" {
		rawURL = firstStr(obj, episodeURLKeys...)
	}
	if rawURL == "" {
		return PlayInfo{}
	}
	info.URL = resolveURL(base, rawURL)
	return info
}

// extractList 从多样化返回包中提取列表，并判断是否还有下一页（对齐参考实现）。
func extractList(payload any) ([]map[string]any, bool) {
	items, hasMore, _ := extractListWithTotal(payload)
	return items, hasMore
}

func extractListWithTotal(payload any) ([]map[string]any, bool, int) {
	switch v := payload.(type) {
	case []any:
		return mapsFrom(v), false, 1
	case map[string]any:
		container := any(v)
		if d, ok := v["data"]; ok {
			container = d
		}
		if list, ok := container.([]any); ok {
			hasMore, _ := v["has_more"].(bool)
			return mapsFrom(list), hasMore, 0
		}
		if obj, ok := container.(map[string]any); ok {
			pagination, _ := obj["pagination"].(map[string]any)
			if pagination == nil {
				pagination, _ = v["pagination"].(map[string]any)
			}
			for _, key := range listContainerKeys {
				list, ok := obj[key].([]any)
				if !ok {
					continue
				}
				hasMore := false
				totalPages := 0
				if pagination != nil {
					page := intFromAny(pagination["page"])
					pages := firstInt(pagination, "pages", "total_pages", "last_page")
					totalPages = pages
					hasMore = pages > 0 && page > 0 && page < pages
				}
				if b, ok := obj["has_more"].(bool); ok && b {
					hasMore = true
				}
				if b, ok := v["has_more"].(bool); ok && b {
					hasMore = true
				}
				return mapsFrom(list), hasMore, totalPages
			}
		}
	}
	return nil, false, 0
}

func dataObject(payload any) map[string]any {
	m, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	if d, ok := m["data"].(map[string]any); ok {
		return d
	}
	return m
}

func mapsFrom(list []any) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func maxEpisodeNo(list []any) int {
	max := 0
	for i, v := range mapsFrom(list) {
		if ep, ok := normalizeEpisode("", v, i+1); ok && ep.EpisodeNo > max {
			max = ep.EpisodeNo
		}
	}
	return max
}

func firstStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		s := strings.TrimSpace(fmt.Sprint(v))
		if s != "" && s != "<nil>" {
			return s
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		if n := intFromAny(v); n > 0 {
			return n
		}
	}
	return 0
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
	}
	return 0
}

func endedStatus(item map[string]any, title string) string {
	for _, k := range []string{"is_ended", "ended", "is_finished", "finished", "completed", "is_complete"} {
		v, ok := item[k]
		if !ok || v == nil {
			continue
		}
		if b, ok := v.(bool); ok {
			if b {
				return "completed"
			}
			return "ongoing"
		}
		s := strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
		if s == "true" || s == "1" || s == "yes" || strings.Contains(s, "完结") || strings.Contains(s, "全集") {
			return "completed"
		}
		return "ongoing"
	}
	for _, k := range []string{"status_text", "serial_status", "status", "tag", "state"} {
		s := strings.ToLower(firstStr(item, k))
		if s == "" {
			continue
		}
		if strings.Contains(s, "完结") || strings.Contains(s, "全集") || s == "completed" || s == "finished" || s == "ended" {
			return "completed"
		}
		if strings.Contains(s, "连载") || strings.Contains(s, "更新") || s == "ongoing" || s == "serializing" {
			return "ongoing"
		}
	}
	if strings.Contains(title, "完结") || strings.Contains(title, "全集") {
		return "completed"
	}
	return "ongoing"
}

func resolveURL(base, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	low := strings.ToLower(raw)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		return raw
	}
	if strings.HasPrefix(raw, "/") {
		return base + raw
	}
	return base + "/" + raw
}

func ensureLeadingSlash(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func pathOf(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil {
		return u.Path
	}
	return rawURL
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
