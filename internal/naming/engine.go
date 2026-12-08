package naming

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

type ResolveInput struct {
	RawFileName string
	ParentDir   string
	Status      string // 连载中 / 已完结
	EpisodeHint int
	TitleHint   string
}

type ResolveResult struct {
	CleanedKey string `json:"cleaned_key"`
	Title      string `json:"title"`
	Actor      string `json:"actor"`
	Code       string `json:"code"`
	EpisodeNo  int    `json:"episode_no"`
	TargetDir  string `json:"target_dir"`
	TargetFile string `json:"target_file"`
	LookupHit  bool   `json:"lookup_hit"`
	Fallback   bool   `json:"fallback"`
	Notes      string `json:"notes"`
}

// 常见短剧繁体转简体映射表（轻量内置，零外部依赖）
var tradToSimp = strings.NewReplacer(
	"國", "国", "龍", "龙", "鳳", "凤", "師", "师", "醫", "医", "戰", "战",
	"神", "神", "愛", "爱", "戀", "恋", "總", "总", "裁", "裁", "閃", "闪",
	"婚", "婚", "寵", "宠", "復", "复", "仇", "仇", "歸", "归", "來", "来",
	"後", "后", "萬", "万", "億", "亿", "無", "无", "雙", "双", "絕", "绝",
	"世", "世", "棄", "弃", "婦", "妇", "逆", "逆", "襲", "袭", "開", "开",
	"局", "局", "覺", "觉", "醒", "醒", "滿", "满", "級", "级", "團", "团",
	"寶", "宝", "媽", "妈", "咪", "咪", "爸", "爸", "爺", "爷", "孫", "孙",
	"記", "记", "傳", "传", "錄", "录", "劇", "剧", "集", "集", "終", "终",
	"結", "结", "連", "连", "載", "载", "歲", "岁", "月", "月", "風", "风",
	"雲", "云", "長", "长", "門", "门", "問", "问", "間", "间", "時", "时",
	"東", "东", "車", "车", "馬", "马", "魚", "鱼", "鳥", "鸟", "華", "华",
	"體", "体", "學", "学", "會", "会", "點", "点", "頭", "头", "見", "见",
	"紅", "红", "藍", "蓝", "綠", "绿", "黃", "黄", "鐵", "铁", "銀", "银",
	"錢", "钱", "錯", "错", "鎮", "镇", "鏡", "镜", "離", "离", "難", "难",
)

var seasonDirRe = regexp.MustCompile(`(?i)^(第?[一二三四五六七八九十\d]+[季部]|S\d{1,2}|Season\s*\d+|上|下|前篇|后篇)$`)
var nonAlnumRe = regexp.MustCompile(`[\s\-_\[\]【】()（）·,.!！?？:：'"]+`)

// statusNoiseRe 匹配标题里的状态噪声（连载中/已完结/全集等），比对清单 A/B 时先剔除，
// 避免「剧名 [连载中]」与「剧名」被当成两部不同的剧。
var statusNoiseRe = regexp.MustCompile(`(?i)连载中|已完结|已完結|完结|完結|全集|全\d+集|更新至\d+集?`)

