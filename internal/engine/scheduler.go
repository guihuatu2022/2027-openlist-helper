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
	return &Scheduler{Engine: eng, DataDir: dataDir}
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

	// 1. 高频轻量刷新云端清单 B
	if cfg.EnableCloudRefresh && cfg.CloudRefreshMins > 0 {
		if time.Since(s.lastCloudRefresh) >= time.Duration(cfg.CloudRefreshMins)*time.Minute {
			s.lastCloudRefresh = time.Now()
			if cfg.DramaPrimaryURL != "" {
				go func() {
					if n, err := RefreshCloudCatalog(ctx, s.Engine.Store, cfg); err == nil {
						s.Engine.Log("INFO", "定时", "自动刷新云端短剧清单完成（共 %d 部）", n)
					}
				}()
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

	// 4. 低频全盘校准
	if cfg.EnableFullAudit && cfg.FullAuditDays > 0 {
		if time.Since(s.lastFullAudit) >= time.Duration(cfg.FullAuditDays)*24*time.Hour {
			s.lastFullAudit = time.Now()
			go func() {
				if n, err := ScanLocalMounts(ctx, s.Engine.Store, s.Engine.OpenList, true); err == nil {
					s.Engine.Log("INFO", "定时", "低频全盘校准完成，核对目录 %d 个", n)
				}
			}()
		}
	}

	// 5. 每日战报邮件汇总 + 数据库快照备份
	if cfg.MailDigestTime == hhmm && s.lastDigestDay != today {
		s.lastDigestDay = today
		go func() {
			_, _ = s.Engine.Store.BackupSnapshot(filepath.Join(s.DataDir, "backups"))
			stats, _ := s.Engine.Store.ListDailyStats(1)
			quar, _ := s.Engine.Store.ListTicketsByStates([]string{"quarantined"}, 500)
			html := s.Engine.Notifier.RenderDailyHTML(today, stats, len(quar))
			if cfg.SMTPHost != "" && cfg.SMTPUser != "" && cfg.SMTPPass != "" {
				if err := s.Engine.Notifier.SendMail(cfg, "OpenList Helper 每日战报 · "+today, html); err != nil {
					s.Engine.Log("ERROR", "通知", "每日战报邮件发送失败：%v", err)
				} else {
					s.Engine.Log("INFO", "通知", "每日战报邮件已发送至 %s", cfg.MailTo)
				}
			}
		}()
	}
}
