package engine

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
	"github.com/guihuatu2022/2027-openlist-helper/internal/openlist"
	"github.com/guihuatu2022/2027-openlist-helper/internal/source"
	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

type DiffItem struct {
	ActionType    string `json:"action_type"` // update | move | new | rename_code
	RuleID        int64  `json:"rule_id"`
	StepOrder     int    `json:"step_order"`
	TargetMountID int64  `json:"target_mount_id"`
	Title         string `json:"title"`
	Detail        string `json:"detail"`
	SourcePath    string `json:"source_path"`
	TargetPath    string `json:"target_path"`
	DramaID       string `json:"drama_id"`
	FromEpisode   int    `json:"from_episode"`
	ToEpisode     int    `json:"to_episode"`
	SizeBytes     int64  `json:"size_bytes"`
}

type DiffPlan struct {
	GeneratedAt   string     `json:"generated_at"`
	Updates       []DiffItem `json:"updates"`
	Moves         []DiffItem `json:"moves"`
	NewDramas     []DiffItem `json:"new_dramas"`
	CodeRenames   []DiffItem `json:"code_renames"`
	OrderedQueue  []DiffItem `json:"ordered_queue"`
	ModuleOrder   []string   `json:"module_order"`
	SkippedDirs   int        `json:"skipped_dirs"`
	SkippedFilter int        `json:"skipped_filter"`
	Summary       string     `json:"summary"`
}

// RefreshCloudCatalog 刷新清单 B（纯外部请求，绝不触碰网盘）
func RefreshCloudCatalog(ctx context.Context, st *store.Store, cfg config.SystemSettings) (int, error) {
	cli := source.NewClient(cfg)
	dramas, err := cli.FetchCatalog(ctx)
	if err != nil {
		return 0, err
	}
	for _, d := range dramas {
		d.NormalizedKey = naming.NormalizeKey(d.Title)
		if err := st.UpsertCloudDrama(d); err != nil {
			return 0, err
		}
	}
	return len(dramas), nil
}

type scanTarget struct {
	mountID  int64
	rootPath string
}

// ScanLocalMounts 低频免扫策略刷新总库存清单 A：支持多目录整合扫描，已完结冷剧免重扫
func ScanLocalMounts(ctx context.Context, st *store.Store, ol *openlist.Client, forceFull bool) (int, error) {
	cfg, _ := st.LoadSettings()
	mounts, err := st.ListMounts()
	if err != nil {
		return 0, err
	}
	existing, _ := st.ListLocalItems()
	existMap := make(map[string]config.LocalItem, len(existing))
	for _, it := range existing {
		existMap[it.RemotePath] = it
	}

	var targets []scanTarget
	if len(cfg.InventoryDirs) > 0 {
		for _, dir := range cfg.InventoryDirs {
			clean := store.CleanRemotePath(dir)
			if clean == "/" {
				continue
			}
			var matchedMountID int64
			for _, m := range mounts {
				if m.Enabled && strings.HasPrefix(clean+"/", store.CleanRemotePath(m.RootPath)+"/") {
					matchedMountID = m.ID
					break
				}
			}
			targets = append(targets, scanTarget{mountID: matchedMountID, rootPath: clean})
		}
	} else {
		for _, m := range mounts {
			if !m.Enabled {
				continue
			}
			if cooling, _ := IsMountCoolingDown(&m); cooling {
				continue
			}
			targets = append(targets, scanTarget{mountID: m.ID, rootPath: store.CleanRemotePath(m.RootPath)})
		}
	}

	scanned := 0
	for _, tgt := range targets {
		entries, err := ol.ListDir(ctx, tgt.rootPath, forceFull)
		if err != nil {
			return scanned, err
		}
		for _, entry := range entries {
			if !entry.IsDir {
				continue
			}
			if strings.HasPrefix(entry.Name, "_trash") {
				continue
			}
			fullPath := store.CleanRemotePath(path.Join(tgt.rootPath, entry.Name))
			prev, hasPrev := existMap[fullPath]
			if !forceFull && hasPrev && prev.Status == "completed" {
				continue
			}

			epCount := prev.EpisodeCount
			status := "ongoing"
			if strings.Contains(entry.Name, "完结") || strings.Contains(entry.Name, "完結") || strings.Contains(entry.Name, "全集") {
				status = "completed"
			}
			if forceFull || !hasPrev || status == "ongoing" {
				if files, err := ol.ListDir(ctx, fullPath, false); err == nil {
					cnt := 0
					for _, f := range files {
						if !f.IsDir && isVideoFile(f.Name) {
							cnt++
						}
					}
					epCount = cnt
				}
			}

			title := naming.CleanDramaTitle(naming.ResolveDramaTitle(fullPath))
			if title == "" {
				title = naming.ResolveDramaTitle(fullPath)
			}
			_ = st.UpsertLocalItem(config.LocalItem{
				MountID:       tgt.mountID,
				Title:         title,
				NormalizedKey: naming.NormalizeKey(title),
				RemotePath:    fullPath,
				EpisodeCount:  epCount,
				Status:        status,
				SourceDramaID: prev.SourceDramaID,
				Pinned:        prev.Pinned,
				Blacklisted:   prev.Blacklisted,
			})
			scanned++
		}
	}
	return scanned, nil
}

