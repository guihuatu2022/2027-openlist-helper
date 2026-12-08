package store

import (
	"strings"
	"testing"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

func TestCleanRemotePath(t *testing.T) {
	cases := map[string]string{
		"":              "/",
		"a/b":           "/a/b",
		"/a//b/../c/":   "/a/c",
		"\\a\\b":        "/a/b",
		"  /dir/子目录/  ": "/dir/子目录",
	}
	for in, want := range cases {
		if got := CleanRemotePath(in); got != want {
			t.Errorf("CleanRemotePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathsOverlap(t *testing.T) {
	if !PathsOverlap("/a", "/a") {
		t.Error("相同路径应判定为重叠")
	}
	if !PathsOverlap("/a", "/a/b") {
		t.Error("父子目录应判定为重叠")
	}
	if PathsOverlap("/a", "/ab") {
		t.Error("前缀相同但不是父子目录，不应判定重叠")
	}
	if !PathsOverlap("/", "/x") {
		t.Error("根目录与任何路径都重叠")
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	hashed := HashPasswordPBKDF2("s3cret-pass")
	if len(hashed) < 20 {
		t.Fatalf("摘要格式异常: %q", hashed)
	}
	ok, upgrade := VerifyPassword("admin", "s3cret-pass", hashed)
	if !ok || upgrade {
		t.Fatalf("正确口令校验失败 ok=%v upgrade=%v", ok, upgrade)
	}
	if ok, _ := VerifyPassword("admin", "wrong-pass", hashed); ok {
		t.Fatal("错误口令不应通过")
	}
	// 旧版单轮摘要：应通过校验并提示需要升级
	legacy := HashPassword("admin", "s3cret-pass")
	ok, upgrade = VerifyPassword("admin", "s3cret-pass", legacy)
	if !ok || !upgrade {
		t.Fatalf("旧摘要兼容失败 ok=%v upgrade=%v", ok, upgrade)
	}
	// 相同口令两次哈希必须不同（随机盐）
	if HashPasswordPBKDF2("same") == HashPasswordPBKDF2("same") {
		t.Fatal("PBKDF2 摘要未使用随机盐")
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	box, err := config.NewSecretBox(dir)
	if err != nil {
		t.Fatalf("初始化密钥盒失败: %v", err)
	}
	st, err := Open(dir, box)
	if err != nil {
		t.Fatalf("打开数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestOpenSeedsDefaults(t *testing.T) {
	st := newTestStore(t)

	cfg, err := st.LoadSettings()
	if err != nil {
		t.Fatalf("读取默认配置失败: %v", err)
	}
	if cfg.PoolPrefetchCount != 2 || cfg.MinFreeDiskMB != 2048 {
		t.Errorf("默认配置异常: %+v", cfg)
	}
	if len(cfg.ModuleOrder) != 3 {
		t.Errorf("默认编排顺序异常: %v", cfg.ModuleOrder)
	}

	profiles, err := st.ListNamingProfiles()
	if err != nil {
		t.Fatalf("读取加工套餐失败: %v", err)
	}
	if len(profiles) < 3 {
		t.Errorf("应播种 3 套默认加工套餐，实际 %d", len(profiles))
	}
}

func TestSettingsSecretsRoundTrip(t *testing.T) {
	st := newTestStore(t)
	cfg, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SMTPPass = "qq-auth-code-1234"
	cfg.OpenListPassword = "ol-pass"
	if err := st.SaveSettings(cfg); err != nil {
		t.Fatalf("保存配置失败: %v", err)
	}
	// 落库内容必须是密文
	var raw string
	if err := st.DB.QueryRow(`SELECT val FROM kv_settings WHERE key='system_settings'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "qq-auth-code-1234") {
		t.Fatal("SMTP 授权码以明文落库")
	}
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.SMTPPass != "qq-auth-code-1234" || got.OpenListPassword != "ol-pass" {
		t.Fatalf("密文回读失败: %+v", got)
	}
}

func TestRuleRejectsOverlappingPaths(t *testing.T) {
	st := newTestStore(t)
	_, err := st.SaveRule(config.SyncRule{
		Name:       "冲突规则",
		TaskType:   "move",
		SourcePath: "/data/dramas",
		TargetPath: "/data/dramas/sub",
	})
	if err == nil {
		t.Fatal("源路径与目标路径重叠时必须拒绝保存")
	}
	if _, err := st.SaveRule(config.SyncRule{
		Name:       "正常规则",
		TaskType:   "move",
		SourcePath: "/old/dramas",
		TargetPath: "/new/dramas",
	}); err != nil {
		t.Fatalf("正常规则不应被拒绝: %v", err)
	}
}

func TestTicketLifecycle(t *testing.T) {
	st := newTestStore(t)
	fp := "move:1:/old/a.mp4:1024"
	id, err := st.UpsertTicket(config.TransportTicket{
		Fingerprint:  fp,
		RuleID:       1,
		ActionType:   "move",
		Title:        "a.mp4",
		TargetPath:   "/new/a.mp4",
		ExpectedSize: 1024,
		State:        "queued",
	})
	if err != nil {
		t.Fatalf("写入运输单失败: %v", err)
	}
	if st.HasCompletedFingerprint(fp) {
		t.Fatal("尚未完成却判定为已完成")
	}
	// 同一指纹重复入队应复用同一行（幂等）
	if _, err := st.UpsertTicket(config.TransportTicket{
		Fingerprint: fp,
		RuleID:      1,
		ActionType:  "move",
		Title:       "a.mp4",
		TargetPath:  "/new/a.mp4",
		State:       "queued",
	}); err != nil {
		t.Fatal(err)
	}
	if all, err := st.ListTicketsByStates(nil, 10); err != nil || len(all) != 1 {
		t.Fatalf("重复入队应保持 1 行，实际 %d 行（err=%v）", len(all), err)
	}
	if err := st.UpdateTicketState(id, "completed", "", "", 1024); err != nil {
		t.Fatal(err)
	}
	if !st.HasCompletedFingerprint(fp) {
		t.Fatal("完成后指纹未生效")
	}
	list, err := st.ListTicketsByStates([]string{"completed"}, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("按状态查询异常: %v len=%d", err, len(list))
	}
}

func TestDailyQuotaAccumulates(t *testing.T) {
	st := newTestStore(t)
	day := "2026-12-08"
	if err := st.RecordQuotaUsage(day, 3, 1000, true, "move"); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordQuotaUsage(day, 3, 500, false, "update"); err != nil {
		t.Fatal(err)
	}
	usage, err := st.GetDailyQuota(day, 3)
	if err != nil {
		t.Fatal(err)
	}
	if usage.BytesWritten != 1500 || usage.VideoFiles != 1 || usage.AuxFiles != 1 || usage.MoveCount != 1 || usage.UpdateCount != 1 {
		t.Fatalf("配额累加异常: %+v", usage)
	}
}

func TestMountCooldownRoundTrip(t *testing.T) {
	st := newTestStore(t)
	id, err := st.SaveMount(config.StorageMount{
		Name:          "Teldrive",
		RootPath:      "/teldrive",
		Role:          "target_archive",
		DailyMaxGB:    15,
		DailyMaxFiles: 200,
		MinPauseSec:   8,
		MaxPauseSec:   20,
		CooldownHours: 24,
		Enabled:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	if err := st.SetMountCooldown(id, until, "测试熔断", 3); err != nil {
		t.Fatal(err)
	}
	m, err := st.GetMount(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.CooldownReason != "测试熔断" || m.ConsecutiveFail != 3 || m.CooldownUntil == "" {
		t.Fatalf("冷静锁字段回读异常: %+v", m)
	}
	parsed, err := time.Parse(time.RFC3339, m.CooldownUntil)
	if err != nil || !parsed.Equal(until) {
		t.Fatalf("冷静锁时间回读异常: %v vs %v", parsed, until)
	}
}
