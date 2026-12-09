package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/media"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
	"github.com/guihuatu2022/2027-openlist-helper/internal/notify"
	"github.com/guihuatu2022/2027-openlist-helper/internal/openlist"
	"github.com/guihuatu2022/2027-openlist-helper/internal/source"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

const streamDirectSentinel = "stream://direct"

// ticketDisplayName 生成带「动作 + 剧名/目录名 + 集数/文件名」的清晰日志展示名（兼容历史已入队的旧运输单）
func ticketDisplayName(t config.TransportTicket) string {
	action := ""
	switch t.ActionType {
	case "move":
		action = "搬运"
	case "update":
		action = "追更"
	case "new":
		action = "补新"
	}
	name := strings.TrimSpace(t.Title)
	if name == "" && t.TargetPath != "" {
		name = path.Base(t.TargetPath)
	}
	refPath := t.TargetPath
	if refPath == "" {
		refPath = t.SourcePath
	}
	if refPath != "" {
		parent := path.Base(path.Dir(store.CleanRemotePath(refPath)))
		cleanedParent := naming.CleanDramaTitle(parent)
		if cleanedParent == "" {
			cleanedParent = parent
		}
		if cleanedParent != "" && cleanedParent != "/" && cleanedParent != "." &&
			!strings.Contains(name, cleanedParent) && !strings.Contains(name, parent) {
			name = cleanedParent + " / " + name
		}
	}
	if action != "" {
		return action + "·" + name
	}
	return name
}

type RuntimeStatus struct {
	Running          bool    `json:"running"`
	Stopping         bool    `json:"stopping"`
	CurrentDownload  string  `json:"current_download"`
	CurrentUpload    string  `json:"current_upload"`
	PoolBuffered     int     `json:"pool_buffered"`
	PoolLimit        int     `json:"pool_limit"`
	CacheUsedMB      int64   `json:"cache_used_mb"`
	MaxCacheGB       float64 `json:"max_cache_gb"`
	FreeDiskMB       int64   `json:"free_disk_mb"`
	MinFreeDiskMB    int     `json:"min_free_disk_mb"`
	PendingCarryover int     `json:"pending_carryover"`
	PendingToday     int     `json:"pending_today"`
	LastRunAt        string  `json:"last_run_at"`
}

type runTracker struct {
	mu             sync.Mutex
	completedInRun int
	failedInRun    int
	lastFailReason string
	pausedMounts   map[int64]string // mountID -> pause reason
	pausedRules    map[int64]string // ruleID -> step quota pause reason
}

func newRunTracker() *runTracker {
	return &runTracker{
		pausedMounts: make(map[int64]string),
		pausedRules:  make(map[int64]string),
	}
}

func (rt *runTracker) markRulePaused(ruleID int64, name, reason string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if _, exists := rt.pausedRules[ruleID]; !exists {
		rt.pausedRules[ruleID] = fmt.Sprintf("[%s] %s", name, reason)
	}
}

func (rt *runTracker) isRulePaused(ruleID int64) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	_, ok := rt.pausedRules[ruleID]
	return ok
}

func (rt *runTracker) markMountPaused(mountID int64, name, reason string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if _, exists := rt.pausedMounts[mountID]; !exists {
		rt.pausedMounts[mountID] = fmt.Sprintf("[%s] %s", name, reason)
	}
}

func (rt *runTracker) isMountPaused(mountID int64) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	_, ok := rt.pausedMounts[mountID]
	return ok
}

func (rt *runTracker) incCompleted() {
	rt.mu.Lock()
	rt.completedInRun++
	rt.mu.Unlock()
}

func (rt *runTracker) incFailed(reason string) {
	rt.mu.Lock()
	rt.failedInRun++
	if reason != "" {
		rt.lastFailReason = reason
	}
	rt.mu.Unlock()
}

type Engine struct {
	Store    *store.Store
	OpenList *openlist.Client
	Notifier *notify.Notifier
	CacheDir string

	mu            sync.RWMutex
	status        RuntimeStatus
	cloudTask     RefreshProgress
	localTask     RefreshProgress
	lastRunReport *notify.RunReportSummary
	cancelFunc    context.CancelFunc
	dramaLocks    sync.Map
	logSubs       map[chan config.LogEntry]struct{}
	logSubMu      sync.RWMutex
	runWG         sync.WaitGroup
}

func NewEngine(st *store.Store, ol *openlist.Client, nt *notify.Notifier, cacheDir string) *Engine {
	_ = os.MkdirAll(cacheDir, 0755)
	return &Engine{
		Store:    st,
		OpenList: ol,
		Notifier: nt,
		CacheDir: cacheDir,
		logSubs:  make(map[chan config.LogEntry]struct{}),
	}
}

func (e *Engine) LastRunReport() *notify.RunReportSummary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.lastRunReport == nil {
		return nil
	}
	cp := *e.lastRunReport
	return &cp
}

func (e *Engine) SubscribeLogs() chan config.LogEntry {
	ch := make(chan config.LogEntry, 32)
	e.logSubMu.Lock()
	e.logSubs[ch] = struct{}{}
	e.logSubMu.Unlock()
	return ch
}

func (e *Engine) UnsubscribeLogs(ch chan config.LogEntry) {
	e.logSubMu.Lock()
	delete(e.logSubs, ch)
	e.logSubMu.Unlock()
	close(ch)
}

func (e *Engine) Log(level, category, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	entry, err := e.Store.AddLog(level, category, msg)
	if err != nil {
		log.Printf("[%s][%s] %s", level, category, msg)
		return
	}
	log.Printf("[%s][%s] %s", level, category, entry.Message)
	e.logSubMu.RLock()
	for ch := range e.logSubs {
		select {
		case ch <- entry:
		default:
		}
	}
	e.logSubMu.RUnlock()
}

func (e *Engine) cacheDirSizeBytes() int64 {
	var total int64
	entries, err := os.ReadDir(e.CacheDir)
	if err != nil {
		return 0
	}
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		if info, err := en.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}

func (e *Engine) Status() RuntimeStatus {
	e.mu.RLock()
	st := e.status
	e.mu.RUnlock()
	if freeMB, err := media.FreeDiskMB(e.CacheDir); err == nil {
		st.FreeDiskMB = freeMB
	}
	st.CacheUsedMB = e.cacheDirSizeBytes() / (1024 * 1024)
	cfg, _ := e.Store.LoadSettings()
	st.PoolLimit = cfg.PoolPrefetchCount
	st.MinFreeDiskMB = cfg.MinFreeDiskMB
	st.MaxCacheGB = cfg.MaxCacheGB
	if ready, err := e.Store.ListTicketsByStates([]string{"ready"}, 100); err == nil {
		st.PoolBuffered = len(ready)
	}
	if pending, err := e.Store.ListTicketsByStates([]string{"queued", "ready"}, 2000); err == nil {
		for _, t := range pending {
			if t.Priority <= 1 {
				st.PendingCarryover++
			} else {
				st.PendingToday++
			}
		}
	}
	return st
}