// RenderInventoryMarkdown 把 SQLite 里的本地总库存渲染为可读的 Markdown 总清单
func RenderInventoryMarkdown(st *store.Store) string {
	cfg, _ := st.LoadSettings()
	items, _ := st.ListLocalItems()
	clouds, _ := st.ListCloudDramas()
	cloudByKey := make(map[string]config.CloudDrama, len(clouds))
	for _, c := range clouds {
		cloudByKey[c.NormalizedKey] = c
	}

	ongoing, completed := 0, 0
	for _, it := range items {
		if it.Status == "completed" {
			completed++
		} else {
			ongoing++
		}
	}

	var b strings.Builder
	b.WriteString("# 我的短剧总库存清单\n\n")
	if len(cfg.InventoryDirs) > 0 {
		b.WriteString("- **纳入统计的目录**：" + strings.Join(cfg.InventoryDirs, "、") + "\n")
	}
	b.WriteString(fmt.Sprintf("- **总计收录**：%d 部（连载中 %d 部 / 已完结 %d 部）\n", len(items), ongoing, completed))
	b.WriteString(fmt.Sprintf("- **生成时间**：%s\n\n", time.Now().Format("2006-01-02 15:04:05")))
	b.WriteString("| 网盘文件夹 | 剧名 | 所在目录 | 已存 / 云端 | 状态 |\n")
	b.WriteString("| :--- | :--- | :--- | :--- | :--- |\n")
	for _, it := range items {
		cloudEp := "-"
		if cd, ok := cloudByKey[it.NormalizedKey]; ok && cd.TotalEpisodes > 0 {
			cloudEp = fmt.Sprintf("%d 集", cd.TotalEpisodes)
		}
		stLabel := "连载中"
		if it.Status == "completed" {
			stLabel = "已完结"
		}
		b.WriteString(fmt.Sprintf("| %s | %s | %s | %d 集 / %s | %s |\n",
			path.Base(it.RemotePath), it.Title, path.Dir(it.RemotePath), it.EpisodeCount, cloudEp, stLabel))
	}
	return b.String()
}

