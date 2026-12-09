package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func CleanRemotePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	p = strings.ReplaceAll(p, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	c := path.Clean(p)
	if c == "." {
		return "/"
	}
	return c
}

func PathsOverlap(a, b string) bool {
	ca := CleanRemotePath(a)
	cb := CleanRemotePath(b)
	if ca == cb {
		return true
	}
	if ca == "/" || cb == "/" {
		return true
	}
	return strings.HasPrefix(ca+"/", cb+"/") || strings.HasPrefix(cb+"/", ca+"/")
}

// --- Settings ---

func (s *Store) LoadSettings() (config.SystemSettings, error) {
	cfg := config.DefaultSettings()
	var raw string
	err := s.DB.QueryRow(`SELECT val FROM kv_settings WHERE key = 'system_settings'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return cfg, err
	}
	cfg.OpenListPassword, _ = s.Secret.Decrypt(cfg.OpenListPassword)
	cfg.OpenListToken, _ = s.Secret.Decrypt(cfg.OpenListToken)
	cfg.DramaAccessCode, _ = s.Secret.Decrypt(cfg.DramaAccessCode)
	cfg.DramaCoverKey, _ = s.Secret.Decrypt(cfg.DramaCoverKey)
	cfg.SMTPPass, _ = s.Secret.Decrypt(cfg.SMTPPass)
	cfg.TelegramBotToken, _ = s.Secret.Decrypt(cfg.TelegramBotToken)
	cfg.CodeLookupToken, _ = s.Secret.Decrypt(cfg.CodeLookupToken)
	cfg.TranslateAPIKey, _ = s.Secret.Decrypt(cfg.TranslateAPIKey)

	s.Secret.RegisterSecret(cfg.OpenListPassword)
	s.Secret.RegisterSecret(cfg.OpenListToken)
	s.Secret.RegisterSecret(cfg.DramaAccessCode)
	s.Secret.RegisterSecret(cfg.SMTPPass)
	s.Secret.RegisterSecret(cfg.TelegramBotToken)
	s.Secret.RegisterSecret(cfg.CodeLookupToken)
	s.Secret.RegisterSecret(cfg.TranslateAPIKey)
	return cfg, nil
}

func (s *Store) SaveSettings(cfg config.SystemSettings) error {
	clone := cfg
	var err error
	if clone.OpenListPassword, err = s.Secret.Encrypt(clone.OpenListPassword); err != nil {
		return err
	}
	if clone.OpenListToken, err = s.Secret.Encrypt(clone.OpenListToken); err != nil {
		return err
	}
	if clone.DramaAccessCode, err = s.Secret.Encrypt(clone.DramaAccessCode); err != nil {
		return err
	}
	if clone.DramaCoverKey, err = s.Secret.Encrypt(clone.DramaCoverKey); err != nil {
		return err
	}
	if clone.SMTPPass, err = s.Secret.Encrypt(clone.SMTPPass); err != nil {
		return err
	}
	if clone.TelegramBotToken, err = s.Secret.Encrypt(clone.TelegramBotToken); err != nil {
		return err
	}
	if clone.CodeLookupToken, err = s.Secret.Encrypt(clone.CodeLookupToken); err != nil {
		return err
	}
	if clone.TranslateAPIKey, err = s.Secret.Encrypt(clone.TranslateAPIKey); err != nil {
		return err
	}
	b, err := json.Marshal(clone)
	if err != nil {
		return err
	}
	now := time.Now().Format(time.RFC3339)
	_, err = s.DB.Exec(
		`INSERT INTO kv_settings(key, val, updated_at) VALUES('system_settings', ?, ?)
		 ON CONFLICT(key) DO UPDATE SET val=excluded.val, updated_at=excluded.updated_at`,
		string(b), now,
	)
	if err == nil {
		s.Secret.RegisterSecret(cfg.OpenListPassword)
		s.Secret.RegisterSecret(cfg.OpenListToken)
		s.Secret.RegisterSecret(cfg.DramaAccessCode)
		s.Secret.RegisterSecret(cfg.SMTPPass)
		s.Secret.RegisterSecret(cfg.TelegramBotToken)
		s.Secret.RegisterSecret(cfg.CodeLookupToken)
		s.Secret.RegisterSecret(cfg.TranslateAPIKey)
	}
	return err
}

// --- Storage Mounts ---

func (s *Store) ListMounts() ([]config.StorageMount, error) {
	rows, err := s.DB.Query(`SELECT id, name, root_path, role, daily_max_gb, daily_max_files, min_pause_sec, max_pause_sec, cooldown_hours, cooldown_until, cooldown_reason, consecutive_fail, enabled FROM storage_mounts ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []config.StorageMount
	for rows.Next() {
		var m config.StorageMount
		var en int
		if err := rows.Scan(&m.ID, &m.Name, &m.RootPath, &m.Role, &m.DailyMaxGB, &m.DailyMaxFiles, &m.MinPauseSec, &m.MaxPauseSec, &m.CooldownHours, &m.CooldownUntil, &m.CooldownReason, &m.ConsecutiveFail, &en); err != nil {
			return nil, err
		}
		m.Enabled = en == 1
		list = append(list, m)
	}
	return list, nil
}

func (s *Store) GetMount(id int64) (*config.StorageMount, error) {
	var m config.StorageMount
	var en int
	err := s.DB.QueryRow(`SELECT id, name, root_path, role, daily_max_gb, daily_max_files, min_pause_sec, max_pause_sec, cooldown_hours, cooldown_until, cooldown_reason, consecutive_fail, enabled FROM storage_mounts WHERE id=?`, id).
		Scan(&m.ID, &m.Name, &m.RootPath, &m.Role, &m.DailyMaxGB, &m.DailyMaxFiles, &m.MinPauseSec, &m.MaxPauseSec, &m.CooldownHours, &m.CooldownUntil, &m.CooldownReason, &m.ConsecutiveFail, &en)
	if err != nil {
		return nil, err
	}
	m.Enabled = en == 1
	return &m, nil
}

func (s *Store) SaveMount(m config.StorageMount) (int64, error) {
	m.RootPath = CleanRemotePath(m.RootPath)
	if m.Name == "" {
		return 0, errors.New("网盘名称不能为空")
	}
	if m.CooldownHours <= 0 {
		m.CooldownHours = 24
	}
	if m.ID > 0 {
		_, err := s.DB.Exec(`UPDATE storage_mounts SET name=?, root_path=?, role=?, daily_max_gb=?, daily_max_files=?, min_pause_sec=?, max_pause_sec=?, cooldown_hours=?, enabled=? WHERE id=?`,
			m.Name, m.RootPath, m.Role, m.DailyMaxGB, m.DailyMaxFiles, m.MinPauseSec, m.MaxPauseSec, m.CooldownHours, boolToInt(m.Enabled), m.ID)
		return m.ID, err
	}
	res, err := s.DB.Exec(`INSERT INTO storage_mounts(name, root_path, role, daily_max_gb, daily_max_files, min_pause_sec, max_pause_sec, cooldown_hours, enabled) VALUES(?,?,?,?,?,?,?,?,?)`,
		m.Name, m.RootPath, m.Role, m.DailyMaxGB, m.DailyMaxFiles, m.MinPauseSec, m.MaxPauseSec, m.CooldownHours, boolToInt(m.Enabled))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteMount(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM storage_mounts WHERE id=?`, id)
	return err
}

func (s *Store) SetMountCooldown(id int64, until time.Time, reason string, consecutiveFail int) error {
	untilStr := ""
	if !until.IsZero() {
		untilStr = until.Format(time.RFC3339)
	}
	_, err := s.DB.Exec(`UPDATE storage_mounts SET cooldown_until=?, cooldown_reason=?, consecutive_fail=? WHERE id=?`,
		untilStr, reason, consecutiveFail, id)
	return err
}

// --- Naming Profiles ---

func (s *Store) ListNamingProfiles() ([]config.NamingProfile, error) {
	rows, err := s.DB.Query(`SELECT id, name, mode, strip_regex, extract_regex, convert_to_simple, lookup_endpoint, lookup_api_key, folder_template, file_template, generate_readme, fallback_policy, description FROM naming_profiles ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []config.NamingProfile
	for rows.Next() {
		var p config.NamingProfile
		var simp, rm int
		if err := rows.Scan(&p.ID, &p.Name, &p.Mode, &p.StripRegex, &p.ExtractRegex, &simp, &p.LookupEndpoint, &p.LookupAPIKey, &p.FolderTemplate, &p.FileTemplate, &rm, &p.FallbackPolicy, &p.Description); err != nil {
			return nil, err
		}
		p.ConvertToSimple = simp == 1
		p.GenerateReadme = rm == 1
		p.LookupAPIKey, _ = s.Secret.Decrypt(p.LookupAPIKey)
		list = append(list, p)
	}
	return list, nil
}

func (s *Store) GetNamingProfile(id int64) (*config.NamingProfile, error) {
	var p config.NamingProfile
	var simp, rm int
	err := s.DB.QueryRow(`SELECT id, name, mode, strip_regex, extract_regex, convert_to_simple, lookup_endpoint, lookup_api_key, folder_template, file_template, generate_readme, fallback_policy, description FROM naming_profiles WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &p.Mode, &p.StripRegex, &p.ExtractRegex, &simp, &p.LookupEndpoint, &p.LookupAPIKey, &p.FolderTemplate, &p.FileTemplate, &rm, &p.FallbackPolicy, &p.Description)
	if err != nil {
		return nil, err
	}
	p.ConvertToSimple = simp == 1
	p.GenerateReadme = rm == 1
	p.LookupAPIKey, _ = s.Secret.Decrypt(p.LookupAPIKey)
	return &p, nil
}

func (s *Store) SaveNamingProfile(p config.NamingProfile) (int64, error) {
	if strings.TrimSpace(p.Name) == "" {
		return 0, errors.New("加工套餐名称不能为空")
	}
	encKey, err := s.Secret.Encrypt(p.LookupAPIKey)
	if err != nil {
		return 0, err
	}
	if p.ID > 0 {
		_, err := s.DB.Exec(`UPDATE naming_profiles SET name=?, mode=?, strip_regex=?, extract_regex=?, convert_to_simple=?, lookup_endpoint=?, lookup_api_key=?, folder_template=?, file_template=?, generate_readme=?, fallback_policy=?, description=? WHERE id=?`,
			p.Name, p.Mode, p.StripRegex, p.ExtractRegex, boolToInt(p.ConvertToSimple), p.LookupEndpoint, encKey, p.FolderTemplate, p.FileTemplate, boolToInt(p.GenerateReadme), p.FallbackPolicy, p.Description, p.ID)
		return p.ID, err
	}
	res, err := s.DB.Exec(`INSERT INTO naming_profiles(name, mode, strip_regex, extract_regex, convert_to_simple, lookup_endpoint, lookup_api_key, folder_template, file_template, generate_readme, fallback_policy, description) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.Name, p.Mode, p.StripRegex, p.ExtractRegex, boolToInt(p.ConvertToSimple), p.LookupEndpoint, encKey, p.FolderTemplate, p.FileTemplate, boolToInt(p.GenerateReadme), p.FallbackPolicy, p.Description)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteNamingProfile(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM naming_profiles WHERE id=?`, id)
	return err
}

// --- Sync Rules (支持步骤排序、递归搬家与路径重叠校验) ---

func (s *Store) ListRules() ([]config.SyncRule, error) {
	rows, err := s.DB.Query(`SELECT id, name, task_type, step_order, source_path, target_mount_id, target_path, naming_profile_id, clean_policy, trash_path, include_exts, min_size_mb, recursive, enable_code_rename, max_daily_gb, max_daily_files, enabled FROM sync_rules ORDER BY step_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []config.SyncRule
	for rows.Next() {
		var r config.SyncRule
		var rec, codeRen, en int
		if err := rows.Scan(&r.ID, &r.Name, &r.TaskType, &r.StepOrder, &r.SourcePath, &r.TargetMountID, &r.TargetPath, &r.NamingProfileID, &r.CleanPolicy, &r.TrashPath, &r.IncludeExts, &r.MinSizeMB, &rec, &codeRen, &r.MaxDailyGB, &r.MaxDailyFiles, &en); err != nil {
			return nil, err
		}
		r.Recursive = rec == 1
		r.EnableCodeRename = codeRen == 1
		r.Enabled = en == 1
		list = append(list, r)
	}
	return list, nil
}

func (s *Store) SaveRule(r config.SyncRule) (int64, error) {
	if strings.TrimSpace(r.Name) == "" {
		return 0, errors.New("规则名称不能为空")
	}
	if r.TaskType != "rename_code" {
		r.TargetPath = CleanRemotePath(r.TargetPath)
	}
	if r.TaskType == "move" || r.TaskType == "rename_code" {
		r.SourcePath = CleanRemotePath(r.SourcePath)
	}
	if r.TaskType == "move" && PathsOverlap(r.SourcePath, r.TargetPath) {
		return 0, errors.New("路径冲突拦截：源路径与目标路径不能相同或互为父子目录")
	}
	if r.TrashPath == "" {
		r.TrashPath = "/_trash_moved"
	} else {
		r.TrashPath = CleanRemotePath(r.TrashPath)
	}
	if r.CleanPolicy == "" {
		r.CleanPolicy = "trash"
	}
	if r.ID > 0 {
		_, err := s.DB.Exec(`UPDATE sync_rules SET name=?, task_type=?, step_order=?, source_path=?, target_mount_id=?, target_path=?, naming_profile_id=?, clean_policy=?, trash_path=?, include_exts=?, min_size_mb=?, recursive=?, enable_code_rename=?, max_daily_gb=?, max_daily_files=?, enabled=? WHERE id=?`,
			r.Name, r.TaskType, r.StepOrder, r.SourcePath, r.TargetMountID, r.TargetPath, r.NamingProfileID, r.CleanPolicy, r.TrashPath, r.IncludeExts, r.MinSizeMB, boolToInt(r.Recursive), boolToInt(r.EnableCodeRename), r.MaxDailyGB, r.MaxDailyFiles, boolToInt(r.Enabled), r.ID)
		return r.ID, err
	}
	if r.StepOrder <= 0 {
		var maxOrd int
		_ = s.DB.QueryRow(`SELECT COALESCE(MAX(step_order), 0) FROM sync_rules`).Scan(&maxOrd)
		r.StepOrder = maxOrd + 1
	}
	res, err := s.DB.Exec(`INSERT INTO sync_rules(name, task_type, step_order, source_path, target_mount_id, target_path, naming_profile_id, clean_policy, trash_path, include_exts, min_size_mb, recursive, enable_code_rename, max_daily_gb, max_daily_files, enabled) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Name, r.TaskType, r.StepOrder, r.SourcePath, r.TargetMountID, r.TargetPath, r.NamingProfileID, r.CleanPolicy, r.TrashPath, r.IncludeExts, r.MinSizeMB, boolToInt(r.Recursive), boolToInt(r.EnableCodeRename), r.MaxDailyGB, r.MaxDailyFiles, boolToInt(r.Enabled))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ReorderRules(ids []int64) error {
	for i, id := range ids {
		if _, err := s.DB.Exec(`UPDATE sync_rules SET step_order=? WHERE id=?`, i+1, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeleteRule(id int64) error {
	_, err := s.DB.Exec(`DELETE FROM sync_rules WHERE id=?`, id)
	return err
}

// --- Local Items (总库存清单 A) & Cloud Dramas (云端清单 B) ---

func (s *Store) UpsertLocalItem(item config.LocalItem) error {
	item.RemotePath = CleanRemotePath(item.RemotePath)
	if item.LastScannedAt == "" {
		item.LastScannedAt = time.Now().Format(time.RFC3339)
	}
	_, err := s.DB.Exec(`
		INSERT INTO local_items(mount_id, title, normalized_key, remote_path, episode_count, status, source_drama_id, pinned, blacklisted, last_scanned_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(remote_path) DO UPDATE SET
			title=excluded.title,
			normalized_key=excluded.normalized_key,
			episode_count=excluded.episode_count,
			status=excluded.status,
			source_drama_id=CASE WHEN excluded.source_drama_id<>'' THEN excluded.source_drama_id ELSE local_items.source_drama_id END,
			last_scanned_at=excluded.last_scanned_at
	`, item.MountID, item.Title, item.NormalizedKey, item.RemotePath, item.EpisodeCount, item.Status, item.SourceDramaID, boolToInt(item.Pinned), boolToInt(item.Blacklisted), item.LastScannedAt)
	return err
}

// RecordLocalEpisodeUploaded 写穿更新：每成功上传 1 集直接刷新本地账本，无需重新扫盘
func (s *Store) RecordLocalEpisodeUploaded(mountID int64, dramaID, title, normalizedKey, remoteDir, status string, epNo int) error {
	remoteDir = CleanRemotePath(remoteDir)
	now := time.Now().Format(time.RFC3339)
	if status == "" {
		status = "ongoing"
	}
	_, err := s.DB.Exec(`
		INSERT INTO local_items(mount_id, title, normalized_key, remote_path, episode_count, status, source_drama_id, last_scanned_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(remote_path) DO UPDATE SET
			episode_count = CASE WHEN excluded.episode_count > local_items.episode_count THEN excluded.episode_count ELSE local_items.episode_count END,
			status = CASE WHEN excluded.status = 'completed' THEN 'completed' ELSE local_items.status END,
			source_drama_id = CASE WHEN excluded.source_drama_id <> '' THEN excluded.source_drama_id ELSE local_items.source_drama_id END,
			last_scanned_at = excluded.last_scanned_at
	`, mountID, title, normalizedKey, remoteDir, epNo, status, dramaID, now)
	return err
}

// UpdateLocalItemPathAndStatus 追更完结自动改文件夹名后同步更新账本路径和状态
func (s *Store) UpdateLocalItemPathAndStatus(oldPath, newPath, status string) error {
	oldPath = CleanRemotePath(oldPath)
	newPath = CleanRemotePath(newPath)
	now := time.Now().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE local_items SET remote_path=?, status=?, last_scanned_at=? WHERE remote_path=?`,
		newPath, status, now, oldPath)
	return err
}

// IncrementLocalItemEpisode 搬运视频校验通过后实时写穿更新目标目录集数
func (s *Store) IncrementLocalItemEpisode(mountID int64, title, normalizedKey, remoteDir, status string) error {
	remoteDir = CleanRemotePath(remoteDir)
	now := time.Now().Format(time.RFC3339)
	if status == "" {
		status = "ongoing"
	}
	_, err := s.DB.Exec(`
		INSERT INTO local_items(mount_id, title, normalized_key, remote_path, episode_count, status, last_scanned_at)
		VALUES(?,?,?,?,1,?,?)
		ON CONFLICT(remote_path) DO UPDATE SET
			episode_count = local_items.episode_count + 1,
			status = CASE WHEN excluded.status = 'completed' THEN 'completed' ELSE local_items.status END,
			last_scanned_at = excluded.last_scanned_at
	`, mountID, title, normalizedKey, remoteDir, status, now)
	return err
}

// DeleteLocalItemByPath 删除已搬空或已移除的本地目录记录
func (s *Store) DeleteLocalItemByPath(remotePath string) error {
	remotePath = CleanRemotePath(remotePath)
	_, err := s.DB.Exec(`DELETE FROM local_items WHERE remote_path=?`, remotePath)
	return err
}

// DeleteStaleLocalItemsUnderDir 清理某库存根目录下已不存在的过期目录记录（防止已删/已搬走短剧变成幽灵记录）
func (s *Store) DeleteStaleLocalItemsUnderDir(rootDir string, keepPaths map[string]struct{}) (int, error) {
	cleanRoot := CleanRemotePath(rootDir)
	items, err := s.ListLocalItems()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, it := range items {
		parent := CleanRemotePath(path.Dir(it.RemotePath))
		if parent != cleanRoot {
			continue
		}
		if _, ok := keepPaths[CleanRemotePath(it.RemotePath)]; !ok {
			if err := s.DeleteLocalItemByPath(it.RemotePath); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

func (s *Store) ListLocalItems() ([]config.LocalItem, error) {
	rows, err := s.DB.Query(`SELECT id, mount_id, title, normalized_key, remote_path, episode_count, status, source_drama_id, pinned, blacklisted, last_scanned_at FROM local_items ORDER BY pinned DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []config.LocalItem
	for rows.Next() {
		var it config.LocalItem
		var pin, blk int
		if err := rows.Scan(&it.ID, &it.MountID, &it.Title, &it.NormalizedKey, &it.RemotePath, &it.EpisodeCount, &it.Status, &it.SourceDramaID, &pin, &blk, &it.LastScannedAt); err != nil {
			return nil, err
		}
		it.Pinned = pin == 1
		it.Blacklisted = blk == 1
		out = append(out, it)
	}
	return out, nil
}

func (s *Store) UpdateLocalItemFlags(id int64, pinned, blacklisted bool, sourceDramaID string) error {
	_, err := s.DB.Exec(`UPDATE local_items SET pinned=?, blacklisted=?, source_drama_id=? WHERE id=?`,
		boolToInt(pinned), boolToInt(blacklisted), sourceDramaID, id)
	return err
}

func (s *Store) UpsertCloudDrama(d config.CloudDrama) error {
	if d.UpdatedAt == "" {
		d.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	_, err := s.DB.Exec(`
		INSERT INTO cloud_dramas(drama_id, title, normalized_key, total_episodes, status, cover_url, synopsis, updated_at)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(drama_id) DO UPDATE SET
			title=excluded.title,
			normalized_key=excluded.normalized_key,
			total_episodes=excluded.total_episodes,
			status=excluded.status,
			cover_url=excluded.cover_url,
			synopsis=excluded.synopsis,
			updated_at=excluded.updated_at
	`, d.DramaID, d.Title, d.NormalizedKey, d.TotalEpisodes, d.Status, d.CoverURL, d.Synopsis, d.UpdatedAt)
	return err
}

func (s *Store) ListCloudDramas() ([]config.CloudDrama, error) {
	rows, err := s.DB.Query(`SELECT id, drama_id, title, normalized_key, total_episodes, status, cover_url, synopsis, updated_at FROM cloud_dramas ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []config.CloudDrama
	for rows.Next() {
		var d config.CloudDrama
		if err := rows.Scan(&d.ID, &d.DramaID, &d.Title, &d.NormalizedKey, &d.TotalEpisodes, &d.Status, &d.CoverURL, &d.Synopsis, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// --- Code Metadata Cache (番号查片名+翻译本地缓存) ---

func (s *Store) GetCodeCache(code string) (*config.CodeCacheEntry, error) {
	var e config.CodeCacheEntry
	err := s.DB.QueryRow(`SELECT code, actor_raw, title_raw, actor_zh, title_zh, updated_at FROM code_metadata_cache WHERE code=?`, strings.ToUpper(strings.TrimSpace(code))).
		Scan(&e.Code, &e.ActorRaw, &e.TitleRaw, &e.ActorZH, &e.TitleZH, &e.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (s *Store) SaveCodeCache(e config.CodeCacheEntry) error {
	e.Code = strings.ToUpper(strings.TrimSpace(e.Code))
	if e.UpdatedAt == "" {
		e.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	_, err := s.DB.Exec(`
		INSERT INTO code_metadata_cache(code, actor_raw, title_raw, actor_zh, title_zh, updated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(code) DO UPDATE SET
			actor_raw=excluded.actor_raw,
			title_raw=excluded.title_raw,
			actor_zh=excluded.actor_zh,
			title_zh=excluded.title_zh,
			updated_at=excluded.updated_at
	`, e.Code, e.ActorRaw, e.TitleRaw, e.ActorZH, e.TitleZH, e.UpdatedAt)
	return err
}

// --- Transport Tickets (按优先级 + 昨日先来先做顺序消费) ---

func (s *Store) HasCompletedFingerprint(fp string) bool {
	var state string
	err := s.DB.QueryRow(`SELECT state FROM transport_tickets WHERE fingerprint=?`, fp).Scan(&state)
	return err == nil && (state == "completed" || state == "verified")
}

func (s *Store) HasActiveFingerprint(fp string) bool {
	var state string
	err := s.DB.QueryRow(`SELECT state FROM transport_tickets WHERE fingerprint=?`, fp).Scan(&state)
	return err == nil && (state == "queued" || state == "downloading" || state == "ready" || state == "uploading")
}

func (s *Store) UpsertTicket(t config.TransportTicket) (int64, error) {
	t.UpdatedAt = time.Now().Format(time.RFC3339)
	if t.Priority <= 0 {
		t.Priority = 100
	}
	res, err := s.DB.Exec(`
		INSERT INTO transport_tickets(fingerprint, rule_id, target_mount_id, action_type, priority, title, episode_no, drama_id, source_path, source_url, source_headers, local_file, target_path, expected_size, state, error_message, retry_count, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(fingerprint) DO UPDATE SET
			drama_id=excluded.drama_id,
			source_url=CASE WHEN excluded.source_url<>'' THEN excluded.source_url ELSE transport_tickets.source_url END,
			source_headers=CASE WHEN excluded.source_headers<>'' THEN excluded.source_headers ELSE transport_tickets.source_headers END,
			target_path=excluded.target_path,
			expected_size=CASE WHEN excluded.expected_size>0 THEN excluded.expected_size ELSE transport_tickets.expected_size END,
			updated_at=excluded.updated_at
	`, t.Fingerprint, t.RuleID, t.TargetMountID, t.ActionType, t.Priority, t.Title, t.EpisodeNo, t.DramaID, t.SourcePath, t.SourceURL, t.SourceHeaders, t.LocalFile, t.TargetPath, t.ExpectedSize, t.State, t.ErrorMessage, t.RetryCount, t.UpdatedAt)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateTicketState(id int64, state, localFile, errMsg string, expectedSize int64) error {
	now := time.Now().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE transport_tickets SET state=?, local_file=CASE WHEN ?<>'' THEN ? WHEN ? IN ('completed','quarantined') THEN '' ELSE local_file END, error_message=?, expected_size=CASE WHEN ?>0 THEN ? ELSE expected_size END, updated_at=? WHERE id=?`,
		state, localFile, localFile, state, errMsg, expectedSize, expectedSize, now, id)
	return err
}

func (s *Store) UpdateTicketSource(id int64, sourceURL, sourceHeaders string) error {
	now := time.Now().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE transport_tickets SET source_url=?, source_headers=?, updated_at=? WHERE id=?`,
		sourceURL, sourceHeaders, now, id)
	return err
}

func (s *Store) RetryQuarantinedTicket(id int64) error {
	now := time.Now().Format(time.RFC3339)
	_, err := s.DB.Exec(`UPDATE transport_tickets SET state='queued', error_message='', retry_count=retry_count+1, updated_at=? WHERE id=?`, now, id)
	return err
}

// UpdatePendingTicketsDirPrefix 当短剧目录从 [连载中] 改名为 [已完结] 时，同步修正队列/隔离箱中同剧未完成单的目标路径
func (s *Store) UpdatePendingTicketsDirPrefix(oldDir, newDir string) error {
	oldPrefix := CleanRemotePath(oldDir) + "/"
	newPrefix := CleanRemotePath(newDir) + "/"
	if oldPrefix == newPrefix {
		return nil
	}
	rows, err := s.DB.Query(`SELECT id, target_path FROM transport_tickets WHERE state IN ('queued','ready','quarantined') AND target_path LIKE ?`, oldPrefix+"%")
	if err != nil {
		return err
	}
	type pair struct {
		id  int64
		dst string
	}
	var updates []pair
	for rows.Next() {
		var id int64
		var tp string
		if err := rows.Scan(&id, &tp); err == nil && strings.HasPrefix(tp, oldPrefix) {
			updates = append(updates, pair{id: id, dst: newPrefix + strings.TrimPrefix(tp, oldPrefix)})
		}
	}
	rows.Close()
	now := time.Now().Format(time.RFC3339)
	for _, u := range updates {
		if _, err := s.DB.Exec(`UPDATE transport_tickets SET target_path=?, updated_at=? WHERE id=?`, u.dst, now, u.id); err != nil {
			return err
		}
	}
	return nil
}

// PromotePendingTicketsPriority 把历史未完成的运输单提升为最高优先级（次日优先续传）
func (s *Store) PromotePendingTicketsPriority() error {
	_, err := s.DB.Exec(`UPDATE transport_tickets SET priority=1 WHERE state IN ('queued','ready') AND priority > 1`)
	return err
}

// ResetStuckTickets 恢复因异常崩溃遗留的 downloading/uploading 运输单
func (s *Store) ResetStuckTickets() error {
	_, _ = s.DB.Exec(`UPDATE transport_tickets SET state='queued' WHERE state='downloading'`)
	_, err := s.DB.Exec(`UPDATE transport_tickets SET state='ready' WHERE state='uploading' AND local_file<>''`)
	return err
}

func (s *Store) ListTicketsByStates(states []string, limit int) ([]config.TransportTicket, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows *sql.Rows
	var err error
	if len(states) == 0 {
		rows, err = s.DB.Query(`SELECT id, fingerprint, rule_id, target_mount_id, action_type, priority, title, episode_no, drama_id, source_path, source_url, source_headers, local_file, target_path, expected_size, state, error_message, retry_count, updated_at FROM transport_tickets ORDER BY id DESC LIMIT ?`, limit)
	} else {
		holders := make([]string, len(states))
		args := make([]any, 0, len(states)+1)
		for i, st := range states {
			holders[i] = "?"
			args = append(args, st)
		}
		args = append(args, limit)
		q := `SELECT id, fingerprint, rule_id, target_mount_id, action_type, priority, title, episode_no, drama_id, source_path, source_url, source_headers, local_file, target_path, expected_size, state, error_message, retry_count, updated_at FROM transport_tickets WHERE state IN (` + strings.Join(holders, ",") + `) ORDER BY priority ASC, id ASC LIMIT ?`
		rows, err = s.DB.Query(q, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []config.TransportTicket
	for rows.Next() {
		var t config.TransportTicket
		if err := rows.Scan(&t.ID, &t.Fingerprint, &t.RuleID, &t.TargetMountID, &t.ActionType, &t.Priority, &t.Title, &t.EpisodeNo, &t.DramaID, &t.SourcePath, &t.SourceURL, &t.SourceHeaders, &t.LocalFile, &t.TargetPath, &t.ExpectedSize, &t.State, &t.ErrorMessage, &t.RetryCount, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// --- Daily Quota Ledger ---

func (s *Store) RecordQuotaUsage(dateStr string, mountID int64, bytesWritten int64, isVideo bool, actionType string) error {
	v, a, u, m, n := 0, 0, 0, 0, 0
	if isVideo {
		v = 1
	} else {
		a = 1
	}
	switch actionType {
	case "update":
		u = 1
	case "move":
		m = 1
	case "new":
		n = 1
	}
	_, err := s.DB.Exec(`
		INSERT INTO daily_quota_stats(date_str, target_mount_id, bytes_written, video_files, aux_files, update_count, move_count, new_count)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(date_str, target_mount_id) DO UPDATE SET
			bytes_written = bytes_written + excluded.bytes_written,
			video_files = video_files + excluded.video_files,
			aux_files = aux_files + excluded.aux_files,
			update_count = update_count + excluded.update_count,
			move_count = move_count + excluded.move_count,
			new_count = new_count + excluded.new_count
	`, dateStr, mountID, bytesWritten, v, a, u, m, n)
	return err
}

func (s *Store) GetDailyQuota(dateStr string, mountID int64) (config.DailyQuotaStat, error) {
	st := config.DailyQuotaStat{DateStr: dateStr, TargetMountID: mountID}
	err := s.DB.QueryRow(`SELECT bytes_written, video_files, aux_files, update_count, move_count, new_count FROM daily_quota_stats WHERE date_str=? AND target_mount_id=?`, dateStr, mountID).
		Scan(&st.BytesWritten, &st.VideoFiles, &st.AuxFiles, &st.UpdateCount, &st.MoveCount, &st.NewCount)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	return st, err
}

// RecordRuleQuotaUsage 持久化记录单个编排步骤当日已用集数与体积（重启/多轮运行不归零）
func (s *Store) RecordRuleQuotaUsage(dateStr string, ruleID int64, bytesWritten int64) error {
	if ruleID <= 0 {
		return nil
	}
	_, err := s.DB.Exec(`
		INSERT INTO daily_rule_stats(date_str, rule_id, bytes_written, files_count)
		VALUES(?,?,?,1)
		ON CONFLICT(date_str, rule_id) DO UPDATE SET
			bytes_written = bytes_written + excluded.bytes_written,
			files_count = files_count + 1
	`, dateStr, ruleID, bytesWritten)
	return err
}

// GetRuleDailyQuota 读取单个编排步骤当日累计已用集数与体积
func (s *Store) GetRuleDailyQuota(dateStr string, ruleID int64) (files int, bytes int64, err error) {
	if ruleID <= 0 {
		return 0, 0, nil
	}
	err = s.DB.QueryRow(`SELECT files_count, bytes_written FROM daily_rule_stats WHERE date_str=? AND rule_id=?`, dateStr, ruleID).
		Scan(&files, &bytes)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return files, bytes, err
}

func (s *Store) ListDailyStats(days int) ([]config.DailyQuotaStat, error) {
	if days <= 0 {
		days = 14
	}
	rows, err := s.DB.Query(`
		SELECT d.date_str, d.target_mount_id, COALESCE(m.name, '默认盘'), d.bytes_written, d.video_files, d.aux_files, d.update_count, d.move_count, d.new_count
		FROM daily_quota_stats d
		LEFT JOIN storage_mounts m ON m.id = d.target_mount_id
		ORDER BY d.date_str DESC, d.target_mount_id ASC
		LIMIT ?
	`, days*10)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []config.DailyQuotaStat
	for rows.Next() {
		var st config.DailyQuotaStat
		if err := rows.Scan(&st.DateStr, &st.TargetMountID, &st.MountName, &st.BytesWritten, &st.VideoFiles, &st.AuxFiles, &st.UpdateCount, &st.MoveCount, &st.NewCount); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// --- Logs ---

func (s *Store) AddLog(level, category, msg string) (config.LogEntry, error) {
	masked := s.Secret.Mask(msg)
	now := time.Now().Format("2006-01-02 15:04:05")
	res, err := s.DB.Exec(`INSERT INTO app_logs(level, category, message, created_at) VALUES(?,?,?,?)`, level, category, masked, now)
	if err != nil {
		return config.LogEntry{}, err
	}
	id, _ := res.LastInsertId()
	if id%100 == 0 {
		_, _ = s.DB.Exec(`DELETE FROM app_logs WHERE id < ?`, id-2000)
	}
	return config.LogEntry{ID: id, Level: level, Category: category, Message: masked, CreatedAt: now}, nil
}

func (s *Store) ListLogs(limit int) ([]config.LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.DB.Query(`SELECT id, level, category, message, created_at FROM app_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []config.LogEntry
	for rows.Next() {
		var e config.LogEntry
		if err := rows.Scan(&e.ID, &e.Level, &e.Category, &e.Message, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}
