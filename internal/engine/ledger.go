package engine

import (
	"context"
	"fmt"
	"path"
	"sort"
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
	NormalizedKey string `json:"normalized_key,omitempty"`
	Detail        string `json:"detail"`
	SourcePath    string `json:"source_path"`
	TargetPath    string `json:"target_path"`
	DramaID       string `json:"drama_id"`
	FromEpisode   int    `json:"from_episode"`
	ToEpisode     int    `json:"to_episode"`
	SizeBytes     int64  `json:"size_bytes"`
	InTargetDir   bool   `json:"in_target_dir"`  // 追更项是否已在目标目录（true=优先更新）
	PriorityBoost bool   `json:"priority_boost"` // 搬运项是否为刚更新过的短剧（true=优先搬运拼凑）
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

// DirInventoryGroup 单个 OpenList 挂载目录的独立清单
type DirInventoryGroup struct {
	DirPath string             `json:"dir_path"`
	Count   int                `json:"count"`
	Items   []config.LocalItem `json:"items"`
}

// MergedDramaItem OpenList 多目录合并汇总后的单部短剧记录
type MergedDramaItem struct {
	Title         string   `json:"title"`
	NormalizedKey string   `json:"normalized_key"`
	EpisodeCount  int      `json:"episode_count"`
	CloudEpisodes int      `json:"cloud_episodes"`
	Status        string   `json:"status"`
	Locations     []string `json:"locations"`
	PrimaryPath   string   `json:"primary_path"`
}

// LedgerOverview 五张透明清单总览（纯读本地数据库，0 次网盘接口调用）
type LedgerOverview struct {
	CloudDramas []config.CloudDrama `json:"cloud_dramas"`
	DirGroups   []DirInventoryGroup `json:"dir_groups"`
	MergedItems []MergedDramaItem   `json:"merged_items"`
	UpdateList  []DiffItem          `json:"update_list"`
	NewList     []DiffItem          `json:"new_list"`
}

// RefreshProgress 记录视频源刷新或 OpenList 核对的实时进度
type RefreshProgress struct {
	Running    bool   `json:"running"`
	Kind       string `json:"kind"` // cloud | local
	Mode       string `json:"mode"` // fast | full
	Current    int    `json:"current"`
	Total      int    `json:"total"`
	Fetched    int    `json:"fetched"`
	Message    string `json:"message"`
	Error      string `json:"error"`
	FinishedAt string `json:"finished_at"`
}

// RefreshCloudCatalog 刷新清单 B（纯外部请求，绝不触碰网盘）
func RefreshCloudCatalog(ctx context.Context, st *store.Store, cfg config.SystemSettings) (int, error) {
	return RefreshCloudCatalogWithProgress(ctx, st, cfg, 0, nil)
}

func RefreshCloudCatalogWithProgress(ctx context.Context, st *store.Store, cfg config.SystemSettings, maxPageOverride int, onProgress func(page, totalPages, fetched int)) (int, error) {
	cli := source.NewClient(cfg)
	dramas, err := cli.FetchCatalogWithProgress(ctx, maxPageOverride, onProgress)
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
	return ScanLocalMountsWithProgress(ctx, st, ol, forceFull, nil)
}

func ScanLocalMountsWithProgress(ctx context.Context, st *store.Store, ol *openlist.Client, forceFull bool, onProgress func(done, total int, currentDir string)) (int, error) {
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
	for idxTgt, tgt := range targets {
		entries, err := ol.ListDir(ctx, tgt.rootPath, forceFull)
		if err != nil {
			return scanned, err
		}
		totalDirs := 0
		for _, en := range entries {
			if en.IsDir && !strings.HasPrefix(en.Name, "_trash") {
				totalDirs++
			}
		}
		seenPaths := make(map[string]struct{}, totalDirs)
		curIdx := 0
		for _, entry := range entries {
			if !entry.IsDir {
				continue
			}
			if strings.HasPrefix(entry.Name, "_trash") {
				continue
			}
			fullPath := store.CleanRemotePath(path.Join(tgt.rootPath, entry.Name))
			seenPaths[fullPath] = struct{}{}
			prev, hasPrev := existMap[fullPath]
			if !forceFull && hasPrev && prev.Status == "completed" {
				curIdx++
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
			curIdx++
			if onProgress != nil {
				onProgress(curIdx, totalDirs, fmt.Sprintf("[%d/%d] %s", idxTgt+1, len(targets), entry.Name))
			}
		}
		// 清理该根目录下在网盘里已被删除/搬走的幽灵目录记录
		_, _ = st.DeleteStaleLocalItemsUnderDir(tgt.rootPath, seenPaths)
	}
	return scanned, nil
}

// isUnderDir 判断 remotePath 是否位于 baseDir 目录内
func isUnderDir(remotePath, baseDir string) bool {
	cPath := store.CleanRemotePath(remotePath)
	cBase := store.CleanRemotePath(baseDir)
	if cBase == "/" {
		return true
	}
	return cPath == cBase || strings.HasPrefix(cPath, cBase+"/")
}

// BuildLedgerOverview 构建 5 张全透明清单（视频源 / 各目录分清单 / 合并汇总 / 待更新 / 新下载），纯读 SQLite 零扫盘
func BuildLedgerOverview(st *store.Store) (*LedgerOverview, error) {
	cfg, _ := st.LoadSettings()
	localItems, err := st.ListLocalItems()
	if err != nil {
		return nil, err
	}
	cloudDramas, err := st.ListCloudDramas()
	if err != nil {
		return nil, err
	}
	rules, _ := st.ListRules()

	// 1. 确定目标追更目录（用于判断哪部剧已在目标目录，需要优先更新）
	targetDramaDir := ""
	var dramaRule *config.SyncRule
	for i := range rules {
		if rules[i].Enabled && (rules[i].TaskType == "drama_update" || rules[i].TaskType == "drama_track" || rules[i].TaskType == "drama_new") {
			if dramaRule == nil {
				dramaRule = &rules[i]
			}
			if rules[i].TargetPath != "" && rules[i].TargetPath != "/" {
				targetDramaDir = store.CleanRemotePath(rules[i].TargetPath)
				break
			}
		}
	}

	// 2. 按配置的 OpenList 目录拆出「各目录分清单」
	dirList := cfg.InventoryDirs
	if len(dirList) == 0 {
		seen := map[string]bool{}
		for _, it := range localItems {
			parent := store.CleanRemotePath(path.Dir(it.RemotePath))
			if !seen[parent] {
				seen[parent] = true
				dirList = append(dirList, parent)
			}
		}
		sort.Strings(dirList)
	}
	groups := make([]DirInventoryGroup, 0, len(dirList))
	for _, dir := range dirList {
		cleanDir := store.CleanRemotePath(dir)
		g := DirInventoryGroup{DirPath: cleanDir, Items: []config.LocalItem{}}
		for _, it := range localItems {
			if store.CleanRemotePath(path.Dir(it.RemotePath)) == cleanDir || isUnderDir(it.RemotePath, cleanDir) {
				g.Items = append(g.Items, it)
			}
		}
		g.Count = len(g.Items)
		groups = append(groups, g)
	}

	// 3. 构建「合并汇总清单」（按去备注后的 NormalizedKey 去重整合）
	cloudByKey := make(map[string]config.CloudDrama, len(cloudDramas))
	for _, cd := range cloudDramas {
		cloudByKey[cd.NormalizedKey] = cd
	}
	mergedMap := make(map[string]*MergedDramaItem)
	localBestByKey := make(map[string]config.LocalItem)
	localByDramaID := make(map[string]config.LocalItem)

	for _, it := range localItems {
		m, ok := mergedMap[it.NormalizedKey]
		if !ok {
			m = &MergedDramaItem{
				Title:         it.Title,
				NormalizedKey: it.NormalizedKey,
				EpisodeCount:  it.EpisodeCount,
				Status:        it.Status,
				PrimaryPath:   it.RemotePath,
			}
			if cd, hit := cloudByKey[it.NormalizedKey]; hit {
				m.CloudEpisodes = cd.TotalEpisodes
			}
			mergedMap[it.NormalizedKey] = m
		}
		parent := store.CleanRemotePath(path.Dir(it.RemotePath))
		dupLoc := false
		for _, loc := range m.Locations {
			if loc == parent {
				dupLoc = true
				break
			}
		}
		if !dupLoc {
			m.Locations = append(m.Locations, parent)
		}
		if it.EpisodeCount > m.EpisodeCount {
			m.EpisodeCount = it.EpisodeCount
		}
		if it.Status == "completed" {
			m.Status = "completed"
		}
		// 若已在目标目录，优先把主路径指向目标目录
		if targetDramaDir != "" && isUnderDir(it.RemotePath, targetDramaDir) {
			m.PrimaryPath = it.RemotePath
		}

		prev, hasPrev := localBestByKey[it.NormalizedKey]
		if !hasPrev ||
			(targetDramaDir != "" && isUnderDir(it.RemotePath, targetDramaDir) && !isUnderDir(prev.RemotePath, targetDramaDir)) ||
			it.EpisodeCount > prev.EpisodeCount {
			localBestByKey[it.NormalizedKey] = it
		}
		if it.SourceDramaID != "" {
			localByDramaID[it.SourceDramaID] = it
		}
	}

	mergedList := make([]MergedDramaItem, 0, len(mergedMap))
	for _, m := range mergedMap {
		// 以视频源清单状态 + 集数比对为准；仅在视频源查不到该老剧时才退回参考文件夹名
		if cd, hit := cloudByKey[m.NormalizedKey]; hit {
			m.CloudEpisodes = cd.TotalEpisodes
			if cd.Status == "completed" && cd.TotalEpisodes > 0 && m.EpisodeCount >= cd.TotalEpisodes {
				m.Status = "completed"
			} else {
				m.Status = "ongoing"
			}
		}
		mergedList = append(mergedList, *m)
	}
	sort.Slice(mergedList, func(i, j int) bool { return mergedList[i].Title < mergedList[j].Title })

	// 4. 计算「待更新清单」与「新下载清单」
	updates := make([]DiffItem, 0)
	newList := make([]DiffItem, 0)
	for _, cd := range cloudDramas {
		loc, found := localByDramaID[cd.DramaID]
		if !found {
			loc, found = localBestByKey[cd.NormalizedKey]
		}
		if found {
			if loc.Blacklisted || cd.TotalEpisodes <= loc.EpisodeCount {
				continue
			}
			inTarget := targetDramaDir == "" || isUnderDir(loc.RemotePath, targetDramaDir)
			locHint := "已在目标目录（优先更新）"
			if !inTarget {
				locHint = "仍在待搬运目录（次优更新，新集直传目标目录）"
			}
			updates = append(updates, DiffItem{
				ActionType:    "update",
				Title:         cd.Title,
				NormalizedKey: cd.NormalizedKey,
				Detail:        fmt.Sprintf("%s · 本地 %d 集 → 云端 %d 集（缺 %d 集）", locHint, loc.EpisodeCount, cd.TotalEpisodes, cd.TotalEpisodes-loc.EpisodeCount),
				SourcePath:    loc.RemotePath,
				TargetPath:    loc.RemotePath,
				DramaID:       cd.DramaID,
				FromEpisode:   loc.EpisodeCount + 1,
				ToEpisode:     cd.TotalEpisodes,
				InTargetDir:   inTarget,
			})
		} else {
			newList = append(newList, DiffItem{
				ActionType:    "new",
				Title:         cd.Title,
				NormalizedKey: cd.NormalizedKey,
				Detail:        fmt.Sprintf("云端共 %d 集（%s）", cd.TotalEpisodes, statusLabelCN(cd.Status)),
				DramaID:       cd.DramaID,
				FromEpisode:   1,
				ToEpisode:     cd.TotalEpisodes,
			})
		}
	}

	// 待更新清单排序：已在目标目录的排前面，仍在旧目录的排后面
	sort.SliceStable(updates, func(i, j int) bool {
		if updates[i].InTargetDir != updates[j].InTargetDir {
			return updates[i].InTargetDir
		}
		return updates[i].Title < updates[j].Title
	})

	return &LedgerOverview{
		CloudDramas: cloudDramas,
		DirGroups:   groups,
		MergedItems: mergedList,
		UpdateList:  updates,
		NewList:     newList,
	}, nil
}

func statusLabelCN(st string) string {
	if st == "completed" {
		return "已完结"
	}
	return "连载中"
}

// RenderInventoryMarkdown 把 SQLite 里的本地总库存渲染为可读的 Markdown 总清单
func RenderInventoryMarkdown(st *store.Store) string {
	ov, err := BuildLedgerOverview(st)
	if err != nil {
		return "# 生成清单失败\n"
	}
	var b strings.Builder
	b.WriteString("# 我的短剧总库存清单\n\n")
	b.WriteString(fmt.Sprintf("- **云端视频源**：%d 部\n", len(ov.CloudDramas)))
	b.WriteString(fmt.Sprintf("- **OpenList 合并汇总**：%d 部（分布在 %d 个目录）\n", len(ov.MergedItems), len(ov.DirGroups)))
	b.WriteString(fmt.Sprintf("- **待更新清单**：%d 部 · **新下载清单**：%d 部\n", len(ov.UpdateList), len(ov.NewList)))
	b.WriteString(fmt.Sprintf("- **生成时间**：%s\n\n", time.Now().Format("2006-01-02 15:04:05")))

	b.WriteString("## 一、OpenList 合并汇总清单\n\n")
	b.WriteString("| 剧名 | 所在目录 | 已存 / 云端 | 状态 |\n| :--- | :--- | :--- | :--- |\n")
	for _, it := range ov.MergedItems {
		cloudStr := "-"
		if it.CloudEpisodes > 0 {
			cloudStr = fmt.Sprintf("%d 集", it.CloudEpisodes)
		}
		b.WriteString(fmt.Sprintf("| %s | %s | %d 集 / %s | %s |\n",
			it.Title, strings.Join(it.Locations, "、"), it.EpisodeCount, cloudStr, statusLabelCN(it.Status)))
	}

	if len(ov.UpdateList) > 0 {
		b.WriteString("\n## 二、待更新清单（目标目录优先）\n\n")
		b.WriteString("| 剧名 | 优先级 | 缺集情况 |\n| :--- | :--- | :--- |\n")
		for _, u := range ov.UpdateList {
			prio := "次优（待搬运目录）"
			if u.InTargetDir {
				prio = "优先（已在目标目录）"
			}
			b.WriteString(fmt.Sprintf("| %s | %s | 第 %d ~ %d 集 |\n", u.Title, prio, u.FromEpisode, u.ToEpisode))
		}
	}
	return b.String()
}

// ComputeDiffPlan 按用户步骤编排顺序（StepOrder ASC）比对来源清单与总库存清单，
// 并落实「追更优先目标目录 + 搬运优先拼凑刚更新过的短剧」智能优先级。
func ComputeDiffPlan(ctx context.Context, st *store.Store, ol *openlist.Client, cfg config.SystemSettings) (*DiffPlan, error) {
	rules, err := st.ListRules()
	if err != nil {
		return nil, err
	}
	profiles, _ := st.ListNamingProfiles()
	profileMap := make(map[int64]config.NamingProfile, len(profiles))
	for _, p := range profiles {
		profileMap[p.ID] = p
	}
	localItems, _ := st.ListLocalItems()
	cloudDramas, _ := st.ListCloudDramas()

	// 先找出目标短剧目录，便于判断哪些本地剧已在目标目录
	dramaTargetDir := ""
	for _, r := range rules {
		if r.Enabled && (r.TaskType == "drama_update" || r.TaskType == "drama_track" || r.TaskType == "drama_new") && r.TargetPath != "" && r.TargetPath != "/" {
			dramaTargetDir = store.CleanRemotePath(r.TargetPath)
			break
		}
	}

	localByKey := make(map[string]config.LocalItem)
	localByDramaID := make(map[string]config.LocalItem)
	for _, it := range localItems {
		prev, ok := localByKey[it.NormalizedKey]
		if !ok ||
			(dramaTargetDir != "" && isUnderDir(it.RemotePath, dramaTargetDir) && !isUnderDir(prev.RemotePath, dramaTargetDir)) ||
			it.EpisodeCount > prev.EpisodeCount {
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
	// 记录本轮追更过的短剧 NormalizedKey -> 目标目录路径，供后续搬运步骤优先搬运并自动合并到同一文件夹
	updatedDramaTargetDir := map[string]string{}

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
			var stepUpdates []DiffItem
			ruleTarget := store.CleanRemotePath(r.TargetPath)
			prof := profileMap[r.NamingProfileID]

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
					inTarget := ruleTarget == "/" || isUnderDir(loc.RemotePath, ruleTarget)
					dstDir := loc.RemotePath
					detailPrefix := "已在目标目录（优先）"
					if !inTarget && ruleTarget != "/" {
						// 仍在旧目录待搬运的短剧：新集直接下载到目标目录，避免往旧盘写数据
						dstDir = store.CleanRemotePath(path.Join(ruleTarget, naming.FolderName(prof, cd.Title, statusLabelCN(cd.Status))))
						detailPrefix = "在待搬运目录（次优·新集直传目标盘）"
					}
					updatedDramaTargetDir[cd.NormalizedKey] = dstDir
					stepUpdates = append(stepUpdates, DiffItem{
						ActionType:    "update",
						RuleID:        r.ID,
						StepOrder:     order,
						TargetMountID: r.TargetMountID,
						Title:         cd.Title,
						NormalizedKey: cd.NormalizedKey,
						Detail:        fmt.Sprintf("%s · 本地 %d 集 → 云端 %d 集（补齐 %d 集）", detailPrefix, loc.EpisodeCount, cd.TotalEpisodes, cd.TotalEpisodes-loc.EpisodeCount),
						SourcePath:    loc.RemotePath,
						TargetPath:    dstDir,
						DramaID:       cd.DramaID,
						FromEpisode:   loc.EpisodeCount + 1,
						ToEpisode:     cd.TotalEpisodes,
						InTargetDir:   inTarget,
					})
				}
			}
			// 目标目录里的短剧排最前，旧目录里的排后面
			sort.SliceStable(stepUpdates, func(i, j int) bool {
				if stepUpdates[i].InTargetDir != stepUpdates[j].InTargetDir {
					return stepUpdates[i].InTargetDir
				}
				return stepUpdates[i].Title < stepUpdates[j].Title
			})
			plan.Updates = append(plan.Updates, stepUpdates...)
			plan.OrderedQueue = append(plan.OrderedQueue, stepUpdates...)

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
							NormalizedKey: cd.NormalizedKey,
							Detail:        fmt.Sprintf("云端新剧（共 %d 集），自动建「剧名【状态】」目录并写 README.md", cd.TotalEpisodes),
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
						NormalizedKey: cd.NormalizedKey,
						Detail:        fmt.Sprintf("云端新剧（共 %d 集），自动建「剧名【状态】」目录并写 README.md", cd.TotalEpisodes),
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
			var stepMoves []DiffItem
			// 收集目标目录里已存在的短剧文件夹映射（解决跨天续传时 B 盘分裂出 [连载中]/[已完结] 两个壳的问题）
			existingInTarget := make(map[string]string)
			cleanRuleTarget := store.CleanRemotePath(r.TargetPath)
			for _, it := range localItems {
				if cleanRuleTarget != "/" && isUnderDir(it.RemotePath, cleanRuleTarget) && it.RemotePath != cleanRuleTarget {
					if _, exists := existingInTarget[it.NormalizedKey]; !exists || it.Status == "completed" {
						existingInTarget[it.NormalizedKey] = it.RemotePath
					}
				}
			}
			scanMoveDir(ctx, ol, st, r, order, r.SourcePath, 0, updatedDramaTargetDir, existingInTarget, &stepMoves, plan)
			// 刚在追更步骤里更新过的短剧排最前面，优先搬到目标盘尽快拼凑成整套！
			sort.SliceStable(stepMoves, func(i, j int) bool {
				if stepMoves[i].PriorityBoost != stepMoves[j].PriorityBoost {
					return stepMoves[i].PriorityBoost
				}
				return stepMoves[i].SourcePath < stepMoves[j].SourcePath
			})
			plan.Moves = append(plan.Moves, stepMoves...)
			plan.OrderedQueue = append(plan.OrderedQueue, stepMoves...)

		case "rename_code":
			scanCodeRenameDir(ctx, ol, r, order, r.SourcePath, 0, plan)
		}
	}

	plan.Summary = fmt.Sprintf("追更 %d 部 · 搬家 %d 项 · 补新 %d 部 · 番号原地改名 %d 项（跳过目录 %d 个、过滤 %d 个）",
		len(plan.Updates), len(plan.Moves), len(plan.NewDramas), len(plan.CodeRenames), plan.SkippedDirs, plan.SkippedFilter)
	return plan, nil
}