// ComputeDiffPlan 按用户步骤编排顺序（StepOrder ASC）比对来源清单与总库存清单
func ComputeDiffPlan(ctx context.Context, st *store.Store, ol *openlist.Client, cfg config.SystemSettings) (*DiffPlan, error) {
	rules, err := st.ListRules()
	if err != nil {
		return nil, err
	}
	localItems, _ := st.ListLocalItems()
	cloudDramas, _ := st.ListCloudDramas()

	localByKey := make(map[string]config.LocalItem)
	localByDramaID := make(map[string]config.LocalItem)
	for _, it := range localItems {
		// 多盘同名剧：优先保留集数更多的那份用于追更参考
		if prev, ok := localByKey[it.NormalizedKey]; !ok || it.EpisodeCount > prev.EpisodeCount {
			localByKey[it.NormalizedKey] = it
		}
		if it.SourceDramaID != "" {
			localByDramaID[it.SourceDramaID] = it
		}
	}

	plan := &DiffPlan{
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05"),
		ModuleOrder: cfg.ModuleOrder,
	}
	if len(plan.ModuleOrder) == 0 {
		plan.ModuleOrder = []string{"update", "move", "new"}
	}

	seenUpdateDrama := map[string]bool{}
	seenNewDrama := map[string]bool{}

	for stepIdx, r := range rules {
		if !r.Enabled {
			continue
		}
		order := r.StepOrder
		if order <= 0 {
			order = stepIdx + 1
		}

		switch r.TaskType {
		case "drama_update", "drama_track":
			for _, cd := range cloudDramas {
				if seenUpdateDrama[cd.DramaID] {
					continue
				}
				loc, found := localByDramaID[cd.DramaID]
				if !found {
					loc, found = localByKey[cd.NormalizedKey]
				}
				if found && !loc.Blacklisted && cd.TotalEpisodes > loc.EpisodeCount {
					seenUpdateDrama[cd.DramaID] = true
					item := DiffItem{
						ActionType:    "update",
						RuleID:        r.ID,
						StepOrder:     order,
						TargetMountID: r.TargetMountID,
						Title:         cd.Title,
						Detail:        fmt.Sprintf("本地 %d 集 → 云端 %d 集（补齐 %d 集）", loc.EpisodeCount, cd.TotalEpisodes, cd.TotalEpisodes-loc.EpisodeCount),
						TargetPath:    loc.RemotePath,
						DramaID:       cd.DramaID,
						FromEpisode:   loc.EpisodeCount + 1,
						ToEpisode:     cd.TotalEpisodes,
					}
					plan.Updates = append(plan.Updates, item)
					plan.OrderedQueue = append(plan.OrderedQueue, item)
				}
			}
			// 兼容旧版 drama_track：同一条规则同时包含追更和补新
			if r.TaskType == "drama_track" {
				for _, cd := range cloudDramas {
					if seenNewDrama[cd.DramaID] {
						continue
					}
					_, found := localByDramaID[cd.DramaID]
					if !found {
						_, found = localByKey[cd.NormalizedKey]
					}
					if !found {
						seenNewDrama[cd.DramaID] = true
						item := DiffItem{
							ActionType:    "new",
							RuleID:        r.ID,
							StepOrder:     order,
							TargetMountID: r.TargetMountID,
							Title:         cd.Title,
							Detail:        fmt.Sprintf("云端新剧（共 %d 集），自动按「剧名【状态】」建目录并写 README.md", cd.TotalEpisodes),
							TargetPath:    r.TargetPath,
							DramaID:       cd.DramaID,
							FromEpisode:   1,
							ToEpisode:     cd.TotalEpisodes,
						}
						plan.NewDramas = append(plan.NewDramas, item)
						plan.OrderedQueue = append(plan.OrderedQueue, item)
					}
				}
			}

		case "drama_new":
			for _, cd := range cloudDramas {
				if seenNewDrama[cd.DramaID] {
					continue
				}
				_, found := localByDramaID[cd.DramaID]
				if !found {
					_, found = localByKey[cd.NormalizedKey]
				}
				if !found {
					seenNewDrama[cd.DramaID] = true
					item := DiffItem{
						ActionType:    "new",
						RuleID:        r.ID,
						StepOrder:     order,
						TargetMountID: r.TargetMountID,
						Title:         cd.Title,
						Detail:        fmt.Sprintf("云端新剧（共 %d 集），自动按「剧名【状态】」建目录并写 README.md", cd.TotalEpisodes),
						TargetPath:    r.TargetPath,
						DramaID:       cd.DramaID,
						FromEpisode:   1,
						ToEpisode:     cd.TotalEpisodes,
					}
					plan.NewDramas = append(plan.NewDramas, item)
					plan.OrderedQueue = append(plan.OrderedQueue, item)
				}
			}

		case "move":
			scanMoveDir(ctx, ol, st, r, order, r.SourcePath, 0, plan)

		case "rename_code":
			scanCodeRenameDir(ctx, ol, r, order, r.SourcePath, 0, plan)
		}
	}

	plan.Summary = fmt.Sprintf("追更 %d 部 · 搬家 %d 项 · 补新 %d 部 · 番号原地改名 %d 项（跳过目录 %d 个、过滤 %d 个）",
		len(plan.Updates), len(plan.Moves), len(plan.NewDramas), len(plan.CodeRenames), plan.SkippedDirs, plan.SkippedFilter)
	return plan, nil
}

