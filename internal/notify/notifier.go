package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

type MailPreset struct {
	Provider string `json:"provider"`
	Label    string `json:"label"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Guide    string `json:"guide"`
}

func Presets() []MailPreset {
	return []MailPreset{
		{Provider: "qq", Label: "QQ 邮箱", Host: "smtp.qq.com", Port: 465, Guide: "登录网页版 QQ 邮箱 → 设置 → 账号 → 开启 POP3/SMTP 服务 → 生成 16 位授权码填到密码框。"},
		{Provider: "163", Label: "网易 163 邮箱", Host: "smtp.163.com", Port: 465, Guide: "登录网页版 163 邮箱 → 设置 → POP3/SMTP/IMAP → 开启 SMTP 服务并复制授权密码。"},
		{Provider: "gmail", Label: "Gmail", Host: "smtp.gmail.com", Port: 465, Guide: "Google 账号开启两步验证 → 安全性 → 应用专用密码 → 生成 16 位密码。"},
		{Provider: "custom", Label: "自定义 SMTP", Host: "", Port: 465, Guide: "手动填写您的邮箱 SMTP 服务器地址与端口（推荐 465 SSL 或 587 STARTTLS）。"},
	}
}

// RunReportSummary 记录一轮同步收工时的结果摘要（全部完成 / 限额暂停 / 异常失败）
type RunReportSummary struct {
	Outcome          string                  `json:"outcome"` // done | limit | fail
	Subject          string                  `json:"subject"`
	Reason           string                  `json:"reason"`
	DateStr          string                  `json:"date_str"`
	FinishedAt       string                  `json:"finished_at"`
	CompletedInRun   int                     `json:"completed_in_run"`
	RemainingPending int                     `json:"remaining_pending"`
	QuarantinedCount int                     `json:"quarantined_count"`
	PausedMounts     []string                `json:"paused_mounts"`
	Stats            []config.DailyQuotaStat `json:"stats"`
}

type Notifier struct{}

func NewNotifier() *Notifier {
	return &Notifier{}
}

// RenderRunReportHTML 渲染每次任务结束时的中文结果邮件（全部做完 / 网盘限额暂停 / 异常失败）
func (n *Notifier) RenderRunReportHTML(r RunReportSummary) string {
	badgeBg, badgeColor, badgeLabel := "#ecfdf5", "#047857", "全部任务已完成"
	switch r.Outcome {
	case "limit":
		badgeBg, badgeColor, badgeLabel = "#fffbeb", "#b45309", "达到网盘今日限额 · 已暂停待明日续传"
	case "fail":
		badgeBg, badgeColor, badgeLabel = "#fef2f2", "#b91c1c", "任务遇到异常 · 请查看原因"
	}

	var rows strings.Builder
	var totalBytes int64
	var totalVideos int
	for _, st := range r.Stats {
		totalBytes += st.BytesWritten
		totalVideos += st.VideoFiles
		gb := float64(st.BytesWritten) / (1024 * 1024 * 1024)
		rows.WriteString(fmt.Sprintf(
			`<tr><td style="padding:10px;border-bottom:1px solid #e2e8f0;color:#1e293b;font-weight:600;">%s</td><td style="padding:10px;border-bottom:1px solid #e2e8f0;color:#2563eb;font-weight:600;">%.2f GB</td><td style="padding:10px;border-bottom:1px solid #e2e8f0;color:#334155;">%d 个</td><td style="padding:10px;border-bottom:1px solid #e2e8f0;color:#64748b;">追更 %d / 搬家 %d / 补新 %d</td></tr>`,
			st.MountName, gb, st.VideoFiles, st.UpdateCount, st.MoveCount, st.NewCount,
		))
	}
	if rows.Len() == 0 {
		rows.WriteString(`<tr><td colspan="4" style="padding:14px;text-align:center;color:#94a3b8;">今日暂无网盘写入记录</td></tr>`)
	}
	totalGB := float64(totalBytes) / (1024 * 1024 * 1024)
	reason := strings.TrimSpace(r.Reason)
	if reason == "" {
		reason = "本轮任务已按编排顺序安全收工，本地总库存清单已同步更新。"
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="zh-CN"><body style="margin:0;padding:24px;background:#f4f6fa;font-family:-apple-system,BlinkMacSystemFont,'PingFang SC','Segoe UI',sans-serif;">
  <div style="max-width:640px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-radius:16px;overflow:hidden;">
    <div style="padding:20px 24px;border-bottom:1px solid #e2e8f0;background:#f8fafc;">
      <div style="display:inline-block;padding:4px 12px;border-radius:999px;background:%s;color:%s;font-size:12px;font-weight:700;">%s</div>
      <h2 style="margin:10px 0 0;color:#0f172a;font-size:19px;">%s</h2>
      <div style="margin-top:4px;font-size:12px;color:#64748b;">日期：%s · 完成时间：%s</div>
    </div>
    <div style="padding:20px 24px;">
      <div style="padding:12px 14px;border-radius:12px;background:#f8fafc;border:1px solid #e2e8f0;color:#334155;font-size:13px;line-height:1.6;margin-bottom:16px;">
        <strong>结果说明：</strong>%s
      </div>
      <table style="width:100%%;border-collapse:separate;border-spacing:8px 0;margin:0 -8px 16px;">
        <tr>
          <td style="background:#f8fafc;border:1px solid #e2e8f0;border-radius:10px;padding:12px;text-align:center;">
            <div style="font-size:12px;color:#64748b;">今日总上传</div>
            <div style="font-size:18px;font-weight:700;color:#2563eb;margin-top:4px;">%.2f GB</div>
          </td>
          <td style="background:#f8fafc;border:1px solid #e2e8f0;border-radius:10px;padding:12px;text-align:center;">
            <div style="font-size:12px;color:#64748b;">本轮完成</div>
            <div style="font-size:18px;font-weight:700;color:#047857;margin-top:4px;">%d 个</div>
          </td>
          <td style="background:#f8fafc;border:1px solid #e2e8f0;border-radius:10px;padding:12px;text-align:center;">
            <div style="font-size:12px;color:#64748b;">待明日续传</div>
            <div style="font-size:18px;font-weight:700;color:#b45309;margin-top:4px;">%d 个</div>
          </td>
          <td style="background:#f8fafc;border:1px solid #e2e8f0;border-radius:10px;padding:12px;text-align:center;">
            <div style="font-size:12px;color:#64748b;">异常隔离</div>
            <div style="font-size:18px;font-weight:700;color:#b91c1c;margin-top:4px;">%d 条</div>
          </td>
        </tr>
      </table>
      <table style="width:100%%;border-collapse:collapse;font-size:13px;">
        <thead>
          <tr style="background:#f8fafc;text-align:left;border-bottom:1px solid #e2e8f0;">
            <th style="padding:10px;color:#475569;">目标网盘</th>
            <th style="padding:10px;color:#475569;">今日体积</th>
            <th style="padding:10px;color:#475569;">视频数</th>
            <th style="padding:10px;color:#475569;">任务明细</th>
          </tr>
        </thead>
        <tbody>%s</tbody>
      </table>
    </div>
  </div>
</body></html>`, badgeBg, badgeColor, badgeLabel, r.Subject, r.DateStr, r.FinishedAt, reason, totalGB, r.CompletedInRun, r.RemainingPending, r.QuarantinedCount, rows.String())
}