// StartSync 启动限量滚动蓄水池双工流水线（单下载 + 单上传，保护 1 核 VPS）
func (e *Engine) StartSync() error {
	e.mu.Lock()
	if e.status.Running {
		e.mu.Unlock()
		return errors.New("同步流水线已在运行中")
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancelFunc = cancel
	e.status.Running = true
	e.status.Stopping = false
	e.status.LastRunAt = time.Now().Format("2006-01-02 15:04:05")
	e.mu.Unlock()

	e.runWG.Add(1)
	go func() {
		defer e.runWG.Done()
		e.runPipeline(ctx)
	}()
	return nil
}

func (e *Engine) WaitForIdle(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		e.runWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (e *Engine) StopGracefully() {
	e.mu.Lock()
	if !e.status.Running {
		e.mu.Unlock()
		return
	}
	e.status.Stopping = true
	cancel := e.cancelFunc
	e.mu.Unlock()
	e.Log("WARN", "引擎", "收到人工安全停止指令，将在当前单集校验落盘后退出...")
	if cancel != nil {
		cancel()
	}
}

func (e *Engine) runPipeline(ctx context.Context) {
	rt := newRunTracker()
	var cfg config.SystemSettings
	var fatalErr string

	defer func() {
		e.mu.Lock()
		e.status.Running = false
		e.status.Stopping = false
		e.status.CurrentDownload = ""
		e.status.CurrentUpload = ""
		e.mu.Unlock()
		e.Log("INFO", "引擎", "本轮同步流水线已安全收工。")
		e.finalizeRunAndNotify(cfg, rt, fatalErr)
	}()

	var err error
	cfg, err = e.Store.LoadSettings()
	if err != nil {
		fatalErr = "读取系统配置失败: " + err.Error()
		e.Log("ERROR", "引擎", "%s", fatalErr)
		return
	}
	e.OpenList.UpdateCredentials(cfg.OpenListURL, cfg.OpenListUsername, cfg.OpenListPassword, cfg.OpenListToken)

	// 1. 恢复遗留单并提升历史未完成单的优先级（保证昨日未完成的最先跑）
	_ = e.Store.ResetStuckTickets()
	_ = e.Store.PromotePendingTicketsPriority()

	// 2. 启动前门禁检查：磁盘保命红线
	freeMB, err := media.FreeDiskMB(e.CacheDir)
	if err == nil && freeMB < int64(cfg.MinFreeDiskMB) {
		msg := fmt.Sprintf("本地缓存盘剩余空间仅 %d MB，低于保命红线 %d MB，暂停下载只允许清理上传！", freeMB, cfg.MinFreeDiskMB)
		e.Log("ERROR", "磁盘", "%s", msg)
		e.Notifier.SendUrgentAlert(ctx, cfg, "VPS 磁盘空间告急", msg)
	}

	// 3. 清理无主缓存
	e.cleanOrphanCache(ctx, cfg)

	// 4. 计算双清单差异（按用户编排的步骤顺序）
	e.Log("INFO", "引擎", "检查昨日续传单并计算本轮作业队列...")
	plan, err := ComputeDiffPlan(ctx, e.Store, e.OpenList, cfg)
	if err != nil {
		fatalErr = "计算双清单差异失败: " + err.Error()
		e.Log("ERROR", "账本", "%s", fatalErr)
		return
	}
	e.Log("INFO", "账本", "差异计算完成：%s", plan.Summary)

	// 5. 执行番号原地秒改名（零流量不占硬盘）
	e.executeInPlaceCodeRenames(ctx, cfg, plan, rt)

	// 6. 按步骤顺序写入运输单：搬家（支持递归 + 可选番号更名）+ 追更/补新
	e.enqueuePlanTickets(ctx, cfg, plan)
	e.enqueueDramaTickets(ctx, cfg, plan)

	// 7. 启动双工流水线：1 个下载体检协程 + 1 个防封慢速上传协程
	var wg sync.WaitGroup
	dlDone := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(dlDone)
		e.downloadWorker(ctx, cfg, rt)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		e.uploadWorker(ctx, cfg, dlDone, rt)
	}()

	wg.Wait()
}

func (e *Engine) finalizeRunAndNotify(cfg config.SystemSettings, rt *runTracker, fatalErr string) {
	today := TodayInTimezone(cfg.Timezone)
	stats, _ := e.Store.ListDailyStats(1)
	var todayStats []config.DailyQuotaStat
	for _, s := range stats {
		if s.DateStr == today {
			todayStats = append(todayStats, s)
		}
	}
	pending, _ := e.Store.ListTicketsByStates([]string{"queued", "ready"}, 2000)
	quar, _ := e.Store.ListTicketsByStates([]string{"quarantined"}, 500)

	rt.mu.Lock()
	completed := rt.completedInRun
	failed := rt.failedInRun
	failReason := rt.lastFailReason
	pausedList := make([]string, 0, len(rt.pausedMounts)+len(rt.pausedRules))
	for _, v := range rt.pausedMounts {
		pausedList = append(pausedList, v)
	}
	for _, v := range rt.pausedRules {
		pausedList = append(pausedList, v)
	}
	rt.mu.Unlock()

	outcome := "done"
	subject := fmt.Sprintf("【任务完成】%s 网盘同步全部做完（完成 %d 项）", today, completed)
	reason := fmt.Sprintf("本轮共完成 %d 项上传与校验，本地总库存清单已自动更新。", completed)

	switch {
	case fatalErr != "":
		outcome = "fail"
		subject = fmt.Sprintf("【异常提醒】%s 网盘同步因故障中断", today)
		reason = fatalErr
	case len(pausedList) > 0:
		outcome = "limit"
		subject = fmt.Sprintf("【限额暂停】%s 目标网盘已达今日红线（剩余 %d 项待明日续传）", today, len(pending))
		reason = fmt.Sprintf("以下网盘触发每日限额保护已自动暂停：%s。剩余 %d 项任务已安全保留，次日额度刷新后将优先续传。", strings.Join(pausedList, "；"), len(pending))
	case failed > 0:
		outcome = "fail"
		subject = fmt.Sprintf("【异常提醒】%s 网盘同步出现 %d 项失败", today, failed)
		reason = fmt.Sprintf("本轮完成 %d 项，失败 %d 项（最近报错：%s）。失败项已隔离，可在后台查看并重试。", completed, failed, failReason)
	}

	report := notify.RunReportSummary{
		Outcome:          outcome,
		Subject:          subject,
		Reason:           reason,
		DateStr:          today,
		FinishedAt:       time.Now().Format("2006-01-02 15:04:05"),
		CompletedInRun:   completed,
		RemainingPending: len(pending),
		QuarantinedCount: len(quar),
		PausedMounts:     pausedList,
		Stats:            todayStats,
	}
	e.mu.Lock()
	e.lastRunReport = &report
	e.mu.Unlock()

	if !cfg.MailEnabled || cfg.SMTPHost == "" || cfg.SMTPUser == "" || cfg.SMTPPass == "" {
		return
	}
	shouldSend := (outcome == "done" && cfg.MailOnDone) ||
		(outcome == "limit" && cfg.MailOnLimit) ||
		(outcome == "fail" && cfg.MailOnFail)
	if !shouldSend {
		return
	}
	html := e.Notifier.RenderRunReportHTML(report)
	if err := e.Notifier.SendMail(cfg, subject, html); err != nil {
		e.Log("ERROR", "邮件", "自动发送结果邮件失败：%v", err)
	} else {
		e.Log("INFO", "邮件", "已自动发送本轮结果邮件至 %s（%s）", cfg.MailTo, outcome)
	}
}

func (e *Engine) executeInPlaceCodeRenames(ctx context.Context, cfg config.SystemSettings, plan *DiffPlan, rt *runTracker) {
	for _, item := range plan.CodeRenames {
		if ctx.Err() != nil {
			return
		}
		res := naming.ResolveCodeFilename(ctx, cfg, e.Store, item.Title)
		if !res.Matched || res.NewName == "" || res.NewName == item.Title {
			continue
		}
		dstPath := store.CleanRemotePath(path.Join(path.Dir(item.SourcePath), res.NewName))
		if existing, err := e.OpenList.Stat(ctx, dstPath); err == nil && existing != nil {
			e.Log("WARN", "更名", "[%s] 同目录已存在目标名 %s，跳过避免覆盖", item.Title, res.NewName)
			continue
		}
		if err := e.OpenList.Rename(ctx, item.SourcePath, res.NewName); err != nil {
			rt.incFailed(err.Error())
			e.Log("ERROR", "更名", "[%s] 原地改名失败：%v", item.Title, err)
			continue
		}
		rt.incCompleted()
		e.Log("INFO", "更名", "原地秒改名成功：%s → %s", item.Title, res.NewName)
	}
}

func (e *Engine) enqueuePlanTickets(ctx context.Context, cfg config.SystemSettings, plan *DiffPlan) {
	rules, _ := e.Store.ListRules()
	ruleMap := make(map[int64]config.SyncRule, len(rules))
	for _, r := range rules {
		ruleMap[r.ID] = r
	}
	profiles, _ := e.Store.ListNamingProfiles()
	profileMap := make(map[int64]config.NamingProfile, len(profiles))
	for _, p := range profiles {
		profileMap[p.ID] = p
	}

	for _, item := range plan.OrderedQueue {
		if ctx.Err() != nil {
			return
		}
		if item.ActionType != "move" {
			continue
		}
		rule, ok := ruleMap[item.RuleID]
		if !ok {
			continue
		}
		prof := profileMap[rule.NamingProfileID]
		size := item.SizeBytes
		fileName := path.Base(item.SourcePath)
		if size <= 0 {
			obj, err := e.OpenList.Stat(ctx, item.SourcePath)
			if err != nil || obj.IsDir {
				continue
			}
			size = obj.Size
			fileName = obj.Name
		}
		fp := fmt.Sprintf("move:%d:%s:%d", rule.ID, item.SourcePath, size)
		if e.Store.HasCompletedFingerprint(fp) || e.Store.HasActiveFingerprint(fp) {
			continue
		}

		targetDir := rule.TargetPath
		targetFileName := fileName
		title := fileName

		if item.TargetPath != "" && store.CleanRemotePath(item.TargetPath) != store.CleanRemotePath(rule.TargetPath) {
			// 刚追更过或目标盘已存在同剧目录：直接合并进目标盘对应的剧集文件夹，避免一剧两壳
			targetDir = store.CleanRemotePath(item.TargetPath)
		} else if rule.EnableCodeRename && isVideoFile(fileName) {
			if sub := relativeSubDir(rule.SourcePath, item.SourcePath); sub != "" {
				targetDir = store.CleanRemotePath(path.Join(rule.TargetPath, sub))
			}
			res := naming.ResolveCodeFilename(ctx, cfg, e.Store, fileName)
			if res.Matched && res.NewName != "" {
				targetFileName = res.NewName
				title = res.NewName
			}
		} else {
			resolved := naming.ApplyProfile(ctx, prof, naming.ResolveInput{
				RawFileName: fileName,
				ParentDir:   path.Dir(item.SourcePath),
			})
			switch {
			case prof.Mode == "raw" || prof.Mode == "":
				if sub := relativeSubDir(rule.SourcePath, item.SourcePath); sub != "" {
					targetDir = store.CleanRemotePath(path.Join(rule.TargetPath, sub))
				}
			case resolved.TargetDir != "":
				targetDir = store.CleanRemotePath(path.Join(rule.TargetPath, resolved.TargetDir))
			}
			targetFileName = resolved.TargetFile
			title = resolved.Title
		}

		if subFolder := path.Base(store.CleanRemotePath(targetDir)); subFolder != "" && subFolder != "/" && subFolder != path.Base(store.CleanRemotePath(rule.TargetPath)) {
			cleanedFolder := naming.CleanDramaTitle(subFolder)
			if cleanedFolder == "" {
				cleanedFolder = subFolder
			}
			if !strings.Contains(title, cleanedFolder) {
				title = cleanedFolder + " / " + title
			}
		}
		targetFile := store.CleanRemotePath(path.Join(targetDir, targetFileName))
		prio := 100 + item.StepOrder*10
		if item.PriorityBoost {
			prio -= 5
		}
		_, _ = e.Store.UpsertTicket(config.TransportTicket{
			Fingerprint:   fp,
			RuleID:        rule.ID,
			TargetMountID: rule.TargetMountID,
			ActionType:    "move",
			Priority:      prio,
			Title:         title,
			SourcePath:    item.SourcePath,
			TargetPath:    targetFile,
			ExpectedSize:  size,
			State:         "queued",
		})
	}
}

func (e *Engine) downloadWorker(ctx context.Context, cfg config.SystemSettings, rt *runTracker) {
	prefetchLimit := cfg.PoolPrefetchCount
	if prefetchLimit <= 0 {
		prefetchLimit = 2
	}
	maxCacheBytes := int64(cfg.MaxCacheGB * 1024 * 1024 * 1024)
	streamThreshold := int64(cfg.StreamMoveThresholdMB) * 1024 * 1024

	for {
		if ctx.Err() != nil {
			return
		}

		queued, err := e.Store.ListTicketsByStates([]string{"queued"}, 100)
		if err != nil || len(queued) == 0 {
			return
		}

		rulesList, _ := e.Store.ListRules()
		ruleByID := make(map[int64]config.SyncRule, len(rulesList))
		for _, rr := range rulesList {
			ruleByID[rr.ID] = rr
		}
		// 挑选第一张未触达目标盘限额和步骤限额的运输单
		var picked *config.TransportTicket
		for i := range queued {
			cand := queued[i]
			if rt.isMountPaused(cand.TargetMountID) || rt.isRulePaused(cand.RuleID) {
				continue
			}
			if rule, ok := ruleByID[cand.RuleID]; ok {
				if allow, reason := CanRuleAccept(e.Store, rule, cfg.Timezone, cand.ExpectedSize); !allow {
					rt.markRulePaused(rule.ID, rule.Name, reason)
					e.Log("WARN", "配额", "步骤 [%s] %s，后续单保留待明日续传", rule.Name, reason)
					continue
				}
			}
			if mount, _ := e.Store.GetMount(cand.TargetMountID); mount != nil {
				if ok, reason := CanMountAccept(e.Store, mount, cfg.Timezone, cand.ExpectedSize); !ok {
					rt.markMountPaused(mount.ID, mount.Name, reason)
					e.Log("WARN", "风控", "目标盘 [%s] 暂停写入（%s），未完成任务保留待明日优先续传", mount.Name, reason)
					continue
				}
			}
			picked = &cand
			break
		}
		if picked == nil {
			return
		}
		t := *picked

		// 跨盘搬家大文件（如 6GB 番号视频）：自动走零落盘流式直传，完全不占 VPS 硬盘
		if t.ActionType == "move" && t.SourcePath != "" && streamThreshold > 0 && t.ExpectedSize >= streamThreshold {
			_ = e.Store.UpdateTicketState(t.ID, "ready", streamDirectSentinel, "", t.ExpectedSize)
			e.Log("INFO", "直传", "[%s] 单文件 %.2f GB，启用零落盘流式直传（不占服务器硬盘）", ticketDisplayName(t), float64(t.ExpectedSize)/(1024*1024*1024))
			continue
		}

		// 磁盘红线 + 缓存目录上限校验
		if freeMB, err := media.FreeDiskMB(e.CacheDir); err == nil && freeMB < int64(cfg.MinFreeDiskMB) {
			e.Log("WARN", "蓄水池", "剩余磁盘 %d MB 低于红线，暂停预取等待上传泄洪...", freeMB)
			time.Sleep(5 * time.Second)
			continue
		}
		if maxCacheBytes > 0 && e.cacheDirSizeBytes() >= maxCacheBytes {
			time.Sleep(3 * time.Second)
			continue
		}
		ready, _ := e.Store.ListTicketsByStates([]string{"ready"}, 50)
		if len(ready) >= prefetchLimit {
			time.Sleep(2 * time.Second)
			continue
		}

		e.mu.Lock()
		e.status.CurrentDownload = ticketDisplayName(t)
		e.mu.Unlock()
		_ = e.Store.UpdateTicketState(t.ID, "downloading", "", "", t.ExpectedSize)

		localName := fmt.Sprintf("ticket-%d-%s", t.ID, filepath.Base(t.TargetPath))
		localPath := filepath.Join(e.CacheDir, localName)

		sourceHeaders := map[string]string{}
		if t.SourceURL == "" && t.DramaID != "" {
			info, rerr := source.NewClient(cfg).ResolvePlay(ctx, t.DramaID, t.EpisodeNo)
			if rerr != nil {
				rt.incFailed(rerr.Error())
				_ = e.Store.UpdateTicketState(t.ID, "quarantined", "", "换取播放地址失败: "+rerr.Error(), 0)
				e.Log("ERROR", "隔离箱", "[%s] 换取播放地址失败：%v", ticketDisplayName(t), rerr)
				continue
			}
			t.SourceURL = info.URL
			sourceHeaders = info.Headers
			headerJSON := ""
			if len(info.Headers) > 0 {
				if b, err := json.Marshal(info.Headers); err == nil {
					headerJSON = string(b)
				}
			}
			_ = e.Store.UpdateTicketSource(t.ID, t.SourceURL, headerJSON)
		} else if t.SourceHeaders != "" {
			_ = json.Unmarshal([]byte(t.SourceHeaders), &sourceHeaders)
		}

		var dlErr error
		var sizeBytes int64
		switch {
		case t.SourceURL != "":
			dlErr = media.RemuxToMP4WithHeaders(ctx, t.SourceURL, localPath, cfg.FFmpegThreads, 0, sourceHeaders)
			if dlErr == nil {
				if fi, err := os.Stat(localPath); err == nil {
					sizeBytes = fi.Size()
				}
			}
		case t.SourcePath != "":
			sizeBytes, dlErr = e.OpenList.DownloadFile(ctx, t.SourcePath, localPath)
		default:
			dlErr = errors.New("运输单缺少源路径或下载地址")
		}

		if dlErr != nil {
			_ = os.Remove(localPath)
			rt.incFailed(dlErr.Error())
			_ = e.Store.UpdateTicketState(t.ID, "quarantined", "", "下载失败: "+dlErr.Error(), 0)
			e.Log("ERROR", "隔离箱", "[%s] 下载失败已隔离跳过：%v", ticketDisplayName(t), dlErr)
			continue
		}

		if isVideoFile(localPath) {
			probe, pErr := media.InspectVideo(ctx, localPath)
			if pErr != nil || !probe.Valid {
				reason := fmt.Sprintf("未检测到有效视频流（时长 %.1fs）", probe.DurationSec)
				if pErr != nil {
					reason = pErr.Error()
				}
				_ = os.Remove(localPath)
				rt.incFailed(reason)
				_ = e.Store.UpdateTicketState(t.ID, "quarantined", "", "视频体检不通过: "+reason, 0)
				e.Log("ERROR", "体检", "[%s] 损坏或假文件已拦截入隔离箱：%s", ticketDisplayName(t), reason)
				continue
			}
			sizeBytes = probe.SizeBytes
		}

		_ = e.Store.UpdateTicketState(t.ID, "ready", localPath, "", sizeBytes)
		e.Log("INFO", "蓄水池", "[%s] 已下载并通过体检，等待写入网盘 (%.1f MB)", ticketDisplayName(t), float64(sizeBytes)/(1024*1024))
	}
}

func (e *Engine) uploadWorker(ctx context.Context, cfg config.SystemSettings, dlDone <-chan struct{}, rt *runTracker) {
	for {
		if ctx.Err() != nil {
			return
		}
		readyList, _ := e.Store.ListTicketsByStates([]string{"ready"}, 100)
		var picked *config.TransportTicket
		var pickedMount *config.StorageMount

		for i := range readyList {
			cand := readyList[i]
			mount, _ := e.Store.GetMount(cand.TargetMountID)
			if mount == nil && cand.TargetMountID > 0 {
				if cand.LocalFile != "" && cand.LocalFile != streamDirectSentinel {
					_ = os.Remove(cand.LocalFile)
				}
				rt.incFailed("目标网盘配置不存在")
				_ = e.Store.UpdateTicketState(cand.ID, "quarantined", "", "目标网盘配置不存在或已删除，无法写入", cand.ExpectedSize)
				e.Log("ERROR", "风控", "[%s] 目标网盘已不存在，已释放本地缓存并转入隔离箱", ticketDisplayName(cand))
				continue
			}
			hasLocalCache := cand.LocalFile != "" && cand.LocalFile != streamDirectSentinel
			if mount != nil {
				// 停用或 429 冷静锁必须立刻停止
				if !mount.Enabled {
					rt.markMountPaused(mount.ID, mount.Name, "目标盘已停用")
					continue
				}
				if cooling, cmsg := IsMountCoolingDown(mount); cooling {
					rt.markMountPaused(mount.ID, mount.Name, cmsg)
					continue
				}
				// 已下载进 VPS 缓存的单集：必须先传完并删除本地缓存释放硬盘，再停止该盘今天的新下载！
				if ok, reason := CanMountAccept(e.Store, mount, cfg.Timezone, cand.ExpectedSize); !ok {
					rt.markMountPaused(mount.ID, mount.Name, reason)
					if !hasLocalCache {
						e.Log("WARN", "风控", "目标盘 [%s] 已达今日红线（%s），未传完任务安全保留待明日优先续传", mount.Name, reason)
						continue
					}
					e.Log("INFO", "收尾", "[%s] 已落盘缓存，优先传完释放 VPS 硬盘空间后再停止写入", ticketDisplayName(cand))
				}
			}
			picked = &cand
			pickedMount = mount
			break
		}

		if picked == nil {
			select {
			case <-dlDone:
				return
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				continue
			}
		}

		t := *picked
		mount := pickedMount

		lockVal, _ := e.dramaLocks.LoadOrStore(path.Dir(t.TargetPath), &sync.Mutex{})
		dMu := lockVal.(*sync.Mutex)
		dMu.Lock()

		e.mu.Lock()
		e.status.CurrentUpload = ticketDisplayName(t)
		e.mu.Unlock()
		_ = e.Store.UpdateTicketState(t.ID, "uploading", t.LocalFile, "", t.ExpectedSize)

		// 1. 延迟建目录
		targetDir := path.Dir(t.TargetPath)
		if err := e.OpenList.Mkdir(ctx, targetDir); err != nil {
			dMu.Unlock()
			e.handleUploadFailure(ctx, cfg, mount, t, fmt.Errorf("创建目标目录失败: %w", err), rt)
			continue
		}

		// 2. 防静默覆盖校验
		if existing, err := e.OpenList.Stat(ctx, t.TargetPath); err == nil && existing != nil && !existing.IsDir {
			if existing.Size == t.ExpectedSize && existing.Size > 0 {
				e.Log("INFO", "去重", "[%s] 目标盘已存在一致文件，跳过重复上传 → %s", ticketDisplayName(t), path.Dir(t.TargetPath))
				if t.LocalFile != "" && t.LocalFile != streamDirectSentinel {
					_ = os.Remove(t.LocalFile)
				}
				_ = e.Store.UpdateTicketState(t.ID, "completed", "", "", t.ExpectedSize)
				e.cleanSourceAfterVerify(ctx, t)
				e.afterMoveVideoUploaded(cfg, t)
				e.afterDramaEpisodeUploaded(ctx, t, rt)
				rt.incCompleted()
				dMu.Unlock()
				continue
			}
			if t.LocalFile != "" && t.LocalFile != streamDirectSentinel {
				_ = os.Remove(t.LocalFile)
			}
			dMu.Unlock()
			rt.incFailed("目标已存在同名异大小文件")
			_ = e.Store.UpdateTicketState(t.ID, "quarantined", "", "目标盘已存在同名但大小不一致的文件，已拦截覆盖", t.ExpectedSize)
			e.Log("WARN", "防覆盖", "[%s] 目标已存在同名异大小文件，已释放本地缓存并转入隔离箱人工核对 → %s", ticketDisplayName(t), t.TargetPath)
			continue
		}

		// 3. 上传到 OpenList（大文件走零落盘流式直传，普通文件走本地文件上传）
		var upErr error
		if t.LocalFile == streamDirectSentinel {
			upErr = e.OpenList.StreamCopy(ctx, t.SourcePath, t.TargetPath, t.ExpectedSize)
		} else {
			upErr = e.OpenList.UploadFile(ctx, t.LocalFile, t.TargetPath)
		}
		if upErr != nil {
			dMu.Unlock()
			e.handleUploadFailure(ctx, cfg, mount, t, upErr, rt)
			continue
		}

		// 4. 强校验：回查远端字节数确认一致
		if _, statErr := e.verifyRemote(ctx, t); statErr != nil {
			dMu.Unlock()
			e.handleUploadFailure(ctx, cfg, mount, t, fmt.Errorf("四步强校验未通过: %w", statErr), rt)
			continue
		}

		// 5. 校验通过：记账、清缓存、处理源文件、实时回写本地总清单 + README + 完结自动改名
		if mount != nil && mount.ConsecutiveFail > 0 {
			_ = e.Store.SetMountCooldown(mount.ID, time.Time{}, "", 0)
		}
		today := TodayInTimezone(cfg.Timezone)
		_ = e.Store.RecordQuotaUsage(today, t.TargetMountID, t.ExpectedSize, isVideoFile(t.TargetPath), t.ActionType)
		_ = e.Store.RecordRuleQuotaUsage(today, t.RuleID, t.ExpectedSize)
		_ = e.Store.UpdateTicketState(t.ID, "completed", "", "", t.ExpectedSize)
		if t.LocalFile != "" && t.LocalFile != streamDirectSentinel {
			_ = os.Remove(t.LocalFile)
		}
		e.cleanSourceAfterVerify(ctx, t)
		e.afterMoveVideoUploaded(cfg, t)
		e.afterDramaEpisodeUploaded(ctx, t, rt)
		rt.incCompleted()
		dMu.Unlock()

		e.Log("INFO", "写入", "[%s] 上传并校验通过 (%.1f MB) → %s", ticketDisplayName(t), float64(t.ExpectedSize)/(1024*1024), path.Dir(t.TargetPath))

		// 防封随机停顿
		if mount != nil && mount.MaxPauseSec > 0 {
			minS := mount.MinPauseSec
			if minS < 0 {
				minS = 0
			}
			span := mount.MaxPauseSec - minS
			pause := minS
			if span > 0 {
				pause += rand.Intn(span + 1)
			}
			select {
			case <-time.After(time.Duration(pause) * time.Second):
			case <-ctx.Done():
				return
			}
		}
	}
}

// afterDramaEpisodeUploaded 写穿更新本地总库存、写入 README.md、并在完结时自动改目录名
func (e *Engine) afterDramaEpisodeUploaded(ctx context.Context, t config.TransportTicket, rt *runTracker) {
	if (t.ActionType != "update" && t.ActionType != "new") || t.DramaID == "" {
		return
	}
	dramaDir := store.CleanRemotePath(path.Dir(t.TargetPath))
	clouds, _ := e.Store.ListCloudDramas()
	var cd *config.CloudDrama
	for i := range clouds {
		if clouds[i].DramaID == t.DramaID {
			cd = &clouds[i]
			break
		}
	}
	title := naming.CleanDramaTitle(path.Base(dramaDir))
	status := "ongoing"
	if cd != nil {
		if cd.Title != "" {
			title = cd.Title
		}
		if cd.Status == "completed" && t.EpisodeNo >= cd.TotalEpisodes {
			status = "completed"
		}
	}

	// 1. 实时回写本地总清单（无需重扫 TG 盘）
	_ = e.Store.RecordLocalEpisodeUploaded(t.TargetMountID, t.DramaID, title, naming.NormalizeKey(title), dramaDir, status, t.EpisodeNo)

	// 2. 同步更新剧集简介 README.md（保证收录集数实时准确）
	if cd != nil {
		readmePath := store.CleanRemotePath(path.Join(dramaDir, "README.md"))
		readme := naming.BuildDramaReadme(*cd, t.EpisodeNo)
		_ = e.OpenList.UploadBytes(ctx, []byte(readme), readmePath)
	}

	// 3. 连载追更到最后一集且源站已完结时，自动把目录从「剧名【连载中】」改名为「剧名【已完结】」
	if status == "completed" {
		baseName := path.Base(dramaDir)
		if strings.Contains(baseName, "连载中") {
			newBase := strings.ReplaceAll(baseName, "连载中", "已完结")
			if err := e.OpenList.Rename(ctx, dramaDir, newBase); err == nil {
				newDir := store.CleanRemotePath(path.Join(path.Dir(dramaDir), newBase))
				_ = e.Store.UpdateLocalItemPathAndStatus(dramaDir, newDir, "completed")
				_ = e.Store.UpdatePendingTicketsDirPrefix(dramaDir, newDir)
				e.Log("INFO", "完结", "[%s] 已追更至大结局，目录自动改名为 %s", title, newBase)
			}
		}
	}
}

func (e *Engine) handleUploadFailure(ctx context.Context, cfg config.SystemSettings, mount *config.StorageMount, t config.TransportTicket, err error, rt *runTracker) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		_ = e.Store.UpdateTicketState(t.ID, "ready", t.LocalFile, "", t.ExpectedSize)
		e.Log("WARN", "写入", "[%s] 任务因停机或超时被中止，保留待下次继续", ticketDisplayName(t))
		return
	}

	rt.incFailed(err.Error())
	_ = e.Store.UpdateTicketState(t.ID, "quarantined", t.LocalFile, err.Error(), t.ExpectedSize)
	e.Log("ERROR", "写入", "[%s] 写入失败：%v", ticketDisplayName(t), err)

	if mount == nil {
		return
	}
	isRL := errors.Is(err, openlist.ErrRateLimited)
	fails := mount.ConsecutiveFail + 1
	if isRL || fails >= 3 {
		hours := mount.CooldownHours
		if hours <= 0 {
			hours = 24
		}
		until := time.Now().Add(time.Duration(hours) * time.Hour)
		reason := fmt.Sprintf("连续上传失败 %d 次触发熔断保护", fails)
		if isRL {
			reason = "捕获到网盘 429 / FLOOD_WAIT 限流信号"
		}
		_ = e.Store.SetMountCooldown(mount.ID, until, reason, fails)
		rt.markMountPaused(mount.ID, mount.Name, reason)
		alertMsg := fmt.Sprintf("目标盘 [%s] 已触发熔断冷静锁（锁定 %d 小时），原因：%s。", mount.Name, hours, reason)
		e.Log("ERROR", "冷静锁", "%s", alertMsg)
		e.Notifier.SendUrgentAlert(ctx, cfg, "目标盘触发风控冷静锁", alertMsg)
	} else {
		_ = e.Store.SetMountCooldown(mount.ID, time.Time{}, "", fails)
	}
}

