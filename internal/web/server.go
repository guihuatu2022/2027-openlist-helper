package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
	"github.com/guihuatu2022/2027-openlist-helper/internal/engine"
	"github.com/guihuatu2022/2027-openlist-helper/internal/naming"
	"github.com/guihuatu2022/2027-openlist-helper/internal/notify"
	"github.com/guihuatu2022/2027-openlist-helper/internal/source"
)

//go:embed static/*
var staticFS embed.FS

type Server struct {
	Engine  *engine.Engine
	Auth    *AuthManager
	Version string
}

func NewServer(eng *engine.Engine, version string) *Server {
	return &Server{
		Engine:  eng,
		Auth:    NewAuthManager(eng.Store),
		Version: version,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 认证接口（免登录）
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/auth/me", s.handleMe)
	// 健康检查（免登录，便于反代与外部拨测；只暴露版本号）
	mux.HandleFunc("GET /api/health", s.handleHealth)

	// 受保护业务接口
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.handleChangePassword))
	mux.HandleFunc("GET /api/dashboard", s.requireAuth(s.handleDashboard))
	mux.HandleFunc("GET /api/settings", s.requireAuth(s.handleGetSettings))
	mux.HandleFunc("PUT /api/settings", s.requireAuth(s.handleSaveSettings))
	mux.HandleFunc("POST /api/openlist/test", s.requireAuth(s.handleTestOpenList))
	mux.HandleFunc("GET /api/openlist/dirs", s.requireAuth(s.handleListOpenListDirs))
	mux.HandleFunc("POST /api/source/probe", s.requireAuth(s.handleProbeSource))

	mux.HandleFunc("GET /api/mounts", s.requireAuth(s.handleListMounts))
	mux.HandleFunc("POST /api/mounts", s.requireAuth(s.handleSaveMount))
	mux.HandleFunc("DELETE /api/mounts/{id}", s.requireAuth(s.handleDeleteMount))
	mux.HandleFunc("POST /api/mounts/{id}/cooldown", s.requireAuth(s.handleMountCooldown))

	mux.HandleFunc("GET /api/profiles", s.requireAuth(s.handleListProfiles))
	mux.HandleFunc("POST /api/profiles", s.requireAuth(s.handleSaveProfile))
	mux.HandleFunc("DELETE /api/profiles/{id}", s.requireAuth(s.handleDeleteProfile))
	mux.HandleFunc("POST /api/profiles/preview", s.requireAuth(s.handlePreviewProfile))

	mux.HandleFunc("GET /api/rules", s.requireAuth(s.handleListRules))
	mux.HandleFunc("POST /api/rules", s.requireAuth(s.handleSaveRule))
	mux.HandleFunc("DELETE /api/rules/{id}", s.requireAuth(s.handleDeleteRule))
	mux.HandleFunc("POST /api/rules/reorder", s.requireAuth(s.handleReorderRules))
	mux.HandleFunc("GET /api/ledger/inventory.md", s.requireAuth(s.handleInventoryMarkdown))
	mux.HandleFunc("GET /api/ledger/overview", s.requireAuth(s.handleLedgerOverview))
	mux.HandleFunc("GET /api/ledger/refresh-status", s.requireAuth(s.handleRefreshStatus))
	mux.HandleFunc("POST /api/naming/preview-code", s.requireAuth(s.handlePreviewCode))
	mux.HandleFunc("GET /api/notify/last-report", s.requireAuth(s.handleLastRunReport))

	mux.HandleFunc("GET /api/ledger/local", s.requireAuth(s.handleLocalLedger))
	mux.HandleFunc("POST /api/ledger/local/scan", s.requireAuth(s.handleScanLocal))
	mux.HandleFunc("POST /api/ledger/local/{id}/flags", s.requireAuth(s.handleLocalFlags))
	mux.HandleFunc("GET /api/ledger/cloud", s.requireAuth(s.handleCloudLedger))
	mux.HandleFunc("POST /api/ledger/cloud/refresh", s.requireAuth(s.handleRefreshCloud))
	mux.HandleFunc("POST /api/engine/dry-run", s.requireAuth(s.handleDryRun))
	mux.HandleFunc("POST /api/engine/start", s.requireAuth(s.handleStartSync))
	mux.HandleFunc("POST /api/engine/stop", s.requireAuth(s.handleStopSync))

	mux.HandleFunc("GET /api/tickets", s.requireAuth(s.handleListTickets))
	mux.HandleFunc("POST /api/tickets/{id}/retry", s.requireAuth(s.handleRetryTicket))
	mux.HandleFunc("GET /api/stats", s.requireAuth(s.handleStats))
	mux.HandleFunc("GET /api/logs", s.requireAuth(s.handleListLogs))
	mux.HandleFunc("GET /api/logs/stream", s.requireAuth(s.handleLogStream))

	mux.HandleFunc("GET /api/notify/presets", s.requireAuth(s.handleMailPresets))
	mux.HandleFunc("POST /api/notify/test-mail", s.requireAuth(s.handleTestMail))
	mux.HandleFunc("GET /api/notify/preview", s.requireAuth(s.handlePreviewDigest))

	// 内嵌单页前端
	sub, _ := fs.Sub(staticFS, "static")
	mux.Handle("/", http.FileServer(http.FS(sub)))
	return mux
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.Auth.CurrentUser(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "请先登录后台"})
			return
		}
		// CSRF 纵深防御：写操作校验 Origin 与 Host 一致
		if isUnsafeMethod(r.Method) {
			if origin := r.Header.Get("Origin"); origin != "" {
				u, err := url.Parse(origin)
				if err != nil || !strings.EqualFold(u.Host, r.Host) {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "来源站点校验失败，已拒绝该请求"})
					return
				}
			}
		}
		next(w, r)
	}
}