func (n *Notifier) RenderDailyHTML(dateStr string, stats []config.DailyQuotaStat, quarantinedCount int) string {
	return n.RenderRunReportHTML(RunReportSummary{
		Outcome:          "done",
		Subject:          "每日同步与追更战报 · " + dateStr,
		Reason:           "系统每日定时汇总发送。",
		DateStr:          dateStr,
		FinishedAt:       time.Now().Format("2006-01-02 15:04:05"),
		QuarantinedCount: quarantinedCount,
		Stats:            stats,
	})
}

func (n *Notifier) SendMail(cfg config.SystemSettings, subject, htmlBody string) error {
	if cfg.SMTPHost == "" || cfg.SMTPUser == "" || cfg.SMTPPass == "" {
		return errors.New("邮箱未配置完整：请填写 SMTP 服务器、发件账号和授权码")
	}
	to := strings.TrimSpace(cfg.MailTo)
	if to == "" {
		to = cfg.SMTPUser
	}
	port := cfg.SMTPPort
	if port <= 0 {
		port = 465
	}
	addr := strings.TrimSpace(cfg.SMTPHost)
	hostOnly := addr
	if strings.Contains(addr, ":") {
		if h, _, err := net.SplitHostPort(addr); err == nil {
			hostOnly = h
		}
	} else {
		addr = net.JoinHostPort(addr, strconv.Itoa(port))
	}
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n%s",
		sanitizeHeader(cfg.SMTPUser), sanitizeHeader(to), sanitizeHeader(subject), htmlBody)

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	var err error
	tlsCfg := &tls.Config{ServerName: hostOnly, MinVersion: tls.VersionTLS12}
	if port == 465 {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return diagnoseMailError(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))

	c, err := smtp.NewClient(conn, hostOnly)
	if err != nil {
		return diagnoseMailError(err)
	}
	defer c.Close()

	if port != 465 {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsCfg); err != nil {
				return diagnoseMailError(err)
			}
		}
	}
	if err := c.Auth(smtp.PlainAuth("", cfg.SMTPUser, cfg.SMTPPass, hostOnly)); err != nil {
		return diagnoseMailError(err)
	}
	if err := c.Mail(cfg.SMTPUser); err != nil {
		return diagnoseMailError(err)
	}
	if err := c.Rcpt(to); err != nil {
		return diagnoseMailError(err)
	}
	w, err := c.Data()
	if err != nil {
		return diagnoseMailError(err)
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return diagnoseMailError(err)
	}
	if err := w.Close(); err != nil {
		return diagnoseMailError(err)
	}
	_ = c.Quit()
	return nil
}