// isIgnorableResidualFile 判断源子目录里只剩下的零散附属文件（不影响判定目录已搬空）
func isIgnorableResidualFile(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "readme.md", ".ds_store", "thumbs.db", "desktop.ini":
		return true
	default:
		return false
	}
}

// isDirEmptyOrResidualOnly 判断目录是否已经空了或只剩 README.md 等附属文件（无子目录、无视频/业务文件）
func isDirEmptyOrResidualOnly(entries []openlist.FSObject) bool {
	for _, en := range entries {
		if en.IsDir {
			return false
		}
		if !isIgnorableResidualFile(en.Name) {
			return false
		}
	}
	return true
}

// afterMoveVideoUploaded 搬运视频校验通过后，若目标在库存短剧子目录内则实时写穿更新本地总清单
func (e *Engine) afterMoveVideoUploaded(cfg config.SystemSettings, t config.TransportTicket) {
	if t.ActionType != "move" || !isVideoFile(t.TargetPath) {
		return
	}
	targetDramaDir := store.CleanRemotePath(path.Dir(t.TargetPath))
	if targetDramaDir == "/" {
		return
	}
	parentOfDrama := store.CleanRemotePath(path.Dir(targetDramaDir))
	inInventory := false
	for _, dir := range cfg.InventoryDirs {
		if store.CleanRemotePath(dir) == parentOfDrama {
			inInventory = true
			break
		}
	}
	if !inInventory {
		return
	}
	baseName := path.Base(targetDramaDir)
	title := naming.CleanDramaTitle(baseName)
	if title == "" {
		title = baseName
	}
	status := "ongoing"
	if strings.Contains(baseName, "完结") || strings.Contains(baseName, "完結") || strings.Contains(baseName, "全集") {
		status = "completed"
	}
	_ = e.Store.IncrementLocalItemEpisode(t.TargetMountID, title, naming.NormalizeKey(title), targetDramaDir, status)
}