func scanMoveDir(ctx context.Context, ol *openlist.Client, st *store.Store, r config.SyncRule, order int, dirPath string, depth int, plan *DiffPlan) {
	if depth > 6 || ctx.Err() != nil {
		return
	}
	entries, err := ol.ListDir(ctx, dirPath, false)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name, "_trash") {
			continue
		}
		srcFull := store.CleanRemotePath(path.Join(dirPath, entry.Name))
		if entry.IsDir {
			if r.Recursive {
				scanMoveDir(ctx, ol, st, r, order, srcFull, depth+1, plan)
			} else {
				plan.SkippedDirs++
			}
			continue
		}
		if !matchExt(r.IncludeExts, entry.Name) {
			plan.SkippedFilter++
			continue
		}
		if r.MinSizeMB > 0 && entry.Size < int64(r.MinSizeMB)*1024*1024 {
			plan.SkippedFilter++
			continue
		}
		fp := fmt.Sprintf("move:%d:%s:%d", r.ID, srcFull, entry.Size)
		if st.HasCompletedFingerprint(fp) {
			continue
		}
		item := DiffItem{
			ActionType:    "move",
			RuleID:        r.ID,
			StepOrder:     order,
			TargetMountID: r.TargetMountID,
			Title:         entry.Name,
			Detail:        fmt.Sprintf("搬家 [%s]：%s → %s", r.Name, srcFull, r.TargetPath),
			SourcePath:    srcFull,
			TargetPath:    r.TargetPath,
			SizeBytes:     entry.Size,
		}
		plan.Moves = append(plan.Moves, item)
		plan.OrderedQueue = append(plan.OrderedQueue, item)
	}
}

func scanCodeRenameDir(ctx context.Context, ol *openlist.Client, r config.SyncRule, order int, dirPath string, depth int, plan *DiffPlan) {
	if depth > 6 || ctx.Err() != nil {
		return
	}
	entries, err := ol.ListDir(ctx, dirPath, false)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name, "_trash") {
			continue
		}
		srcFull := store.CleanRemotePath(path.Join(dirPath, entry.Name))
		if entry.IsDir {
			if r.Recursive {
				scanCodeRenameDir(ctx, ol, r, order, srcFull, depth+1, plan)
			}
			continue
		}
		if !isVideoFile(entry.Name) || strings.HasPrefix(entry.Name, "【") {
			continue
		}
		if naming.ExtractCode(entry.Name) == "" {
			continue
		}
		item := DiffItem{
			ActionType: "rename_code",
			RuleID:     r.ID,
			StepOrder:  order,
			Title:      entry.Name,
			Detail:     fmt.Sprintf("原地识别番号并改中文名：%s", srcFull),
			SourcePath: srcFull,
		}
		plan.CodeRenames = append(plan.CodeRenames, item)
		plan.OrderedQueue = append(plan.OrderedQueue, item)
	}
}

func matchExt(includeExts, name string) bool {
	if strings.TrimSpace(includeExts) == "" {
		return true
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if ext == "" {
		return false
	}
	for _, part := range strings.FieldsFunc(includeExts, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '|' || r == ' ' || r == '\t'
	}) {
		if strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(part), "."), ext) {
			return true
		}
	}
	return false
}

func isVideoFile(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".mp4", ".mkv", ".ts", ".mov", ".avi", ".flv", ".webm", ".m4v":
		return true
	default:
		return false
	}
}