func isUnsafeMethod(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
		return true
	}
	return false
}

// requestIsHTTPS 判断当前请求是否经 HTTPS（直连 TLS 或反向代理转发头）
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		return strings.EqualFold(strings.TrimSpace(strings.Split(proto, ",")[0]), "https")
	}
	return false
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   7 * 24 * 3600,
	})
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数格式错误"})
		return
	}
	tok, err := s.Auth.Login(body.Username, body.Password)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	s.Auth.CleanupExpired()
	s.setSessionCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": body.Username})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.Auth.Logout(r)
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName, Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u, ok := s.Auth.CurrentUser(r)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": ok, "username": u, "version": s.Version})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": s.Version})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	u, _ := s.Auth.CurrentUser(r)
	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	if err := s.Auth.ChangePassword(u, body.OldPassword, body.NewPassword); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// 改密会作废该账号的全部旧会话，这里重新签发一条，避免用户被立刻踢出
	if tok, err := s.Auth.Login(u, body.NewPassword); err == nil {
		s.setSessionCookie(w, r, tok)
	}
	s.Engine.Log("INFO", "安全", "后台登录密码已更新，旧会话已全部失效")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	mounts, _ := s.Engine.Store.ListMounts()
	today := engine.TodayInTimezone(cfg.Timezone)
	quotas := make([]map[string]any, 0, len(mounts))
	for _, m := range mounts {
		usage, _ := s.Engine.Store.GetDailyQuota(today, m.ID)
		cooling, coolMsg := engine.IsMountCoolingDown(&m)
		quotas = append(quotas, map[string]any{
			"mount":        m,
			"usage":        usage,
			"cooling":      cooling,
			"cooldown_msg": coolMsg,
		})
	}
	quar, _ := s.Engine.Store.ListTicketsByStates([]string{"quarantined"}, 100)
	writeJSON(w, http.StatusOK, map[string]any{
		"runtime":         s.Engine.Status(),
		"module_order":    cfg.ModuleOrder,
		"reserve_pct":     cfg.NewDramaReservePct,
		"quotas":          quotas,
		"quarantined_cnt": len(quar),
		"today":           today,
		"version":         s.Version,
	})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.Engine.Store.LoadSettings()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// 接口绝不回传敏感明文，用占位符提示已配置
	mask := func(v string) string {
		if v == "" {
			return ""
		}
		return "********"
	}
	cfg.OpenListPassword = mask(cfg.OpenListPassword)
	cfg.OpenListToken = mask(cfg.OpenListToken)
	cfg.DramaAccessCode = mask(cfg.DramaAccessCode)
	cfg.DramaCoverKey = mask(cfg.DramaCoverKey)
	cfg.SMTPPass = mask(cfg.SMTPPass)
	cfg.TelegramBotToken = mask(cfg.TelegramBotToken)
	cfg.CodeLookupToken = mask(cfg.CodeLookupToken)
	cfg.TranslateAPIKey = mask(cfg.TranslateAPIKey)
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	oldCfg, _ := s.Engine.Store.LoadSettings()
	var incoming config.SystemSettings
	if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "配置格式错误"})
		return
	}
	keepOld := func(newVal, oldVal string) string {
		if newVal == "********" {
			return oldVal
		}
		return newVal
	}
	incoming.OpenListPassword = keepOld(incoming.OpenListPassword, oldCfg.OpenListPassword)
	incoming.OpenListToken = keepOld(incoming.OpenListToken, oldCfg.OpenListToken)
	incoming.DramaAccessCode = keepOld(incoming.DramaAccessCode, oldCfg.DramaAccessCode)
	incoming.DramaCoverKey = keepOld(incoming.DramaCoverKey, oldCfg.DramaCoverKey)
	incoming.SMTPPass = keepOld(incoming.SMTPPass, oldCfg.SMTPPass)
	incoming.TelegramBotToken = keepOld(incoming.TelegramBotToken, oldCfg.TelegramBotToken)
	incoming.CodeLookupToken = keepOld(incoming.CodeLookupToken, oldCfg.CodeLookupToken)
	incoming.TranslateAPIKey = keepOld(incoming.TranslateAPIKey, oldCfg.TranslateAPIKey)

	if err := s.Engine.Store.SaveSettings(incoming); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.Engine.OpenList.UpdateCredentials(incoming.OpenListURL, incoming.OpenListUsername, incoming.OpenListPassword, incoming.OpenListToken)
	s.Engine.Log("INFO", "配置", "系统配置已加密保存并生效")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTestOpenList(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	s.Engine.OpenList.UpdateCredentials(cfg.OpenListURL, cfg.OpenListUsername, cfg.OpenListPassword, cfg.OpenListToken)
	if err := s.Engine.OpenList.TestConnection(r.Context()); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "OpenList 连接正常！"})
}