func (e *Engine) cleanSourceAfterVerify(ctx context.Context, t config.TransportTicket) {
	if t.ActionType != "move" || t.SourcePath == "" {
		return
	}
	rules, _ := e.Store.ListRules()
	for _, r := range rules {
		if r.ID != t.RuleID {
			continue
		}
		srcDir := store.CleanRemotePath(path.Dir(t.SourcePath))
		ruleRoot := store.CleanRemotePath(r.SourcePath)
		fileName := path.Base(t.SourcePath)
		cleaned := false
		trashDir := r.TrashPath
		if trashDir == "" {
			trashDir = "/_trash_moved"
		}
		switch r.CleanPolicy {
		case "trash":
			_ = e.OpenList.Mkdir(ctx, trashDir)
			if err := e.OpenList.Move(ctx, srcDir, trashDir, fileName); err == nil {
				cleaned = true
				e.Log("INFO", "清理", "[%s] 源文件已安全移入回收站 %s", ticketDisplayName(t), trashDir)
			}
		case "delete":
			if err := e.OpenList.Remove(ctx, srcDir, fileName); err == nil {
				cleaned = true
				e.Log("INFO", "清理", "[%s] 校验通过，源文件已删除", ticketDisplayName(t))
			}
		default:
			// keep: 保留原文件
		}
		if cleaned && srcDir != "/" && srcDir != ruleRoot && isUnderDir(srcDir, ruleRoot) {
			e.cleanupEmptySubDir(ctx, srcDir, r.CleanPolicy, trashDir)
		}
		break
	}
}

