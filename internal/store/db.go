package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	_ "modernc.org/sqlite"
)

type Store struct {
	DB     *sql.DB
	Secret *config.SecretBox
	DBPath string
}

func Open(dataDir string, secret *config.SecretBox) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "helper.db")
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 单连接池彻底避免 SQLite 并发写锁争用
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{DB: db, Secret: secret, DBPath: dbPath}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.seedDefaults(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS kv_settings (
	key TEXT PRIMARY KEY,
	val TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS admin_users (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	failed_attempts INTEGER NOT NULL DEFAULT 0,
	locked_until TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS storage_mounts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	root_path TEXT NOT NULL UNIQUE,
	role TEXT NOT NULL DEFAULT 'target_archive',
	daily_max_gb REAL NOT NULL DEFAULT 15.0,
	daily_max_files INTEGER NOT NULL DEFAULT 200,
	min_pause_sec INTEGER NOT NULL DEFAULT 8,
	max_pause_sec INTEGER NOT NULL DEFAULT 20,
	cooldown_hours INTEGER NOT NULL DEFAULT 24,
	cooldown_until TEXT NOT NULL DEFAULT '',
	cooldown_reason TEXT NOT NULL DEFAULT '',
	consecutive_fail INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS naming_profiles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	mode TEXT NOT NULL DEFAULT 'raw',
	strip_regex TEXT NOT NULL DEFAULT '',
	extract_regex TEXT NOT NULL DEFAULT '',
	convert_to_simple INTEGER NOT NULL DEFAULT 1,
	lookup_endpoint TEXT NOT NULL DEFAULT '',
	lookup_api_key TEXT NOT NULL DEFAULT '',
	folder_template TEXT NOT NULL DEFAULT '',
	file_template TEXT NOT NULL DEFAULT '',
	generate_readme INTEGER NOT NULL DEFAULT 0,
	fallback_policy TEXT NOT NULL DEFAULT 'keep_raw',
	description TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS sync_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	task_type TEXT NOT NULL DEFAULT 'move',
	step_order INTEGER NOT NULL DEFAULT 0,
	source_path TEXT NOT NULL,
	target_mount_id INTEGER NOT NULL DEFAULT 0,
	target_path TEXT NOT NULL,
	naming_profile_id INTEGER NOT NULL DEFAULT 1,
	clean_policy TEXT NOT NULL DEFAULT 'trash',
	trash_path TEXT NOT NULL DEFAULT '/_trash_moved',
	include_exts TEXT NOT NULL DEFAULT '',
	min_size_mb INTEGER NOT NULL DEFAULT 0,
	recursive INTEGER NOT NULL DEFAULT 1,
	enable_code_rename INTEGER NOT NULL DEFAULT 0,
	max_daily_gb REAL NOT NULL DEFAULT 0,
	max_daily_files INTEGER NOT NULL DEFAULT 0,
	enabled INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS local_items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	mount_id INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL,
	normalized_key TEXT NOT NULL,
	remote_path TEXT NOT NULL UNIQUE,
	episode_count INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'ongoing',
	source_drama_id TEXT NOT NULL DEFAULT '',
	pinned INTEGER NOT NULL DEFAULT 0,
	blacklisted INTEGER NOT NULL DEFAULT 0,
	last_scanned_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS cloud_dramas (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	drama_id TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	normalized_key TEXT NOT NULL,
	total_episodes INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'ongoing',
	cover_url TEXT NOT NULL DEFAULT '',
	synopsis TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS transport_tickets (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	fingerprint TEXT NOT NULL UNIQUE,
	rule_id INTEGER NOT NULL DEFAULT 0,
	target_mount_id INTEGER NOT NULL DEFAULT 0,
	action_type TEXT NOT NULL DEFAULT 'move',
	priority INTEGER NOT NULL DEFAULT 100,
	title TEXT NOT NULL DEFAULT '',
	episode_no INTEGER NOT NULL DEFAULT 0,
	drama_id TEXT NOT NULL DEFAULT '',
	source_path TEXT NOT NULL DEFAULT '',
	source_url TEXT NOT NULL DEFAULT '',
	source_headers TEXT NOT NULL DEFAULT '',
	local_file TEXT NOT NULL DEFAULT '',
	target_path TEXT NOT NULL DEFAULT '',
	expected_size INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'queued',
	error_message TEXT NOT NULL DEFAULT '',
	retry_count INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS code_metadata_cache (
	code TEXT PRIMARY KEY,
	actor_raw TEXT NOT NULL DEFAULT '',
	title_raw TEXT NOT NULL DEFAULT '',
	actor_zh TEXT NOT NULL DEFAULT '',
	title_zh TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS daily_quota_stats (
	date_str TEXT NOT NULL,
	target_mount_id INTEGER NOT NULL,
	bytes_written INTEGER NOT NULL DEFAULT 0,
	video_files INTEGER NOT NULL DEFAULT 0,
	aux_files INTEGER NOT NULL DEFAULT 0,
	update_count INTEGER NOT NULL DEFAULT 0,
	move_count INTEGER NOT NULL DEFAULT 0,
	new_count INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (date_str, target_mount_id)
);

CREATE TABLE IF NOT EXISTS daily_rule_stats (
	date_str TEXT NOT NULL,
	rule_id INTEGER NOT NULL,
	bytes_written INTEGER NOT NULL DEFAULT 0,
	files_count INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (date_str, rule_id)
);

CREATE TABLE IF NOT EXISTS app_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	level TEXT NOT NULL,
	category TEXT NOT NULL,
	message TEXT NOT NULL,
	created_at TEXT NOT NULL
);
`
	if _, err := s.DB.Exec(schema); err != nil {
		return err
	}
	// 为老版本数据库平滑补齐新增列
	migrations := []struct{ table, column, ddl string }{
		{"transport_tickets", "drama_id", "TEXT NOT NULL DEFAULT ''"},
		{"transport_tickets", "source_headers", "TEXT NOT NULL DEFAULT ''"},
		{"transport_tickets", "priority", "INTEGER NOT NULL DEFAULT 100"},
		{"sync_rules", "step_order", "INTEGER NOT NULL DEFAULT 0"},
		{"sync_rules", "recursive", "INTEGER NOT NULL DEFAULT 1"},
		{"sync_rules", "enable_code_rename", "INTEGER NOT NULL DEFAULT 0"},
		{"sync_rules", "max_daily_gb", "REAL NOT NULL DEFAULT 0"},
		{"sync_rules", "max_daily_files", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, m := range migrations {
		if err := s.ensureColumn(m.table, m.column, m.ddl); err != nil {
			return err
		}
	}
	return nil
}

// ensureColumn 检查列是否存在，不存在则 ALTER TABLE 补齐
func (s *Store) ensureColumn(table, column, ddl string) error {
	rows, err := s.DB.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = s.DB.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, ddl))
	return err
}

func (s *Store) seedDefaults() error {
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM admin_users`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		h := HashPasswordPBKDF2("admin123")
		if _, err := s.DB.Exec(`INSERT INTO admin_users(username, password_hash) VALUES(?, ?)`, "admin", h); err != nil {
			return err
		}
	}

	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM naming_profiles`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		presets := []config.NamingProfile{
			{
				Name:           "原样不动 (通用搬家)",
				Mode:           "raw",
				FallbackPolicy: "keep_raw",
				Description:    "保持原有目录结构与文件名，仅做去重和防封搬运。",
			},
			{
				Name:            "短剧标准套餐",
				Mode:            "drama",
				StripRegex:      `(?i)(\[.*?\]|【.*?】|1080p|720p|4k|完结|全集|连载中|更新至\d+集?)`,
				ExtractRegex:    `(?:第|EP|E|_)(\d{1,4})(?:集|话|\.)?`,
				ConvertToSimple: true,
				FolderTemplate:  `{title} [{status}]`,
				FileTemplate:    `第{ep:03d}集.mp4`,
				GenerateReadme:  true,
				FallbackPolicy:  "keep_raw",
				Description:     "文件夹命名为「剧名【连载中】/【已完结】」，反查自动去备注，并生成简介 README.md。",
			},
			{
				Name:           "番号中文更名套餐",
				Mode:           "code",
				StripRegex:     `(?i)(https?://\S+|[a-z0-9-]+\.(com|net|org|xyz|cc)@?|hhd800\.com@?)`,
				ExtractRegex:   `(?i)([A-Z]{2,6}-?\d{2,5})`,
				FolderTemplate: ``,
				FileTemplate:   `【{code}】【{actor}】【{title}】`,
				FallbackPolicy: "keep_raw",
				Description:    "提取番号查主演与片名并译成中文，改为【番号】【主演】【片名】；未提取到番号则保持原名不动。",
			},
		}
		for _, p := range presets {
			_, _ = s.SaveNamingProfile(p)
		}
	}
	return nil
}

// HashPassword 计算旧版口令摘要，仅用于兼容历史数据
func HashPassword(username, password string) string {
	sum := sha256.Sum256([]byte("olh:v1:" + username + ":" + password))
	return hex.EncodeToString(sum[:])
}

// BackupSnapshot 使用 VACUUM INTO 生成一致性快照，并保留最近 7 天
func (s *Store) BackupSnapshot(backupDir string) (string, error) {
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return "", err
	}
	name := fmt.Sprintf("helper-%s.db", time.Now().Format("20060102-150405"))
	dst := filepath.Join(backupDir, name)
	escaped := strings.ReplaceAll(dst, "'", "''")
	if _, err := s.DB.Exec(fmt.Sprintf(`VACUUM INTO '%s'`, escaped)); err != nil {
		return "", err
	}
	s.pruneBackups(backupDir, 7*24*time.Hour)
	return dst, nil
}

func (s *Store) pruneBackups(backupDir string, keep time.Duration) {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-keep)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.Remove(filepath.Join(backupDir, e.Name()))
	}
}