func scanMoveDir(ctx context.Context, ol *openlist.Client, st *store.Store, r config.SyncRule, order int, dirPath string, depth int, updatedDramaTargetDir, existingInTarget map[string]string, stepMoves *[]DiffItem, plan *DiffPlan) {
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
				scanMoveDir(ctx, ol, st, r, order, srcFull, depth+1, updatedDramaTargetDir, existingInTarget, stepMoves, plan)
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

		// 检查该文件所属的短剧文件夹是否刚刚被追更过：如果是，优先搬运并自动对齐目标文件夹名
		boost := false
		dstPath := r.TargetPath
		detail := fmt.Sprintf("搬家 [%s]：%s → %s", r.Name, srcFull, r.TargetPath)
		if sub := relativeSubDir(r.SourcePath, srcFull); sub != "" {
			topFolder := strings.Split(sub, "/")[0]
			key := naming.NormalizeKey(naming.CleanDramaTitle(topFolder))
			if mergedDir, hit := updatedDramaTargetDir[key]; hit && mergedDir != "" {
				boost = true
				dstPath = mergedDir
				detail = fmt.Sprintf("【优先拼凑·刚追更过】%s → %s", srcFull, mergedDir)
			} else if existDir, hit := existingInTarget[key]; hit && existDir != "" {
				dstPath = existDir
				detail = fmt.Sprintf("【自动合并至已有目录】%s → %s", srcFull, existDir)
			}
		}

		*stepMoves = append(*stepMoves, DiffItem{
			ActionType:    "move",
			RuleID:        r.ID,
			StepOrder:     order,
			TargetMountID: r.TargetMountID,
			Title:         entry.Name,
			Detail:        detail,
			SourcePath:    srcFull,
			TargetPath:    dstPath,
			SizeBytes:     entry.Size,
			PriorityBoost: boost,
		})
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