func (e *Engine) cleanupEmptySubDir(ctx context.Context, srcDir, policy, trashDir string) {
	entries, err := e.OpenList.ListDir(ctx, srcDir, true)
	if err != nil || !isDirEmptyOrResidualOnly(entries) {
		return
	}
	parentDir := store.CleanRemotePath(path.Dir(srcDir))
	folderName := path.Base(srcDir)
	if parentDir == srcDir || folderName == "" || folderName == "/" {
		return
	}
	removed := false
	if policy == "trash" {
		_ = e.OpenList.Mkdir(ctx, trashDir)
		if err := e.OpenList.Move(ctx, parentDir, trashDir, folderName); err == nil {
			removed = true
		} else {
			// 若回收站已有同名旧目录导致 Move 失败，则清理零散残留文件后直接移除空壳
			for _, en := range entries {
				_ = e.OpenList.Remove(ctx, srcDir, en.Name)
			}
			if err := e.OpenList.Remove(ctx, parentDir, folderName); err == nil {
				removed = true
			}
		}
	} else if policy == "delete" {
		for _, en := range entries {
			_ = e.OpenList.Remove(ctx, srcDir, en.Name)
		}
		if err := e.OpenList.Remove(ctx, parentDir, folderName); err == nil {
			removed = true
		}
	}
	if removed {
		_ = e.Store.DeleteLocalItemByPath(srcDir)
		e.Log("INFO", "清理", "源子目录 [%s] 已搬空（含残留 README），已自动清理空文件夹并同步账本", folderName)
	}
}

