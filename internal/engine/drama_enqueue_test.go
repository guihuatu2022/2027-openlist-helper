package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
	"github.com/guihuatu2022/2027-openlist-helper/internal/notify"
	"github.com/guihuatu2022/2027-openlist-helper/internal/openlist"
)

// fakeDramaServer 模拟短剧源站的分集接口
func fakeDramaServer(t *testing.T, episodes int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/episodes") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		type ep struct {
			EpisodeNo int    `json:"episode_no"`
			PlayURL   string `json:"play_url"`
		}
		list := make([]ep, 0, episodes)
		for i := 1; i <= episodes; i++ {
			list = append(list, ep{EpisodeNo: i, PlayURL: fmt.Sprintf("https://cdn.example.com/e%d.m3u8", i)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDramaTestEngine(t *testing.T) (*Engine, int64, int64) {
	t.Helper()
	st := newTestStore(t)
	mountID, err := st.SaveMount(config.StorageMount{
		Name: "归档盘", RootPath: "/tv", Role: "target_archive",
		DailyMaxGB: 10, DailyMaxFiles: 200, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	profileID, err := st.SaveNamingProfile(config.NamingProfile{
		Name:           "测试追更套餐",
		Mode:           "drama",
		FolderTemplate: "{title} [{status}]",
		FileTemplate:   "第{ep:03d}集.mp4",
	})
	if err != nil {
		t.Fatal(err)
	}
	ruleID, err := st.SaveRule(config.SyncRule{
		Name: "短剧追更", TaskType: "drama_track",
		TargetMountID: mountID, TargetPath: "/tv/drama", NamingProfileID: profileID, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(st, openlist.NewClient("", "", "", ""), notify.NewNotifier(), t.TempDir())
	return eng, mountID, ruleID
}

func TestEnqueueDramaTicketsForNewDrama(t *testing.T) {
	eng, mountID, ruleID := newDramaTestEngine(t)
	srv := fakeDramaServer(t, 3)
	if err := eng.Store.UpsertCloudDrama(config.CloudDrama{
		DramaID: "d1", Title: "某剧", NormalizedKey: naming.NormalizeKey("某剧"),
		TotalEpisodes: 3, Status: "ongoing",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	cfg.NewDramaReservePct = 100

	plan := &DiffPlan{NewDramas: []DiffItem{{
		ActionType: "new", RuleID: ruleID, TargetMountID: mountID,
		Title: "某剧", DramaID: "d1", FromEpisode: 1, ToEpisode: 3,
	}}}
	eng.enqueueDramaTickets(context.Background(), cfg, plan)

	list, err := eng.Store.ListTicketsByStates([]string{"queued"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("应为 3 集生成运输单，实际 %d 张", len(list))
	}
	want := "/tv/drama/某剧 [连载中]/第001集.mp4"
	found := false
	for _, ticket := range list {
		if ticket.TargetPath == want {
			found = true
			if ticket.SourceURL == "" {
				t.Error("追更运输单缺少播放地址")
			}
			if ticket.ActionType != "new" {
				t.Errorf("来源类型应为 new，实际 %q", ticket.ActionType)
			}
			if ticket.EpisodeNo != 1 {
				t.Errorf("集号应为 1，实际 %d", ticket.EpisodeNo)
			}
		}
	}
	if !found {
		t.Errorf("未找到目标路径 %q，实际：%v", want, targetPaths(list))
	}
}

func TestEnqueueDramaTicketsRespectsReserveQuota(t *testing.T) {
	eng, mountID, ruleID := newDramaTestEngine(t)
	srv := fakeDramaServer(t, 3)
	if err := eng.Store.UpsertCloudDrama(config.CloudDrama{DramaID: "d2", Title: "另一部", TotalEpisodes: 3}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	// 日文件上限 200 × 1% = 2 集保底名额
	cfg.NewDramaReservePct = 1
	// 先占掉 2 个新剧名额
	day := TodayInTimezone(cfg.Timezone)
	for i := 0; i < 2; i++ {
		if err := eng.Store.RecordQuotaUsage(day, mountID, 1, true, "new"); err != nil {
			t.Fatal(err)
		}
	}
	plan := &DiffPlan{NewDramas: []DiffItem{{
		ActionType: "new", RuleID: ruleID, TargetMountID: mountID,
		Title: "另一部", DramaID: "d2", FromEpisode: 1, ToEpisode: 3,
	}}}
	eng.enqueueDramaTickets(context.Background(), cfg, plan)

	list, _ := eng.Store.ListTicketsByStates([]string{"queued"}, 10)
	if len(list) != 0 {
		t.Fatalf("新剧保底名额用完后不应再生成运输单，实际 %d 张", len(list))
	}
}

func TestEnqueueDramaTicketsSkipsCompletedFingerprint(t *testing.T) {
	eng, mountID, ruleID := newDramaTestEngine(t)
	srv := fakeDramaServer(t, 2)
	if err := eng.Store.UpsertCloudDrama(config.CloudDrama{DramaID: "d3", Title: "已收录", TotalEpisodes: 2}); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultSettings()
	cfg.DramaPrimaryURL = srv.URL
	plan := &DiffPlan{Updates: []DiffItem{{
		ActionType: "update", RuleID: ruleID, TargetMountID: mountID,
		Title: "已收录", DramaID: "d3", TargetPath: "/tv/drama/已收录",
		FromEpisode: 1, ToEpisode: 2,
	}}}
	// 第一轮生成 2 张
	eng.enqueueDramaTickets(context.Background(), cfg, plan)
	list, _ := eng.Store.ListTicketsByStates([]string{"queued"}, 10)
	if len(list) != 2 {
		t.Fatalf("首轮应生成 2 张，实际 %d", len(list))
	}
	// 标记第 1 集完成，第二轮只应补出第 2 集的新单（第 1 集不再重复入队）
	if err := eng.Store.UpdateTicketState(list[0].ID, "completed", "", "", list[0].ExpectedSize); err != nil {
		t.Fatal(err)
	}
	for _, ticket := range list[1:] {
		if err := eng.Store.UpdateTicketState(ticket.ID, "completed", "", "", ticket.ExpectedSize); err != nil {
			t.Fatal(err)
		}
	}
	eng.enqueueDramaTickets(context.Background(), cfg, plan)
	list, _ = eng.Store.ListTicketsByStates([]string{"queued"}, 10)
	if len(list) != 0 {
		t.Fatalf("已完成的集数不应重复入队，实际 %d 张", len(list))
	}
}

func targetPaths(list []config.TransportTicket) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.TargetPath)
	}
	return out
}