// CleanDramaTitle 去掉文件夹名里的【连载中】/【已完结】等状态备注，保留可读剧名用于展示与反查
func CleanDramaTitle(raw string) string {
	s := strings.TrimSpace(raw)
	s = regexp.MustCompile(`(?i)[【\[]\s*(连载中|已完结|已完結|完结|完結|全集|更新至\d+集?)\s*[】\]]`).ReplaceAllString(s, "")
	s = statusNoiseRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func NormalizeKey(s string) string {
	s = tradToSimp.Replace(strings.TrimSpace(s))
	s = strings.ToLower(s)
	s = statusNoiseRe.ReplaceAllString(s, "")
	return nonAlnumRe.ReplaceAllString(s, "")
}

// ResolveDramaTitle 处理季/分段目录向上回溯防撞名
func ResolveDramaTitle(dirPath string) string {
	dirPath = strings.TrimRight(dirPath, "/")
	base := path.Base(dirPath)
	parent := path.Base(path.Dir(dirPath))
	if seasonDirRe.MatchString(strings.TrimSpace(base)) && parent != "/" && parent != "." && parent != "" {
		return parent + " " + base
	}
	return base
}

// ApplyProfile 执行独立「清洗 -> 外部反查 -> 命名模板 -> 失败降级兜底」流水线
func ApplyProfile(ctx context.Context, profile config.NamingProfile, in ResolveInput) ResolveResult {
	ext := path.Ext(in.RawFileName)
	stem := strings.TrimSuffix(in.RawFileName, ext)
	if ext == "" {
		ext = ".mp4"
	}

	// 原样模式直接放行
	if profile.Mode == "raw" {
		return ResolveResult{
			CleanedKey: NormalizeKey(stem),
			Title:      stem,
			TargetDir:  in.ParentDir,
			TargetFile: in.RawFileName,
			Notes:      "原样不动套餐：保持原有路径与文件名",
		}
	}

	cleaned := stem
	if profile.ConvertToSimple {
		cleaned = tradToSimp.Replace(cleaned)
	}
	if profile.StripRegex != "" {
		if re, err := regexp.Compile(profile.StripRegex); err == nil {
			cleaned = strings.TrimSpace(re.ReplaceAllString(cleaned, ""))
		}
	}

	res := ResolveResult{
		CleanedKey: NormalizeKey(cleaned),
		Title:      in.TitleHint,
		EpisodeNo:  in.EpisodeHint,
	}
	if res.Title == "" {
		if in.ParentDir != "" {
			res.Title = tradToSimp.Replace(ResolveDramaTitle(in.ParentDir))
		} else {
			res.Title = cleaned
		}
	}

	// 提取关键字段（集数或番号）
	if profile.ExtractRegex != "" {
		if re, err := regexp.Compile(profile.ExtractRegex); err == nil {
			m := re.FindStringSubmatch(cleaned)
			if len(m) >= 2 {
				if profile.Mode == "code" {
					res.Code = strings.ToUpper(m[1])
					res.CleanedKey = res.Code
				} else if n, err := strconv.Atoi(m[1]); err == nil && res.EpisodeNo == 0 {
					res.EpisodeNo = n
				}
			}
		}
	}

	// 外部反查接口（超时 8 秒，失败不阻塞流水线，直接降级兜底）
	if profile.LookupEndpoint != "" {
		queryKey := res.Title
		if profile.Mode == "code" && res.Code != "" {
			queryKey = res.Code
		}
		if info, ok := lookupExternal(ctx, profile.LookupEndpoint, profile.LookupAPIKey, queryKey); ok {
			res.LookupHit = true
			if info.Title != "" {
				res.Title = info.Title
			}
			if info.Actor != "" {
				res.Actor = info.Actor
			}
			if info.Code != "" {
				res.Code = info.Code
			}
			res.Notes = "外部接口反查命中"
		} else {
			res.Fallback = true
			res.Notes = "外部反查未命中，已触发安全兜底策略"
		}
	}

	// 不可识别集数（如花絮/番外）或反查失败兜底
	if profile.Mode == "drama" && res.EpisodeNo <= 0 {
		res.Fallback = true
		res.TargetDir = renderTemplate(profile.FolderTemplate, res, in.Status)
		res.TargetFile = in.RawFileName
		res.Notes = "未识别到集数（可能是花絮/番外），保留原文件名搬运"
		return res
	}
	if profile.Mode == "code" && (res.Code == "" || (profile.LookupEndpoint != "" && !res.LookupHit)) {
		res.Fallback = true
		if profile.FallbackPolicy == "tag_review" {
			res.TargetDir = "[待核对]"
			res.TargetFile = "[待核对] " + in.RawFileName
		} else {
			res.TargetDir = in.ParentDir
			res.TargetFile = in.RawFileName
		}
		return res
	}

	res.TargetDir = sanitizePathPart(renderTemplate(profile.FolderTemplate, res, in.Status))
	outFile := sanitizeFileName(renderTemplate(profile.FileTemplate, res, in.Status))
	if outFile == "" {
		outFile = in.RawFileName
	} else if path.Ext(outFile) == "" {
		outFile += ext
	}
	res.TargetFile = outFile
	return res
}

type lookupResp struct {
	Title string `json:"title"`
	Actor string `json:"actor"`
	Code  string `json:"code"`
}

func lookupExternal(ctx context.Context, endpoint, apiKey, query string) (lookupResp, bool) {
	if strings.TrimSpace(query) == "" {
		return lookupResp{}, false
	}
	u := strings.ReplaceAll(endpoint, "{query}", url.QueryEscape(query))
	if !strings.Contains(endpoint, "{query}") {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "q=" + url.QueryEscape(query)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return lookupResp{}, false
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return lookupResp{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return lookupResp{}, false
	}
	var lr lookupResp
	if err := json.NewDecoder(resp.Body).Decode(&lr); err != nil {
		return lookupResp{}, false
	}
	if lr.Title == "" && lr.Actor == "" {
		return lookupResp{}, false
	}
	return lr, true
}

func renderTemplate(tpl string, res ResolveResult, status string) string {
	if tpl == "" {
		return ""
	}
	if status == "" {
		status = "连载中"
	}
	actor := res.Actor
	if actor == "" {
		actor = "未知主演"
	}
	out := tpl
	out = strings.ReplaceAll(out, "{title}", res.Title)
	out = strings.ReplaceAll(out, "{status}", status)
	out = strings.ReplaceAll(out, "{actor}", actor)
	out = strings.ReplaceAll(out, "{code}", res.Code)
	out = strings.ReplaceAll(out, "{ep:03d}", fmt.Sprintf("%03d", res.EpisodeNo))
	out = strings.ReplaceAll(out, "{ep:02d}", fmt.Sprintf("%02d", res.EpisodeNo))
	out = strings.ReplaceAll(out, "{ep}", strconv.Itoa(res.EpisodeNo))
	return strings.TrimSpace(out)
}

// EpisodeFileName 按加工套餐的文件模板渲染单集文件名；模板为空时退回「第NNN集.mp4」。
// 与 ApplyProfile 不同，这里不会触发外部反查，适合批量生成运输单时逐集调用。
func EpisodeFileName(profile config.NamingProfile, title, status string, episodeNo int, ext string) string {
	if ext == "" {
		ext = ".mp4"
	}
	fallback := fmt.Sprintf("第%03d集%s", episodeNo, ext)
	if strings.TrimSpace(profile.FileTemplate) == "" || profile.Mode == "raw" {
		return fallback
	}
	res := ResolveResult{Title: title, EpisodeNo: episodeNo}
	out := sanitizeFileName(renderTemplate(profile.FileTemplate, res, status))
	if out == "" {
		return fallback
	}
	if path.Ext(out) == "" {
		out += ext
	}
	return out
}

// FolderName 按加工套餐的目录模板渲染剧集目录名；模板为空时用「剧名 [状态]」
func FolderName(profile config.NamingProfile, title, status string) string {
	fallback := fmt.Sprintf("%s [%s]", title, status)
	if strings.TrimSpace(profile.FolderTemplate) == "" || profile.Mode == "raw" {
		return fallback
	}
	res := ResolveResult{Title: title}
	out := sanitizePathPart(renderTemplate(profile.FolderTemplate, res, status))
	if out == "" {
		return fallback
	}
	return out
}

func sanitizeFileName(name string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "：", "*", "", "?", "？", "\"", "", "<", "", ">", "", "|", "")
	return strings.TrimSpace(r.Replace(name))
}

func sanitizePathPart(p string) string {
	parts := strings.Split(p, "/")
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		s := sanitizeFileName(part)
		if s != "" {
			clean = append(clean, s)
		}
	}
	return strings.Join(clean, "/")
}

// BuildDramaReadme 生成黑金风格 Markdown 简介卡片
func BuildDramaReadme(d config.CloudDrama, localEpCount int) string {
	statusLabel := "连载中"
	if d.Status == "completed" {
		statusLabel = "已完结"
	}
	synopsis := strings.TrimSpace(d.Synopsis)
	if synopsis == "" {
		synopsis = "暂无剧情简介"
	}
	return fmt.Sprintf(`# %s

| 项目 | 内容 |
| :--- | :--- |
| **状态** | %s |
| **收录集数** | %d / %d 集 |
| **源站编号** | %s |
| **更新时间** | %s |

## 剧情简介

%s
`, d.Title, statusLabel, localEpCount, d.TotalEpisodes, d.DramaID, time.Now().Format("2006-01-02 15:04:05"), synopsis)
}
