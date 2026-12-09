package web

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/guihuatu2022/2027-openlist-helper/internal/store"
)

const sessionCookieName = "olh_session"

type AuthManager struct {
	st       *store.Store
	mu       sync.RWMutex
	sessions map[string]sessionInfo
}

type sessionInfo struct {
	Username  string
	ExpiresAt time.Time
}

func NewAuthManager(st *store.Store) *AuthManager {
	return &AuthManager{
		st:       st,
		sessions: make(map[string]sessionInfo),
	}
}

func (a *AuthManager) Login(username, password string) (string, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return "", errors.New("账号或密码错误")
	}
	var storedHash, lockedUntil string
	var fails int
	err := a.st.DB.QueryRow(`SELECT password_hash, failed_attempts, locked_until FROM admin_users WHERE username=?`, username).
		Scan(&storedHash, &fails, &lockedUntil)
	if err != nil {
		return "", errors.New("账号或密码错误")
	}
	if lockedUntil != "" {
		if t, err := time.Parse(time.RFC3339, lockedUntil); err == nil && time.Now().Before(t) {
			return "", errors.New("连续输错密码次数过多，账号已临时锁定 15 分钟")
		}
	}
	ok, needsUpgrade := store.VerifyPassword(username, password, storedHash)
	if !ok {
		fails++
		lockStr := ""
		if fails >= 5 {
			lockStr = time.Now().Add(15 * time.Minute).Format(time.RFC3339)
			fails = 0
		}
		_, _ = a.st.DB.Exec(`UPDATE admin_users SET failed_attempts=?, locked_until=? WHERE username=?`, fails, lockStr, username)
		return "", errors.New("账号或密码错误")
	}

	_, _ = a.st.DB.Exec(`UPDATE admin_users SET failed_attempts=0, locked_until='' WHERE username=?`, username)
	if needsUpgrade {
		// 旧版单轮 SHA-256 摘要：登录成功后透明升级为 PBKDF2
		_, _ = a.st.DB.Exec(`UPDATE admin_users SET password_hash=? WHERE username=?`, store.HashPasswordPBKDF2(password), username)
	}

	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", errors.New("生成会话令牌失败")
	}
	token := hex.EncodeToString(b)

	a.mu.Lock()
	a.sessions[token] = sessionInfo{
		Username:  username,
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour),
	}
	a.mu.Unlock()
	return token, nil
}

func (a *AuthManager) ChangePassword(username, oldPass, newPass string) error {
	if len(newPass) < 8 {
		return errors.New("新密码长度不能少于 8 位")
	}
	var storedHash string
	if err := a.st.DB.QueryRow(`SELECT password_hash FROM admin_users WHERE username=?`, username).Scan(&storedHash); err != nil {
		return errors.New("用户不存在")
	}
	if ok, _ := store.VerifyPassword(username, oldPass, storedHash); !ok {
		return errors.New("原密码不正确")
	}
	if _, err := a.st.DB.Exec(`UPDATE admin_users SET password_hash=? WHERE username=?`, store.HashPasswordPBKDF2(newPass), username); err != nil {
		return err
	}
	// 改密后立刻作废该账号的全部旧会话（当前请求也会在下次校验时失效，需重新登录）
	a.mu.Lock()
	for tok, info := range a.sessions {
		if info.Username == username {
			delete(a.sessions, tok)
		}
	}
	a.mu.Unlock()
	return nil
}

func (a *AuthManager) CurrentUser(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return "", false
	}
	a.mu.RLock()
	info, ok := a.sessions[c.Value]
	a.mu.RUnlock()
	if !ok || time.Now().After(info.ExpiresAt) {
		return "", false
	}
	return info.Username, true
}

// CleanupExpired 清理过期会话，避免内存会话表长期增长
func (a *AuthManager) CleanupExpired() {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for tok, info := range a.sessions {
		if now.After(info.ExpiresAt) {
			delete(a.sessions, tok)
		}
	}
}

func (a *AuthManager) Logout(r *http.Request) {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
}
