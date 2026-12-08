package config

type SystemSettings struct {
	// OpenList 连接配置（默认同机内网直连，优先使用网址 + Token）
	OpenListURL      string `json:"openlist_url"`
	OpenListUsername string `json:"openlist_username"`
	OpenListPassword string `json:"openlist_password"`
	OpenListToken    string `json:"openlist_token"`

	// 短剧源站配置（保留完整高级配置能力）
	DramaPrimaryURL      string `json:"drama_primary_url"`
	DramaBackupURL       string `json:"drama_backup_url"`
	DramaAccessCode      string `json:"drama_access_code"`
	DramaQuality         string `json:"drama_quality"`
	DramaProxyURL        string `json:"drama_proxy_url"`
	DramaCoverKey        string `json:"drama_cover_key"`
	DramaListEndpoint    string `json:"drama_list_endpoint"`
	DramaDetailEndpoint  string `json:"drama_detail_endpoint"`
	DramaPlayEndpoint    string `json:"drama_play_endpoint"`
	DramaStreamQuality   string `json:"drama_stream_quality"`    // 优先播放流：main / hevc / preview
	DramaCatalogMaxPages int    `json:"drama_catalog_max_pages"` // 目录最多拉取页数

	// 多目录整合总库存清单（为空时自动回退扫描已启用的网盘挂载目录）
	InventoryDirs []string `json:"inventory_dirs"`

	// 蓄水池与本地资源保护
	PoolPrefetchCount     int     `json:"pool_prefetch_count"`      // 限量预取集数，默认 2
	MinFreeDiskMB         int     `json:"min_free_disk_mb"`         // 磁盘保命红线，默认 2048 MB
	MaxCacheGB            float64 `json:"max_cache_gb"`             // 临时缓存目录最大占用上限 GB，默认 5
	StreamMoveThresholdMB int     `json:"stream_move_threshold_mb"` // 跨盘搬家单文件超过此体积(MB)自动走零落盘流式直传，默认 1024
	FFmpegThreads         int     `json:"ffmpeg_threads"`           // ffmpeg 线程数，默认 1

	// 编排顺序与配额策略
	ModuleOrder        []string `json:"module_order"`          // 兼容旧版：["update", "move", "new"]
	NewDramaReservePct int      `json:"new_drama_reserve_pct"` // 新剧每日保底比例 %（0 表示不限）
	Timezone           string   `json:"timezone"`              // 默认 Asia/Shanghai

	// 分层定时计划
	EnableCloudRefresh bool   `json:"enable_cloud_refresh"`
	CloudRefreshMins   int    `json:"cloud_refresh_mins"`
	EnableMainSync     bool   `json:"enable_main_sync"`
	MainSyncTime       string `json:"main_sync_time"`    // 例如 "09:30"
	EnablePulseSync    bool   `json:"enable_pulse_sync"` // 白天分时段脉冲写入
	PulseIntervalMins  int    `json:"pulse_interval_mins"`
	EnableFullAudit    bool   `json:"enable_full_audit"`
	FullAuditDays      int    `json:"full_audit_days"`

	// 番号查片名与中文翻译配置
	CodeLookupProvider string `json:"code_lookup_provider"` // metatube | custom
	CodeLookupURL      string `json:"code_lookup_url"`
	CodeLookupToken    string `json:"code_lookup_token"`
	TranslateProvider  string `json:"translate_provider"` // free_google | openai | deepl
	TranslateBaseURL   string `json:"translate_base_url"`
	TranslateAPIKey    string `json:"translate_api_key"`
	TranslateModel     string `json:"translate_model"`

	// 通知设置（任务完成 / 限额暂停 / 异常失败均可自动发邮件）
	MailEnabled      bool   `json:"mail_enabled"`
	MailOnDone       bool   `json:"mail_on_done"`
	MailOnLimit      bool   `json:"mail_on_limit"`
	MailOnFail       bool   `json:"mail_on_fail"`
	MailProvider     string `json:"mail_provider"` // qq / 163 / gmail / custom
	SMTPHost         string `json:"smtp_host"`
	SMTPPort         int    `json:"smtp_port"`
	SMTPUser         string `json:"smtp_user"`
	SMTPPass         string `json:"smtp_pass"`
	MailTo           string `json:"mail_to"`
	MailDigestTime   string `json:"mail_digest_time"` // 例如 "22:30"
	TelegramBotToken string `json:"telegram_bot_token"`
	TelegramChatID   string `json:"telegram_chat_id"`
	WebhookURL       string `json:"webhook_url"`
}

func DefaultSettings() SystemSettings {
	return SystemSettings{
		OpenListURL:           "http://127.0.0.1:5244",
		DramaQuality:          "1080p",
		DramaStreamQuality:    "main",
		DramaCatalogMaxPages:  500,
		PoolPrefetchCount:     2,
		MinFreeDiskMB:         2048,
		MaxCacheGB:            5,
		StreamMoveThresholdMB: 1024,
		FFmpegThreads:         1,
		ModuleOrder:           []string{"update", "move", "new"},
		NewDramaReservePct:    0,
		Timezone:              "Asia/Shanghai",
		EnableCloudRefresh:    false,
		CloudRefreshMins:      60,
		EnableMainSync:        true,
		MainSyncTime:          "09:30",
		EnablePulseSync:       false,
		PulseIntervalMins:     120,
		EnableFullAudit:       true,
		FullAuditDays:         7,
		CodeLookupProvider:    "metatube",
		TranslateProvider:     "free_google",
		TranslateModel:        "deepseek-chat",
		MailEnabled:           false,
		MailOnDone:            true,
		MailOnLimit:           true,
		MailOnFail:            true,
		MailProvider:          "qq",
		SMTPHost:              "smtp.qq.com",
		SMTPPort:              465,
		MailDigestTime:        "22:30",
	}
}