func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

func diagnoseMailError(err error) error {
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "535") || strings.Contains(low, "auth"):
		return fmt.Errorf("邮箱认证失败（535）：请确认填写的是「授权码」而不是邮箱登录密码（原始错误: %v）", err)
	case strings.Contains(low, "timeout") || strings.Contains(low, "refused"):
		return fmt.Errorf("连接邮箱服务器失败：请检查 VPS 是否封禁了端口或尝试改用 465 SSL 端口（原始错误: %v）", err)
	default:
		return fmt.Errorf("邮件发送失败：%v", err)
	}
}

func (n *Notifier) SendUrgentAlert(ctx context.Context, cfg config.SystemSettings, title, detail string) {
	text := fmt.Sprintf("【紧急告警】%s\n%s\n时间：%s", title, detail, time.Now().Format("2006-01-02 15:04:05"))
	if cfg.TelegramBotToken != "" && cfg.TelegramChatID != "" {
		u := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", cfg.TelegramBotToken)
		b, _ := json.Marshal(map[string]string{
			"chat_id": cfg.TelegramChatID,
			"text":    text,
		})
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u, bytes.NewReader(b)); err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	if cfg.WebhookURL != "" {
		b, _ := json.Marshal(map[string]any{
			"msgtype": "text",
			"text":    map[string]string{"content": text},
			"title":   title,
			"content": detail,
		})
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(b)); err == nil {
			req.Header.Set("Content-Type", "application/json")
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}
	}
	if cfg.SMTPHost != "" && cfg.SMTPUser != "" && cfg.SMTPPass != "" {
		_ = n.SendMail(cfg, "[紧急告警] "+title, "<pre style='font-size:14px;'>"+text+"</pre>")
	}
}
