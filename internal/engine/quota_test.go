package engine

import (
	"testing"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	box, err := config.NewSecretBox(dir)
	if err != nil {
		t.Fatalf("初始化密钥盒失败: %v", err)
	}
	st, err := store.Open(dir, box)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestCanMountAccept(t *testing.T) {
	st := newTestStore(t)
	id, err := st.SaveMount(config.StorageMount{
		Name:          "测试盘",
		RootPath:      "/test",
		Role:          "target_archive",
		DailyMaxGB:    1,
		DailyMaxFiles: 10,
		CooldownHours: 24,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := st.GetMount(id)
	if err != nil {
		t.Fatal(err)
	}

	if ok, reason := CanMountAccept(st, m, "Asia/Shanghai", 10*1024*1024); !ok {
		t.Fatalf("空配额下应允许写入，拒绝原因：%s", reason)
	}
	if ok, _ := CanMountAccept(st, m, "Asia/Shanghai", 2*1024*1024*1024); ok {
		t.Fatal("超出日体积上限仍被允许")
	}

	// 冷静锁生效
	m.CooldownUntil = time.Now().Add(time.Hour).Format(time.RFC3339)
	m.CooldownReason = "测试"
	if ok, reason := CanMountAccept(st, m, "Asia/Shanghai", 1); ok || reason == "" {
		t.Fatal("冷静锁期间不应允许写入")
	}
	// 冷静锁过期
	m.CooldownUntil = time.Now().Add(-time.Minute).Format(time.RFC3339)
	if ok, _ := CanMountAccept(st, m, "Asia/Shanghai", 1); !ok {
		t.Fatal("冷静锁过期后应恢复写入")
	}
	// 停用
	m.Enabled = false
	if ok, _ := CanMountAccept(st, m, "Asia/Shanghai", 1); ok {
		t.Fatal("停用的网盘不应允许写入")
	}
}

func TestCanMountAcceptHonorsFileQuota(t *testing.T) {
	st := newTestStore(t)
	id, err := st.SaveMount(config.StorageMount{
		Name:          "小配额盘",
		RootPath:      "/quota",
		Role:          "target_archive",
		DailyMaxGB:    0,
		DailyMaxFiles: 2,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := st.GetMount(id)
	day := TodayInTimezone("Asia/Shanghai")
	if err := st.RecordQuotaUsage(day, id, 100, true, "move"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordQuotaUsage(day, id, 100, true, "update"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := CanMountAccept(st, m, "Asia/Shanghai", 1); ok {
		t.Fatal("达到日文件上限后不应再允许写入")
	}
}

func TestTodayInTimezoneFallsBack(t *testing.T) {
	if got := TodayInTimezone("不存在的时区"); len(got) != 10 {
		t.Fatalf("非法时区应回退到东八区，got %q", got)
	}
}

func TestRelativeSubDir(t *testing.T) {
	cases := []struct{ base, src, want string }{
		{"/old", "/old/sub/a.mp4", "sub"},
		{"/old", "/old/a.mp4", ""},
		{"/old", "/other/a.mp4", ""},
		{"/", "/x/a.mp4", "x"},
		{"/old/deep", "/old/deep/a/b/c.mp4", "a/b"},
	}
	for _, c := range cases {
		if got := relativeSubDir(c.base, c.src); got != c.want {
			t.Errorf("relativeSubDir(%q,%q) = %q, want %q", c.base, c.src, got, c.want)
		}
	}
}

func TestMatchExt(t *testing.T) {
	if !matchExt("", "任意.txt") {
		t.Error("空白名单应放行所有扩展名")
	}
	if !matchExt("mp4,mkv", "影片.MP4") {
		t.Error("扩展名匹配应忽略大小写")
	}
	if !matchExt(".ts|.flv", "切片.ts") {
		t.Error("应支持点号与竖线分隔")
	}
	if matchExt("mp4", "说明.txt") {
		t.Error("不在白名单内的扩展名应被过滤")
	}
	if matchExt("mp4", "无扩展名") {
		t.Error("无扩展名的文件应被过滤")
	}
}
