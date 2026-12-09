package naming

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

// CodeCacheStore 解耦存储依赖，便于单元测试与 SQLite 持久化
type CodeCacheStore interface {
	GetCodeCache(code string) (*config.CodeCacheEntry, error)
	SaveCodeCache(entry config.CodeCacheEntry) error
}

var (
	codeAdStripRe = regexp.MustCompile(`(?i)(https?://\S+|[a-z0-9-]+\.(com|net|org|xyz|cc|tv|me|vip|top)@?|hhd800\.com@?|\b(4k|2160p|1080p|720p|fhd|hd|uhd|hevc|h265|h264|x264|x265|mp4|mkv|avi)\b)`)
	fc2CodeRe     = regexp.MustCompile(`(?i)\bFC2[-_\s]*PPV[-_\s]*(\d{5,8})\b`)
	stdCodeRe     = regexp.MustCompile(`(?i)\b([A-Z]{2,6})[-_\s]?(\d{2,5})\b`)
)

// ExtractCode 从文件名中提取标准番号；若未识别到番号返回空串（调用方直接跳过不管）。
func ExtractCode(rawFileName string) string {
	stem := strings.TrimSuffix(path.Base(strings.TrimSpace(rawFileName)), path.Ext(rawFileName))
	if stem == "" {
		return ""
	}
	cleaned := strings.NewReplacer("_", " ", ".", " ", "[", " ", "]", " ", "(", " ", ")", " ").Replace(codeAdStripRe.ReplaceAllString(stem, " "))
	if m := fc2CodeRe.FindStringSubmatch(cleaned); len(m) >= 2 {
		return "FC2-PPV-" + m[1]
	}
	if m := stdCodeRe.FindStringSubmatch(cleaned); len(m) >= 3 {
		prefix := strings.ToUpper(m[1])
		// 过滤明显不是番号的年份/分辨率常见前缀
		if prefix == "MP" || prefix == "MKV" || prefix == "AVI" || prefix == "IMG" || prefix == "VID" || prefix == "MOV" || prefix == "EP" {
			return ""
		}
		return prefix + "-" + m[2]
	}
	return ""
}

type CodeRenameResult struct {
	Matched   bool   `json:"matched"`
	Code      string `json:"code"`
	ActorRaw  string `json:"actor_raw"`
	TitleRaw  string `json:"title_raw"`
	ActorZH   string `json:"actor_zh"`
	TitleZH   string `json:"title_zh"`
	NewName   string `json:"new_name"`
	FromCache bool   `json:"from_cache"`
	Note      string `json:"note"`
}

// ResolveCodeFilename 提取番号 -> 查缓存/元数据接口 -> 翻成中文 -> 输出【番号】【主演】【片名】.ext
// 没有提取到番号的文件直接返回 Matched=false，保持原文件名不变。
func ResolveCodeFilename(ctx context.Context, cfg config.SystemSettings, cache CodeCacheStore, rawFileName string) CodeRenameResult {
	base := path.Base(strings.TrimSpace(rawFileName))
	ext := path.Ext(base)
	if strings.HasPrefix(base, "【") {
		return CodeRenameResult{Matched: false, NewName: base, Note: "已符合中文番号命名格式，跳过"}
	}
	code := ExtractCode(base)
	if code == "" {
		return CodeRenameResult{Matched: false, NewName: base, Note: "未识别到番号，保持原文件名不变"}
	}

	// 1. 优先命中本地 SQLite 缓存
	if cache != nil {
		if hit, err := cache.GetCodeCache(code); err == nil && hit != nil && (hit.TitleZH != "" || hit.ActorZH != "") {
			newName := FormatCodeFilename(code, hit.ActorZH, hit.TitleZH, ext)
			return CodeRenameResult{
				Matched:   true,
				Code:      code,
				ActorRaw:  hit.ActorRaw,
				TitleRaw:  hit.TitleRaw,
				ActorZH:   hit.ActorZH,
				TitleZH:   hit.TitleZH,
				NewName:   newName,
				FromCache: true,
				Note:      "命中本地缓存",
			}
		}
	}

	// 2. 查询元数据接口（MetaTube 或自定义 JSON 接口）
	actorRaw, titleRaw, err := lookupCodeMetadata(ctx, cfg, code)
	if err != nil || (actorRaw == "" && titleRaw == "") {
		note := "未配置番号查询接口或未查到影片信息，保持原名"
		if err != nil {
			note = "查询番号信息失败（" + err.Error() + "），保持原名"
		}
		return CodeRenameResult{Matched: false, Code: code, NewName: base, Note: note}
	}

	// 3. 翻译主演与片名为简体中文
	actorZH := translateToChinese(ctx, cfg, actorRaw)
	titleZH := translateToChinese(ctx, cfg, titleRaw)
	if actorZH == "" {
		actorZH = "未知主演"
	}
	if titleZH == "" {
		titleZH = titleRaw
	}

	if cache != nil {
		_ = cache.SaveCodeCache(config.CodeCacheEntry{
			Code:      code,
			ActorRaw:  actorRaw,
			TitleRaw:  titleRaw,
			ActorZH:   actorZH,
			TitleZH:   titleZH,
			UpdatedAt: time.Now().Format(time.RFC3339),
		})
	}

	return CodeRenameResult{
		Matched:  true,
		Code:     code,
		ActorRaw: actorRaw,
		TitleRaw: titleRaw,
		ActorZH:  actorZH,
		TitleZH:  titleZH,
		NewName:  FormatCodeFilename(code, actorZH, titleZH, ext),
		Note:     "已完成查询并翻译为中文",
	}
}