func relativeSubDir(basePath, srcPath string) string {
	base := store.CleanRemotePath(basePath)
	srcDir := store.CleanRemotePath(path.Dir(srcPath))
	if srcDir == base {
		return ""
	}
	prefix := base
	if prefix != "/" {
		prefix += "/"
	}
	if strings.HasPrefix(srcDir, prefix) {
		return strings.TrimPrefix(srcDir, prefix)
	}
	return ""
}

func (e *Engine) verifyRemote(ctx context.Context, t config.TransportTicket) (*openlist.FSObject, error) {
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		obj, err := e.OpenList.Stat(ctx, t.TargetPath)
		switch {
		case err != nil:
			lastErr = err
		case obj == nil || obj.IsDir:
			lastErr = errors.New("远端对象不存在或不是文件")
		case obj.Size <= 0:
			lastErr = fmt.Errorf("远端文件大小异常 (%d 字节)", obj.Size)
		case obj.Size != t.ExpectedSize:
			lastErr = fmt.Errorf("远端 %d 字节与本地 %d 字节不一致", obj.Size, t.ExpectedSize)
		default:
			return obj, nil
		}
		if attempt < 3 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
	}
	return nil, lastErr
}

func (e *Engine) cleanOrphanCache(ctx context.Context, cfg config.SystemSettings) {
	entries, err := os.ReadDir(e.CacheDir)
	if err != nil || len(entries) == 0 {
		return
	}
	keep := 24 * time.Hour
	if freeMB, err := media.FreeDiskMB(e.CacheDir); err == nil && freeMB < int64(cfg.MinFreeDiskMB) {
		keep = 5 * time.Minute
	}
	referenced := make(map[string]struct{}, len(entries))
	for _, state := range []string{"downloading", "ready", "uploading"} {
		list, err := e.Store.ListTicketsByStates([]string{state}, 5000)
		if err != nil {
			continue
		}
		for _, t := range list {
			if t.LocalFile != "" && t.LocalFile != streamDirectSentinel {
				referenced[filepath.Clean(t.LocalFile)] = struct{}{}
			}
		}
	}
	removed := 0
	var freed int64
	for _, en := range entries {
		if ctx.Err() != nil {
			return
		}
		if en.IsDir() {
			continue
		}
		full := filepath.Join(e.CacheDir, en.Name())
		if _, ok := referenced[filepath.Clean(full)]; ok {
			continue
		}
		info, err := en.Info()
		if err != nil || time.Since(info.ModTime()) < keep {
			continue
		}
		if err := os.Remove(full); err == nil {
			removed++
			freed += info.Size()
		}
	}
	if removed > 0 {
		e.Log("INFO", "蓄水池", "已清理 %d 个无主缓存文件，释放 %.1f MB", removed, float64(freed)/(1024*1024))
	}
}

