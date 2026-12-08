package engine

import (
	"fmt"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

func TodayInTimezone(tzName string) string {
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return time.Now().In(loc).Format("2006-01-02")
}

func IsMountCoolingDown(m *config.StorageMount) (bool, string) {
	if m == nil || m.CooldownUntil == "" {
		return false, ""
	}
	t, err := time.Parse(time.RFC3339, m.CooldownUntil)
	if err != nil {
		return false, ""
	}
	if time.Now().Before(t) {
		return true, fmt.Sprintf("冷静锁生效中（至 %s，原因：%s）", t.Format("01-02 15:04"), m.CooldownReason)
	}
	return false, ""
}

func CanMountAccept(st *store.Store, m *config.StorageMount, tzName string, incomingBytes int64) (bool, string) {
	if m == nil {
		return true, ""
	}
	if !m.Enabled {
		return false, "目标盘已停用"
	}
	if cooling, msg := IsMountCoolingDown(m); cooling {
		return false, msg
	}
	today := TodayInTimezone(tzName)
	usage, err := st.GetDailyQuota(today, m.ID)
	if err != nil {
		return false, err.Error()
	}
	maxBytes := int64(m.DailyMaxGB * 1024 * 1024 * 1024)
	if maxBytes > 0 && usage.BytesWritten+incomingBytes > maxBytes {
		return false, fmt.Sprintf("已达今日体积上限 (%.1f GB)", m.DailyMaxGB)
	}
	if m.DailyMaxFiles > 0 && usage.VideoFiles+usage.AuxFiles >= m.DailyMaxFiles {
		return false, fmt.Sprintf("已达今日文件数上限 (%d 个)", m.DailyMaxFiles)
	}
	return true, ""
}
