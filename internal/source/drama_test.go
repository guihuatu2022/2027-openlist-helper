package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

func TestFetchCatalogPaginationAndAliases(t *testing.T) {
	var userAgents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userAgents = append(userAgents, r.Header.Get("User-Agent"))
		if r.URL.Path != "/api/videos" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"items": []any{
						map[string]any{
							"id": 101, "title": "剧A", "total_episodes": 12,
							"status": "连载中", "cover": "/p/a.jpg", "intro": "简介A",
						},
						map[string]any{"drama_id": "d2", "name": "剧B [已完结]", "episode_count": "30"},
					},
					"pagination": map[string]any{"page": 1, "pages": 2, "total": 3},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"items":      []any{map[string]any{"id": 103, "title": "剧C", "last_episode": 5}},
					"pagination": map[string]any{"page": 2, "pages": 2},
				},
			})
		}
	}))
	defer srv.Close()

	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	cfg.DramaAccessCode = "secret-123"
	cfg.DramaListEndpoint = "/api/videos"
	cfg.DramaCatalogMaxPages = 5

	dramas, err := NewClient(cfg).FetchCatalog(context.Background())
	if err != nil {
		t.Fatalf("FetchCatalog 失败: %v", err)
	}
	if len(dramas) != 3 {
		t.Fatalf("应聚合两页共 3 部剧，实际 %d", len(dramas))
	}
	byTitle := make(map[string]config.CloudDrama, len(dramas))
	for _, d := range dramas {
		byTitle[d.Title] = d
	}
	if got := byTitle["剧A"]; got.TotalEpisodes != 12 || got.DramaID != "101" || got.CoverURL != srv.URL+"/p/a.jpg" || got.Synopsis != "简介A" {
		t.Errorf("剧A 字段解析异常: %+v", got)
	}
	if got := byTitle["剧B [已完结]"]; got.TotalEpisodes != 30 || got.DramaID != "d2" || got.Status != "completed" {
		t.Errorf("剧B 字段解析异常: %+v", got)
	}
	if got := byTitle["剧C"]; got.TotalEpisodes != 5 {
		t.Errorf("剧C 字段解析异常: %+v", got)
	}
	if len(userAgents) == 0 {
		t.Fatal("未发起任何源站请求")
	}
	for _, ua := range userAgents {
		if ua != "HGClient/secret-123" {
			t.Fatalf("鉴权 User-Agent 不正确: %q", ua)
		}
	}
}

func TestFetchEpisodesAndResolvePlay(t *testing.T) {
	var playBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/videos/55":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"title": "剧X",
				"chapters": []any{
					map[string]any{"ep": 1, "title": "第1集", "url": "https://cdn.example.com/x/1.m3u8"},
					map[string]any{"ep": 2, "title": "第2集", "url": "/proxy/m3u8?url=abc"},
				},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/play":
			playBody = map[string]any{}
			_ = json.NewDecoder(r.Body).Decode(&playBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"streams": map[string]any{
					"main": "https://cdn.example.com/x/2.m3u8",
					"hevc": "https://cdn.example.com/x/2-hevc.m3u8",
				},
				"cdn": map[string]any{"headers": map[string]any{"Referer": "https://hg.example.com/"}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	cli := NewClient(cfg)

	eps, err := cli.FetchEpisodes(context.Background(), "55")
	if err != nil {
		t.Fatalf("FetchEpisodes 失败: %v", err)
	}
	if len(eps) != 2 {
		t.Fatalf("应有 2 集，实际 %d", len(eps))
	}
	if eps[0].EpisodeNo != 1 || eps[0].PlayURL != "https://cdn.example.com/x/1.m3u8" {
		t.Errorf("第 1 集解析异常: %+v", eps[0])
	}
	if eps[1].PlayURL != srv.URL+"/proxy/m3u8?url=abc" {
		t.Errorf("相对播放地址未解析为绝对地址: %q", eps[1].PlayURL)
	}

	info, err := cli.ResolvePlay(context.Background(), "55", 2)
	if err != nil {
		t.Fatalf("ResolvePlay 失败: %v", err)
	}
	if info.URL != "https://cdn.example.com/x/2.m3u8" {
		t.Errorf("应优先选择 main 流，实际 %q", info.URL)
	}
	if info.Headers["Referer"] != "https://hg.example.com/" {
		t.Errorf("CDN 请求头未解析: %+v", info.Headers)
	}
	if playBody["id"] != float64(55) || playBody["ep"] != float64(2) {
		t.Errorf("播放请求体不符合契约: %+v", playBody)
	}
}

func TestResolvePlayUsesConfiguredPath(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"play_url": "https://cdn.example.com/y/3.mp4"}})
	}))
	defer srv.Close()

	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	// 自定义播放路由：带 {id}/{ep} 占位符
	cfg.DramaPlayEndpoint = "/api/videos/{id}/episodes/{ep}/playback"
	info, err := NewClient(cfg).ResolvePlay(context.Background(), "77", 3)
	if err != nil {
		t.Fatalf("ResolvePlay 失败: %v", err)
	}
	if gotPath != "/api/videos/77/episodes/3/playback" {
		t.Errorf("自定义播放路由未生效: %q", gotPath)
	}
	if info.URL != "https://cdn.example.com/y/3.mp4" {
		t.Errorf("播放地址解析异常: %q", info.URL)
	}
}

func TestRateLimit420(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(420)
	}))
	defer srv.Close()

	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	cfg.DramaListEndpoint = "/api/videos"
	_, err := NewClient(cfg).FetchCatalog(context.Background())
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("420 应识别为限流，实际错误: %v", err)
	}
}

func TestProbeDetectsCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/videos":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{
				map[string]any{"id": 9, "title": "探针剧", "total_episodes": 2},
			}})
		case "/api/videos/9":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"episodes": []any{map[string]any{"ep": 1, "url": "https://cdn.example.com/z/1.m3u8"}},
			}})
		case "/api/play":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"streams": map[string]any{"main": "https://cdn.example.com/z/1.m3u8"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	report, err := NewClient(cfg).Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe 失败: %v", err)
	}
	if report.CatalogPath != "/api/videos" {
		t.Errorf("应探测到 /api/videos，实际 %q", report.CatalogPath)
	}
	if report.CatalogSize != 1 {
		t.Errorf("清单数量异常: %d", report.CatalogSize)
	}
	if report.DetailPath != "ok" || report.PlayPath != "ok" {
		t.Errorf("详情/播放探测异常: detail=%q play=%q", report.DetailPath, report.PlayPath)
	}
}