// FormatCodeFilename 按【番号】【主演】【片名】.ext 生成安全文件名并做长度截断（防超 255 字节）
func FormatCodeFilename(code, actorZH, titleZH, ext string) string {
	code = sanitizeFileName(strings.ToUpper(strings.TrimSpace(code)))
	actorZH = sanitizeFileName(strings.TrimSpace(actorZH))
	if actorZH == "" {
		actorZH = "未知主演"
	}
	titleZH = stripLeadingCodeFromTitle(code, titleZH)
	titleZH = sanitizeFileName(strings.TrimSpace(titleZH))
	if titleZH == "" {
		titleZH = code
	}
	// 限制片名最长 75 个字符，确保整段文件名远低于 255 字节上限
	runes := []rune(titleZH)
	if len(runes) > 75 {
		titleZH = string(runes[:75])
	}
	if ext == "" {
		ext = ".mp4"
	}
	return fmt.Sprintf("【%s】【%s】【%s】%s", code, actorZH, titleZH, ext)
}

func lookupCodeMetadata(ctx context.Context, cfg config.SystemSettings, code string) (actor, title string, err error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.CodeLookupURL), "/")
	if baseURL == "" {
		return "", "", errors.New("未填写番号查询接口地址")
	}

	reqURL := ""
	if strings.Contains(baseURL, "{code}") || strings.Contains(baseURL, "{query}") {
		reqURL = strings.ReplaceAll(baseURL, "{code}", url.QueryEscape(code))
		reqURL = strings.ReplaceAll(reqURL, "{query}", url.QueryEscape(code))
	} else if cfg.CodeLookupProvider == "metatube" {
		// 兼容开源 MetaTube Server: GET /v1/movies/search?q=<CODE>&fallback=true
		reqURL = baseURL + "/v1/movies/search?q=" + url.QueryEscape(code) + "&fallback=true"
	} else {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		reqURL = baseURL + sep + "q=" + url.QueryEscape(code)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(cfg.CodeLookupToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", "", err
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", "", err
	}
	obj := firstMetadataMap(payload)
	if obj == nil {
		return "", "", errors.New("未返回有效影片数据")
	}
	title = pickMetaStr(obj, "title", "name", "original_title")
	actor = pickMetaActors(obj)
	return actor, title, nil
}

func firstMetadataMap(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		if d, ok := x["data"]; ok {
			if m := firstMetadataMap(d); m != nil {
				return m
			}
		}
		if arr, ok := x["results"].([]any); ok && len(arr) > 0 {
			if m, ok := arr[0].(map[string]any); ok {
				return m
			}
		}
		return x
	case []any:
		if len(x) > 0 {
			if m, ok := x[0].(map[string]any); ok {
				return m
			}
		}
	}
	return nil
}

func pickMetaStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

func pickMetaActors(m map[string]any) string {
	if s := pickMetaStr(m, "actor", "actress", "star"); s != "" {
		return s
	}
	for _, k := range []string{"actors", "actresses", "stars", "cast"} {
		arr, ok := m[k].([]any)
		if !ok || len(arr) == 0 {
			continue
		}
		names := make([]string, 0, 3)
		for _, item := range arr {
			if len(names) >= 3 {
				break
			}
			switch v := item.(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					names = append(names, strings.TrimSpace(v))
				}
			case map[string]any:
				if n := pickMetaStr(v, "name", "title"); n != "" {
					names = append(names, n)
				}
			}
		}
		if len(names) > 0 {
			return strings.Join(names, "、")
		}
	}
	return ""
}

