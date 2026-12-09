package engine

import (
	"context"
	"path/filepath"
	"time"
)

type Scheduler struct {
	Engine  *Engine
	DataDir string

	lastCloudRefresh time.Time
	lastPulseSync    time.Time
	lastMainSyncDay  string
	lastDigestDay    string
	lastFullAudit    time.Time
}

func NewScheduler(eng *Engine, dataDir string) *Scheduler {
	now := time.Now()
	return &Scheduler{
		Engine:           eng,
		DataDir:          dataDir,
		lastCloudRefresh: now,
		lastPulseSync:    now,
		lastFullAudit:    now,
	}
}

func (s *Scheduler) Start(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s *Scheduler) tick(ctx context.Context) {
	cfg, err := s.Engine.Store.LoadSettings()
	if err != nil {
		return
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	now := time.Now().In(loc)
	today := now.Format("2006-01-02")
	hhmm := now.Format("15:04")

	// 1. 轻量快速刷新云端清单 B（仅前 5 页，且同步前端进度条）
	if cfg.EnableCloudRefresh && cfg.CloudRefreshMins > 0 {
		if time.Since(s.lastCloudRefresh) >= time.Duration(cfg.CloudRefreshMins)*time.Minute {
			s.lastCloudRefresh = time.Now()
			if cfg.DramaPrimaryURL != "" {
				_ = s.Engine.StartCloudRefresh(false)
			}
		}
	}

	// 2. 定点主同步
	if cfg.EnableMainSync && cfg.MainSyncTime == hhmm && s.lastMainSyncDay != today {
		s.lastMainSyncDay = today
		s.Engine.Log("INFO", "定时", "到达主同步计划时间 (%s)，自动启动同步流水线", hhmm)
		_ = s.Engine.StartSync()
	}

	// 3. 白天分时段脉冲写入（08:00 - 22:00）
	if cfg.EnablePulseSync && cfg.PulseIntervalMins > 0 && now.Hour() >= 8 && now.Hour() <= 22 {
		if time.Since(s.lastPulseSync) >= time.Duration(cfg.PulseIntervalMins)*time.Minute {
			s.lastPulseSync = time.Now()
			_ = s.Engine.StartSync()
		}
	}

	// 4. 低频全盘校准（同步前端进度条）
	if cfg.EnableFullAudit && cfg.FullAuditDays > 0 {
		if time.Since(s.lastFullAudit) >= time.Duration(cfg.FullAuditDays)*24*time.Hour {
			s.lastFullAudit = time.Now()
			_ = s.Engine.StartLocalScan(true)
		}
	}

	// 5. 每日战报邮件汇总 + 数据库快照备份（严格遵守邮件总开关）
	if cfg.MailDigestTime == hhmm && s.lastDigestDay != today {
		s.lastDigestDay = today
		go func() {
			_, _ = s.Engine.Store.BackupSnapshot(filepath.Join(s.DataDir, "backups"))
			if !cfg.MailEnabled || cfg.SMTPHost == "" || cfg.SMTPUser == "" || cfg.SMTPPass == "" {
				return
			}
			stats, _ := s.Engine.Store.ListDailyStats(1)
			quar, _ := s.Engine.Store.ListTicketsByStates([]string{"quarantined"}, 500)
			html := s.Engine.Notifier.RenderDailyHTML(today, stats, len(quar))
			if err := s.Engine.Notifier.SendMail(cfg, "OpenList Helper 每日战报 · "+today, html); err != nil {
				s.Engine.Log("ERROR", "通知", "每日战报邮件发送失败：%v", err)
			} else {
				s.Engine.Log("INFO", "通知", "每日战报邮件已发送至 %s", cfg.MailTo)
			}
		}()
	}
}