func (s *Server) handleListOpenListDirs(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("path")
	if dir == "" {
		dir = "/"
	}
	items, err := s.Engine.OpenList.ListDir(r.Context(), dir, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleProbeSource(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	report, err := source.NewClient(cfg).Probe(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"base_url":     report.BaseURL,
		"endpoint":     report.CatalogPath,
		"detail_ok":    report.DetailPath == "ok",
		"play_ok":      report.PlayPath == "ok",
		"catalog_size": report.CatalogSize,
		"sample_keys":  report.SampleKeys,
	})
}

func (s *Server) handleListMounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.Engine.Store.ListMounts()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSaveMount(w http.ResponseWriter, r *http.Request) {
	var m config.StorageMount
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	id, err := s.Engine.Store.SaveMount(m)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleDeleteMount(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	// 被规则引用的网盘不允许直接删除，否则运输单会失去写入目标
	if rules, err := s.Engine.Store.ListRules(); err == nil {
		for _, rule := range rules {
			if rule.TargetMountID == id {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "该网盘仍被任务规则引用，请先修改或删除相关规则"})
				return
			}
		}
	}
	_ = s.Engine.Store.DeleteMount(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMountCooldown(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var body struct {
		Action string `json:"action"` // lock | unlock
		Hours  int    `json:"hours"`
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Action == "unlock" {
		_ = s.Engine.Store.SetMountCooldown(id, time.Time{}, "", 0)
		s.Engine.Log("INFO", "冷静锁", "已手动解除目标盘 #%d 的防封冷静锁", id)
	} else {
		h := body.Hours
		if h <= 0 {
			h = 24
		}
		reason := body.Reason
		if reason == "" {
			reason = "人工手动模拟触发防封冷静锁"
		}
		_ = s.Engine.Store.SetMountCooldown(id, time.Now().Add(time.Duration(h)*time.Hour), reason, 3)
		s.Engine.Log("WARN", "冷静锁", "已对目标盘 #%d 启用 %d 小时冷静锁", id, h)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListNamingProfiles()
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSaveProfile(w http.ResponseWriter, r *http.Request) {
	var p config.NamingProfile
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	id, err := s.Engine.Store.SaveNamingProfile(p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	// 被规则引用的加工套餐不允许删除
	if rules, err := s.Engine.Store.ListRules(); err == nil {
		for _, rule := range rules {
			if rule.NamingProfileID == id {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "该加工套餐仍被任务规则引用，请先切换规则使用的套餐"})
				return
			}
		}
	}
	_ = s.Engine.Store.DeleteNamingProfile(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePreviewProfile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProfileID   int64  `json:"profile_id"`
		RawFileName string `json:"raw_file_name"`
		ParentDir   string `json:"parent_dir"`
		Status      string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	p, err := s.Engine.Store.GetNamingProfile(body.ProfileID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "找不到该加工套餐"})
		return
	}
	res := naming.ApplyProfile(r.Context(), *p, naming.ResolveInput{
		RawFileName: body.RawFileName,
		ParentDir:   body.ParentDir,
		Status:      body.Status,
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListRules()
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleSaveRule(w http.ResponseWriter, r *http.Request) {
	var rule config.SyncRule
	if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	id, err := s.Engine.Store.SaveRule(rule)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_ = s.Engine.Store.DeleteRule(id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleLocalLedger(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListLocalItems()
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleScanLocal(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	if r.URL.Query().Get("async") == "1" {
		if err := s.Engine.StartLocalScan(force); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "async": true})
		return
	}
	n, err := engine.ScanLocalMounts(r.Context(), s.Engine.Store, s.Engine.OpenList, force)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.Engine.Log("INFO", "盘点", "本地网盘清单 A 盘点完成，更新目录 %d 个", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scanned": n})
}

func (s *Server) handleLocalFlags(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var body struct {
		Pinned        bool   `json:"pinned"`
		Blacklisted   bool   `json:"blacklisted"`
		SourceDramaID string `json:"source_drama_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	_ = s.Engine.Store.UpdateLocalItemFlags(id, body.Pinned, body.Blacklisted, body.SourceDramaID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCloudLedger(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListCloudDramas()
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleRefreshCloud(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("async") == "1" {
		full := r.URL.Query().Get("mode") != "fast"
		if err := s.Engine.StartCloudRefresh(full); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "async": true})
		return
	}
	cfg, _ := s.Engine.Store.LoadSettings()
	n, err := engine.RefreshCloudCatalog(r.Context(), s.Engine.Store, cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.Engine.Log("INFO", "盘点", "云端短剧清单 B 刷新完成，共获取 %d 部", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": n})
}

func (s *Server) handleDryRun(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	plan, err := engine.ComputeDiffPlan(r.Context(), s.Engine.Store, s.Engine.OpenList, cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.Engine.Log("INFO", "演习", "Dry-Run 模拟演习完成：%s", plan.Summary)
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleStartSync(w http.ResponseWriter, r *http.Request) {
	if err := s.Engine.StartSync(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleStopSync(w http.ResponseWriter, r *http.Request) {
	s.Engine.StopGracefully()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleListTickets(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	var states []string
	if state != "" {
		states = []string{state}
	}
	list, _ := s.Engine.Store.ListTicketsByStates(states, 200)
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleRetryTicket(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_ = s.Engine.Store.RetryQuarantinedTicket(id)
	s.Engine.Log("INFO", "隔离箱", "运输单 #%d 已重新放回队列等待重试", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListDailyStats(30)
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	list, _ := s.Engine.Store.ListLogs(120)
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.Engine.SubscribeLogs()
	defer s.Engine.UnsubscribeLogs(ch)

	for {
		select {
		case <-r.Context().Done():
			return
		case entry := <-ch:
			b, _ := json.Marshal(entry)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleMailPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, notify.Presets())
}

func (s *Server) handleTestMail(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	today := engine.TodayInTimezone(cfg.Timezone)
	stats, _ := s.Engine.Store.ListDailyStats(1)
	html := s.Engine.Notifier.RenderDailyHTML(today, stats, 0)
	if err := s.Engine.Notifier.SendMail(cfg, "OpenList Helper 测试邮件 · "+today, html); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "测试邮件发送成功，请查收！"})
}

func (s *Server) handlePreviewDigest(w http.ResponseWriter, r *http.Request) {
	cfg, _ := s.Engine.Store.LoadSettings()
	today := engine.TodayInTimezone(cfg.Timezone)
	stats, _ := s.Engine.Store.ListDailyStats(1)
	quar, _ := s.Engine.Store.ListTicketsByStates([]string{"quarantined"}, 500)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(s.Engine.Notifier.RenderDailyHTML(today, stats, len(quar))))
}

func (s *Server) handleReorderRules(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	if err := s.Engine.Store.ReorderRules(body.IDs); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleInventoryMarkdown(w http.ResponseWriter, r *http.Request) {
	md := engine.RenderInventoryMarkdown(s.Engine.Store)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="inventory.md"`)
	}
	_, _ = w.Write([]byte(md))
}

func (s *Server) handlePreviewCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FileName string `json:"file_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "参数错误"})
		return
	}
	cfg, _ := s.Engine.Store.LoadSettings()
	res := naming.ResolveCodeFilename(r.Context(), cfg, s.Engine.Store, body.FileName)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLastRunReport(w http.ResponseWriter, r *http.Request) {
	rep := s.Engine.LastRunReport()
	if rep == nil {
		writeJSON(w, http.StatusOK, map[string]any{"has_report": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"has_report": true,
		"report":     rep,
		"html":       s.Engine.Notifier.RenderRunReportHTML(*rep),
	})
}

func (s *Server) handleLedgerOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := engine.BuildLedgerOverview(s.Engine.Store)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Server) handleRefreshStatus(w http.ResponseWriter, r *http.Request) {
	cloud, local := s.Engine.RefreshStatus()
	writeJSON(w, http.StatusOK, map[string]any{"cloud": cloud, "local": local})
}