func fetchEpisodeMap(ctx context.Context, cli *source.Client, dramaID string) (map[int]source.DramaEpisode, error) {
	list, err := cli.FetchEpisodes(ctx, dramaID)
	if err != nil {
		return nil, err
	}
	out := make(map[int]source.DramaEpisode, len(list))
	for i, ep := range list {
		no := ep.EpisodeNo
		if no <= 0 {
			no = i + 1
		}
		ep.EpisodeNo = no
		out[no] = ep
	}
	if len(out) == 0 {
		return nil, errors.New("源站未返回任何分集数据")
	}
	return out, nil
}

func (e *Engine) enqueueDramaTickets(ctx context.Context, cfg config.SystemSettings, plan *DiffPlan) {
	if len(plan.Updates) == 0 && len(plan.NewDramas) == 0 {
		return
	}
	rules, _ := e.Store.ListRules()
	ruleMap := make(map[int64]config.SyncRule, len(rules))
	for _, r := range rules {
		ruleMap[r.ID] = r
	}
	profiles, _ := e.Store.ListNamingProfiles()
	profileMap := make(map[int64]config.NamingProfile, len(profiles))
	for _, p := range profiles {
		profileMap[p.ID] = p
	}
	cloudList, _ := e.Store.ListCloudDramas()
	cloudByID := make(map[string]config.CloudDrama, len(cloudList))
	for _, c := range cloudList {
		cloudByID[c.DramaID] = c
	}

	newBudget := make(map[int64]int, 8)
	today := TodayInTimezone(cfg.Timezone)
	if mounts, err := e.Store.ListMounts(); err == nil {
		for _, m := range mounts {
			if m.DailyMaxFiles <= 0 || cfg.NewDramaReservePct <= 0 {
				newBudget[m.ID] = -1
				continue
			}
			pct := cfg.NewDramaReservePct
			if pct > 100 {
				pct = 100
			}
			allow := m.DailyMaxFiles * pct / 100
			usage, _ := e.Store.GetDailyQuota(today, m.ID)
			left := allow - usage.NewCount
			if left < 0 {
				left = 0
			}
			newBudget[m.ID] = left
		}
	}

	cli := source.NewClient(cfg)
	const maxTicketsPerRun = 400
	made := 0

	add := func(item DiffItem, rule config.SyncRule, prof config.NamingProfile, targetDir, title, status string, eps map[int]source.DramaEpisode, limit int) int {
		emitted := 0
		prio := 100 + item.StepOrder*10
		if item.ActionType == "update" && item.InTargetDir {
			prio -= 5
		}
		for ep := item.FromEpisode; ep <= item.ToEpisode; ep++ {
			if ctx.Err() != nil || made >= maxTicketsPerRun || (limit >= 0 && emitted >= limit) {
				return emitted
			}
			info, ok := eps[ep]
			if !ok {
				continue
			}
			fp := fmt.Sprintf("drama:%d:%s:%d", rule.ID, item.DramaID, ep)
			if e.Store.HasCompletedFingerprint(fp) || e.Store.HasActiveFingerprint(fp) {
				continue
			}
			fileName := naming.EpisodeFileName(prof, title, status, ep, ".mp4")
			if !isVideoFile(fileName) {
				fileName += ".mp4"
			}
			if _, err := e.Store.UpsertTicket(config.TransportTicket{
				Fingerprint:   fp,
				RuleID:        rule.ID,
				TargetMountID: rule.TargetMountID,
				ActionType:    item.ActionType,
				Priority:      prio,
				Title:         fmt.Sprintf("%s 第%03d集", title, ep),
				EpisodeNo:     ep,
				DramaID:       item.DramaID,
				SourceURL:     info.PlayURL,
				ExpectedSize:  info.SizeBytes,
				TargetPath:    store.CleanRemotePath(path.Join(targetDir, fileName)),
				State:         "queued",
			}); err != nil {
				continue
			}
			made++
			emitted++
		}
		return emitted
	}

	for _, item := range plan.Updates {
		rule, ok := ruleMap[item.RuleID]
		if !ok || item.DramaID == "" || item.FromEpisode <= 0 || item.ToEpisode < item.FromEpisode {
			continue
		}
		targetDir := store.CleanRemotePath(item.TargetPath)
		if targetDir == "/" {
			continue
		}
		title, status := item.Title, "连载中"
		if cd, ok := cloudByID[item.DramaID]; ok {
			if cd.Title != "" {
				title = cd.Title
			}
			if cd.Status == "completed" {
				status = "已完结"
			}
		}
		eps, err := fetchEpisodeMap(ctx, cli, item.DramaID)
		if err != nil {
			e.Log("WARN", "追更", "[%s] 获取分集列表失败：%v", title, err)
			continue
		}
		emitted := add(item, rule, profileMap[rule.NamingProfileID], targetDir, title, status, eps, -1)
		e.Log("INFO", "追更", "[%s] 已生成 %d 张追更运输单（第 %d~%d 集）", title, emitted, item.FromEpisode, item.ToEpisode)
	}

	for _, item := range plan.NewDramas {
		rule, ok := ruleMap[item.RuleID]
		if !ok || item.DramaID == "" || item.ToEpisode <= 0 {
			continue
		}
		cd, ok := cloudByID[item.DramaID]
		if !ok {
			continue
		}
		budget, knownMount := newBudget[rule.TargetMountID]
		if !knownMount {
			budget = -1
		}
		title, status := item.Title, "连载中"
		if cd.Title != "" {
			title = cd.Title
		}
		if cd.Status == "completed" {
			status = "已完结"
		}
		if budget == 0 {
			e.Log("INFO", "追更", "今日新剧保底名额已用完（%d%%），本轮停止继续补新", cfg.NewDramaReservePct)
			break
		}
		prof := profileMap[rule.NamingProfileID]
		targetDir := store.CleanRemotePath(path.Join(rule.TargetPath, naming.FolderName(prof, title, status)))
		eps, err := fetchEpisodeMap(ctx, cli, item.DramaID)
		if err != nil {
			e.Log("WARN", "追更", "[%s] 获取分集列表失败：%v", title, err)
			continue
		}
		newItem := DiffItem{
			ActionType:  "new",
			RuleID:      item.RuleID,
			StepOrder:   item.StepOrder,
			DramaID:     item.DramaID,
			FromEpisode: 1,
			ToEpisode:   item.ToEpisode,
		}
		emitted := add(newItem, rule, prof, targetDir, title, status, eps, budget)
		if budget > 0 {
			newBudget[rule.TargetMountID] = budget - emitted
		}
		e.Log("INFO", "追更", "[%s] 新剧已生成 %d 张补新运输单（源站共 %d 集）", title, emitted, item.ToEpisode)
	}
}