// isMostlyChinese 判断文本是否已为纯中文（无日文假名且含汉字）
func isMostlyChinese(s string) bool {
	hasHan := false
	for _, r := range s {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana) {
			return false
		}
		if unicode.In(r, unicode.Han) {
			hasHan = true
		}
	}
	return hasHan && !containsLatinWord(s)
}

func containsLatinWord(s string) bool {
	count := 0
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			count++
			if count >= 4 {
				return true
			}
		}
	}
	return false
}

func translateToChinese(ctx context.Context, cfg config.SystemSettings, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if isMostlyChinese(text) {
		return tradToSimp.Replace(text)
	}
	switch cfg.TranslateProvider {
	case "openai":
		if out, err := translateViaOpenAI(ctx, cfg, text); err == nil && out != "" {
			return tradToSimp.Replace(out)
		}
	case "deepl":
		if out, err := translateViaDeepL(ctx, cfg, text); err == nil && out != "" {
			return tradToSimp.Replace(out)
		}
	default:
		// 默认走内置免密钥免费谷歌翻译接口
		if out, err := translateViaFreeGoogle(ctx, text); err == nil && out != "" {
			return tradToSimp.Replace(out)
		}
	}
	return tradToSimp.Replace(text)
}

func translateViaFreeGoogle(ctx context.Context, text string) (string, error) {
	u := "https://translate.googleapis.com/translate_a/single?client=gtx&sl=auto&tl=zh-CN&dt=t&q=" + url.QueryEscape(text)
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed []any
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil || len(parsed) == 0 {
		return "", errors.New("decode failed")
	}
	segs, ok := parsed[0].([]any)
	if !ok {
		return "", errors.New("unexpected response")
	}
	var b strings.Builder
	for _, seg := range segs {
		if pair, ok := seg.([]any); ok && len(pair) > 0 {
			if s, ok := pair[0].(string); ok {
				b.WriteString(s)
			}
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func translateViaOpenAI(ctx context.Context, cfg config.SystemSettings, text string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.TranslateBaseURL), "/")
	if base == "" {
		base = "https://api.deepseek.com/v1"
	}
	key := strings.TrimSpace(cfg.TranslateAPIKey)
	if key == "" {
		return "", errors.New("missing api key")
	}
	model := strings.TrimSpace(cfg.TranslateModel)
	if model == "" {
		model = "deepseek-chat"
	}
	body, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": "将用户给出的外语人名或影片标题精准翻译为自然简洁的简体中文，只输出译文，不要引号或任何解释。"},
			{"role": "user", "content": text},
		},
		"temperature": 0.1,
	})
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Choices) == 0 {
		return "", errors.New("empty response")
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

func translateViaDeepL(ctx context.Context, cfg config.SystemSettings, text string) (string, error) {
	key := strings.TrimSpace(cfg.TranslateAPIKey)
	if key == "" {
		return "", errors.New("missing deepl key")
	}
	endpoint := strings.TrimSpace(cfg.TranslateBaseURL)
	if endpoint == "" {
		if strings.HasSuffix(key, ":fx") {
			endpoint = "https://api-free.deepl.com/v2/translate"
		} else {
			endpoint = "https://api.deepl.com/v2/translate"
		}
	}
	form := url.Values{"text": []string{text}, "target_lang": []string{"ZH"}}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "DeepL-Auth-Key "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		Translations []struct {
			Text string `json:"text"`
		} `json:"translations"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Translations) == 0 {
		return "", errors.New("empty deepl response")
	}
	return strings.TrimSpace(out.Translations[0].Text), nil
}

// stripLeadingCodeFromTitle 去掉片名开头重复出现的番号前缀（如 javbus-api 返回的 "SSIS-816 标题..."）
func stripLeadingCodeFromTitle(code, title string) string {
	t := strings.TrimSpace(title)
	if code == "" || t == "" {
		return t
	}
	upperCode := strings.ToUpper(strings.TrimSpace(code))
	upperTitle := strings.ToUpper(t)
	if strings.HasPrefix(upperTitle, upperCode) {
		rest := strings.TrimSpace(t[len(upperCode):])
		rest = strings.TrimLeft(rest, " -_:：·/】]")
		rest = strings.TrimSpace(rest)
		if rest != "" {
			return rest
		}
	}
	return t
}
