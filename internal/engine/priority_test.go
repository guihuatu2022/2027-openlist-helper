package engine

import (
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
)

func TestBuildLedgerOverviewFiveListsAndUpdatePriority(t *testing.T) {
	st := newTestStore(t)
	cfg := config.DefaultSettings()
	cfg.InventoryDirs = []string{"/115/旧短剧", "/TG/短剧库"}
	if err := st.SaveSettings(cfg); err != nil {
		t.Fatal(err)
	}
	mountID, _ := st.SaveMount(config.StorageMount{Name: "TG盘", RootPath: "/TG", Enabled: true})
	_, _ = st.SaveRule(config.SyncRule{
		Name: "短剧追更", TaskType: "drama_update", TargetMountID: mountID,
		TargetPath: "/TG/短剧库", Enabled: true,
	})

	// 两张目录各自存了不同的剧：剧A在旧目录(/115/旧短剧)，剧B已在目标目录(/TG/短剧库)
	_ = st.UpsertLocalItem(config.LocalItem{
		Title: "旧盘剧A", NormalizedKey: naming.NormalizeKey("旧盘剧A"),
		RemotePath: "/115/旧短剧/旧盘剧A【连载中】", EpisodeCount: 10, Status: "ongoing",
	})
	_ = st.UpsertLocalItem(config.LocalItem{
		Title: "目标盘剧B", NormalizedKey: naming.NormalizeKey("目标盘剧B"),
		RemotePath: "/TG/短剧库/目标盘剧B【连载中】", EpisodeCount: 20, Status: "ongoing",
	})

	// 云端清单：剧A、剧B 均有更新，剧C 是新剧
	_ = st.UpsertCloudDrama(config.CloudDrama{DramaID: "1", Title: "旧盘剧A", NormalizedKey: naming.NormalizeKey("旧盘剧A"), TotalEpisodes: 15, Status: "ongoing"})
	_ = st.UpsertCloudDrama(config.CloudDrama{DramaID: "2", Title: "目标盘剧B", NormalizedKey: naming.NormalizeKey("目标盘剧B"), TotalEpisodes: 25, Status: "ongoing"})
	_ = st.UpsertCloudDrama(config.CloudDrama{DramaID: "3", Title: "云端新剧C", NormalizedKey: naming.NormalizeKey("云端新剧C"), TotalEpisodes: 40, Status: "completed"})

	ov, err := BuildLedgerOverview(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.CloudDramas) != 3 {
		t.Fatalf("视频源清单应为 3 部，实际 %d", len(ov.CloudDramas))
	}
	if len(ov.DirGroups) != 2 {
		t.Fatalf("各目录分清单应为 2 张，实际 %d", len(ov.DirGroups))
	}
	if len(ov.MergedItems) != 2 {
		t.Fatalf("合并汇总清单应为 2 部，实际 %d", len(ov.MergedItems))
	}
	if len(ov.UpdateList) != 2 {
		t.Fatalf("待更新清单应为 2 部，实际 %d", len(ov.UpdateList))
	}
	// 目标目录里的剧B必须排在待更新清单第 1 位！
	if ov.UpdateList[0].Title != "目标盘剧B" || !ov.UpdateList[0].InTargetDir {
		t.Errorf("目标目录里的剧应排最前，实际第 1 位为 %+v", ov.UpdateList[0])
	}
	if ov.UpdateList[1].Title != "旧盘剧A" || ov.UpdateList[1].InTargetDir {
		t.Errorf("待搬运目录里的剧应排次优，实际第 2 位为 %+v", ov.UpdateList[1])
	}
	if len(ov.NewList) != 1 || ov.NewList[0].Title != "云端新剧C" {
		t.Fatalf("新下载清单应只含 云端新剧C，实际 %+v", ov.NewList)
	}
}