type StorageMount struct {
	ID              int64   `json:"id"`
	Name            string  `json:"name"`
	RootPath        string  `json:"root_path"`
	Role            string  `json:"role"` // target_archive | source_migrate | readonly_dedup
	DailyMaxGB      float64 `json:"daily_max_gb"`
	DailyMaxFiles   int     `json:"daily_max_files"`
	MinPauseSec     int     `json:"min_pause_sec"`
	MaxPauseSec     int     `json:"max_pause_sec"`
	CooldownHours   int     `json:"cooldown_hours"`
	CooldownUntil   string  `json:"cooldown_until"`
	CooldownReason  string  `json:"cooldown_reason"`
	ConsecutiveFail int     `json:"consecutive_fail"`
	Enabled         bool    `json:"enabled"`
}

type NamingProfile struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Mode            string `json:"mode"` // raw | drama | code | custom
	StripRegex      string `json:"strip_regex"`
	ExtractRegex    string `json:"extract_regex"`
	ConvertToSimple bool   `json:"convert_to_simple"`
	LookupEndpoint  string `json:"lookup_endpoint"`
	LookupAPIKey    string `json:"lookup_api_key"`
	FolderTemplate  string `json:"folder_template"`
	FileTemplate    string `json:"file_template"`
	GenerateReadme  bool   `json:"generate_readme"`
	FallbackPolicy  string `json:"fallback_policy"` // keep_raw | tag_review
	Description     string `json:"description"`
}

type SyncRule struct {
	ID               int64   `json:"id"`
	Name             string  `json:"name"`
	TaskType         string  `json:"task_type"` // drama_update | drama_new | drama_track | move | rename_code
	StepOrder        int     `json:"step_order"`
	SourcePath       string  `json:"source_path"`
	TargetMountID    int64   `json:"target_mount_id"`
	TargetPath       string  `json:"target_path"`
	NamingProfileID  int64   `json:"naming_profile_id"`
	CleanPolicy      string  `json:"clean_policy"` // trash | delete | keep
	TrashPath        string  `json:"trash_path"`
	IncludeExts      string  `json:"include_exts"`
	MinSizeMB        int     `json:"min_size_mb"`
	Recursive        bool    `json:"recursive"`
	EnableCodeRename bool    `json:"enable_code_rename"`
	MaxDailyGB       float64 `json:"max_daily_gb"`
	MaxDailyFiles    int     `json:"max_daily_files"`
	Enabled          bool    `json:"enabled"`
}

type LocalItem struct {
	ID            int64  `json:"id"`
	MountID       int64  `json:"mount_id"`
	Title         string `json:"title"`
	NormalizedKey string `json:"normalized_key"`
	RemotePath    string `json:"remote_path"`
	EpisodeCount  int    `json:"episode_count"`
	Status        string `json:"status"` // ongoing | completed
	SourceDramaID string `json:"source_drama_id"`
	Pinned        bool   `json:"pinned"`
	Blacklisted   bool   `json:"blacklisted"`
	LastScannedAt string `json:"last_scanned_at"`
}

type CloudDrama struct {
	ID            int64  `json:"id"`
	DramaID       string `json:"drama_id"`
	Title         string `json:"title"`
	NormalizedKey string `json:"normalized_key"`
	TotalEpisodes int    `json:"total_episodes"`
	Status        string `json:"status"` // ongoing | completed
	CoverURL      string `json:"cover_url"`
	Synopsis      string `json:"synopsis"`
	UpdatedAt     string `json:"updated_at"`
}

type TransportTicket struct {
	ID            int64  `json:"id"`
	Fingerprint   string `json:"fingerprint"`
	RuleID        int64  `json:"rule_id"`
	TargetMountID int64  `json:"target_mount_id"`
	ActionType    string `json:"action_type"` // update | move | new
	Priority      int    `json:"priority"`
	Title         string `json:"title"`
	EpisodeNo     int    `json:"episode_no"`
	DramaID       string `json:"drama_id"`
	SourcePath    string `json:"source_path"`
	SourceURL     string `json:"source_url"`
	SourceHeaders string `json:"source_headers"`
	LocalFile     string `json:"local_file"`
	TargetPath    string `json:"target_path"`
	ExpectedSize  int64  `json:"expected_size"`
	State         string `json:"state"` // queued | downloading | ready | uploading | verified | completed | quarantined
	ErrorMessage  string `json:"error_message"`
	RetryCount    int    `json:"retry_count"`
	UpdatedAt     string `json:"updated_at"`
}

type CodeCacheEntry struct {
	Code      string `json:"code"`
	ActorRaw  string `json:"actor_raw"`
	TitleRaw  string `json:"title_raw"`
	ActorZH   string `json:"actor_zh"`
	TitleZH   string `json:"title_zh"`
	UpdatedAt string `json:"updated_at"`
}

type DailyQuotaStat struct {
	DateStr       string `json:"date_str"`
	TargetMountID int64  `json:"target_mount_id"`
	MountName     string `json:"mount_name"`
	BytesWritten  int64  `json:"bytes_written"`
	VideoFiles    int    `json:"video_files"`
	AuxFiles      int    `json:"aux_files"`
	UpdateCount   int    `json:"update_count"`
	MoveCount     int    `json:"move_count"`
	NewCount      int    `json:"new_count"`
}

type LogEntry struct {
	ID        int64  `json:"id"`
	Level     string `json:"level"`
	Category  string `json:"category"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}