func (e *Engine) RefreshStatus() (RefreshProgress, RefreshProgress) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cloudTask, e.localTask
}

// StartCloudRefresh 后台异步刷新视频源清单（full=false 仅刷前5页快速追新；full=true 全量翻页）
func (e *Engine) StartCloudRefresh(full bool) error {
	e.mu.Lock()
	if e.cloudTask.Running {
		e.mu.Unlock()
		return errors.New("视频源清单正在拉取中，请等待当前进度完成")
	}
	mode := "fast"
	label := "快速刷新（前 5 页最新）"
	maxOverride := 5
	if full {
		mode = "full"
		label = "全量强制刷新"
		maxOverride = 0
	}
	e.cloudTask = RefreshProgress{
		Running: true,
		Kind:    "cloud",
		Mode:    mode,
		Message: "正在连接短剧资源站，准备" + label + "...",
	}
	e.mu.Unlock()

	go func() {
		cfg, err := e.Store.LoadSettings()
		if err != nil {
			e.mu.Lock()
			e.cloudTask.Running = false
			e.cloudTask.Error = err.Error()
			e.cloudTask.FinishedAt = time.Now().Format("15:04:05")
			e.mu.Unlock()
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		n, err := RefreshCloudCatalogWithProgress(ctx, e.Store, cfg, maxOverride, func(page, totalPages, fetched int) {
			e.mu.Lock()
			e.cloudTask.Current = page
			e.cloudTask.Total = totalPages
			e.cloudTask.Fetched = fetched
			e.cloudTask.Message = fmt.Sprintf("正在%s：第 %d / %d 页 · 已获取 %d 部", label, page, totalPages, fetched)
			e.mu.Unlock()
		})
		e.mu.Lock()
		e.cloudTask.Running = false
		e.cloudTask.FinishedAt = time.Now().Format("15:04:05")
		if err != nil {
			e.cloudTask.Error = err.Error()
			e.cloudTask.Message = "拉取失败：" + err.Error()
		} else {
			e.cloudTask.Fetched = n
			e.cloudTask.Error = ""
			e.cloudTask.Message = fmt.Sprintf("%s完成，本次获取 %d 部", label, n)
		}
		e.mu.Unlock()
		if err != nil {
			e.Log("ERROR", "盘点", "视频源清单%s失败：%v", label, err)
		} else {
			e.Log("INFO", "盘点", "视频源清单%s完成，共获取 %d 部", label, n)
		}
	}()
	return nil
}

// StartLocalScan 后台异步核对 OpenList 本地目录清单
func (e *Engine) StartLocalScan(force bool) error {
	e.mu.Lock()
	if e.localTask.Running {
		e.mu.Unlock()
		return errors.New("正在核对 OpenList 网盘目录，请稍候")
	}
	mode := "incremental"
	if force {
		mode = "full"
	}
	e.localTask = RefreshProgress{
		Running: true,
		Kind:    "local",
		Mode:    mode,
		Message: "正在连接 OpenList 读取挂载目录...",
	}
	e.mu.Unlock()

	go func() {
		cfg, _ := e.Store.LoadSettings()
		e.OpenList.UpdateCredentials(cfg.OpenListURL, cfg.OpenListUsername, cfg.OpenListPassword, cfg.OpenListToken)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		n, err := ScanLocalMountsWithProgress(ctx, e.Store, e.OpenList, force, func(done, total int, cur string) {
			e.mu.Lock()
			e.localTask.Current = done
			e.localTask.Total = total
			e.localTask.Fetched = done
			e.localTask.Message = fmt.Sprintf("正在核对 OpenList 目录：%d / %d · %s", done, total, cur)
			e.mu.Unlock()
		})
		e.mu.Lock()
		e.localTask.Running = false
		e.localTask.FinishedAt = time.Now().Format("15:04:05")
		if err != nil {
			e.localTask.Error = err.Error()
			e.localTask.Message = "核对失败：" + err.Error()
		} else {
			e.localTask.Fetched = n
			e.localTask.Error = ""
			e.localTask.Message = fmt.Sprintf("OpenList 网盘核对完成，共更新 %d 个短剧文件夹", n)
		}
		e.mu.Unlock()
		if err != nil {
			e.Log("ERROR", "盘点", "OpenList 网盘核对失败：%v", err)
		} else {
			e.Log("INFO", "盘点", "OpenList 网盘清单核对完成，更新目录 %d 个", n)
		}
	}()
	return nil
}
