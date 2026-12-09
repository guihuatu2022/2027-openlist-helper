package engine

import (
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/openlist"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

func TestIsDirEmptyOrResidualOnly(t *testing.T) {
	if !isDirEmptyOrResidualOnly(nil) {
		t.Fatal("empty dir should be treated as empty")
	}
	if !isDirEmptyOrResidualOnly([]openlist.FSObject{
		{Name: "README.md", IsDir: false},
		{Name: ".DS_Store", IsDir: false},
	}) {
		t.Fatal("README.md and .DS_Store only should be treated as empty/residual")
	}
	if isDirEmptyOrResidualOnly([]openlist.FSObject{
		{Name: "README.md", IsDir: false},
		{Name: "第001集.mp4", IsDir: false},
	}) {
		t.Fatal("dir containing video should NOT be treated as empty")
	}
	if isDirEmptyOrResidualOnly([]openlist.FSObject{
		{Name: "sub", IsDir: true},
	}) {
		t.Fatal("dir containing subdir should NOT be treated as empty")
	}
}

func TestV232StorePersistenceAndCleanup(t *testing.T) {
	dir := t.TempDir()
	sb, err := config.NewSecretBox(dir)
	if err != nil {
		t.Fatalf("NewSecretBox: %v", err)
	}
	st, err := store.Open(dir, sb)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// 1. DeleteStaleLocalItemsUnderDir removes deleted folders without touching other roots
	_ = st.UpsertLocalItem(config.LocalItem{Title: "A", NormalizedKey: "a", RemotePath: "/DirA/A [已完结]", EpisodeCount: 10, Status: "completed"})
	_ = st.UpsertLocalItem(config.LocalItem{Title: "B", NormalizedKey: "b", RemotePath: "/DirA/B [连载中]", EpisodeCount: 5, Status: "ongoing"})
	_ = st.UpsertLocalItem(config.LocalItem{Title: "C", NormalizedKey: "c", RemotePath: "/DirB/C [已完结]", EpisodeCount: 8, Status: "completed"})

	removed, err := st.DeleteStaleLocalItemsUnderDir("/DirA", map[string]struct{}{
		"/DirA/A [已完结]": {},
	})
	if err != nil || removed != 1 {
		t.Fatalf("expected 1 stale item removed, got removed=%d err=%v", removed, err)
	}
	items, _ := st.ListLocalItems()
	if len(items) != 2 {
		t.Fatalf("expected 2 remaining local items, got %d", len(items))
	}

	// 2. Persisted rule daily quota across runs
	rule := config.SyncRule{ID: 7, Name: "追更", MaxDailyFiles: 2, MaxDailyGB: 0}
	today := TodayInTimezone("Asia/Shanghai")
	if ok, _ := CanRuleAccept(st, rule, "Asia/Shanghai", 100); !ok {
		t.Fatal("rule should accept before quota reached")
	}
	_ = st.RecordRuleQuotaUsage(today, 7, 100)
	_ = st.RecordRuleQuotaUsage(today, 7, 100)
	if ok, _ := CanRuleAccept(st, rule, "Asia/Shanghai", 100); ok {
		t.Fatal("rule should pause after 2 files persisted in DB")
	}

	// 3. UpdatePendingTicketsDirPrefix updates queued/ready/quarantined but not completed
	id1, _ := st.UpsertTicket(config.TransportTicket{
		Fingerprint: "t1", TargetPath: "/DirB/测试剧 [连载中]/第005集.mp4", State: "queued",
	})
	id2, _ := st.UpsertTicket(config.TransportTicket{
		Fingerprint: "t2", TargetPath: "/DirB/测试剧 [连载中]/第001集.mp4", State: "completed",
	})
	_ = st.UpdatePendingTicketsDirPrefix("/DirB/测试剧 [连载中]", "/DirB/测试剧 [已完结]")

	queued, _ := st.ListTicketsByStates([]string{"queued"}, 10)
	if len(queued) != 1 || queued[0].ID != id1 || queued[0].TargetPath != "/DirB/测试剧 [已完结]/第005集.mp4" {
		t.Fatalf("expected queued ticket target_path updated, got %+v", queued)
	}
	done, _ := st.ListTicketsByStates([]string{"completed"}, 10)
	if len(done) != 1 || done[0].ID != id2 || done[0].TargetPath != "/DirB/测试剧 [连载中]/第001集.mp4" {
		t.Fatalf("completed ticket should remain untouched, got %+v", done)
	}

	// 4. Move write-through IncrementLocalItemEpisode
	_ = st.IncrementLocalItemEpisode(1, "新搬剧", "新搬剧", "/DirB/新搬剧 [已完结]", "completed")
	_ = st.IncrementLocalItemEpisode(1, "新搬剧", "新搬剧", "/DirB/新搬剧 [已完结]", "completed")
	allItems, _ := st.ListLocalItems()
	found := false
	for _, it := range allItems {
		if it.RemotePath == "/DirB/新搬剧 [已完结]" {
			found = true
			if it.EpisodeCount != 2 {
				t.Fatalf("expected episode_count=2, got %d", it.EpisodeCount)
			}
		}
	}
	if !found {
		t.Fatal("expected write-through local item for moved drama")
	}
}

func TestTicketDisplayName(t *testing.T) {
	// 历史遗留的仅含「第002集」的搬运单，也能自动补全剧名
	got := ticketDisplayName(config.TransportTicket{
		ActionType: "move",
		Title:      "第002集",
		TargetPath: "/Teldrive[短剧]/妈妈陪儿子高考 [连载中]/第002集.mp4",
	})
	want := "搬运·妈妈陪儿子高考 / 第002集"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	// 追更单已含剧名时不重复拼接
	got2 := ticketDisplayName(config.TransportTicket{
		ActionType: "update",
		Title:      "妈妈陪儿子高考 第018集",
		TargetPath: "/Teldrive[短剧]/妈妈陪儿子高考 [已完结]/第018集.mp4",
	})
	want2 := "追更·妈妈陪儿子高考 第018集"
	if got2 != want2 {
		t.Fatalf("got %q, want %q", got2, want2)
	}
}
