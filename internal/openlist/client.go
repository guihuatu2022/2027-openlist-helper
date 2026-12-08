package openlist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"
)

var ErrRateLimited = errors.New("openlist upstream rate limited")

type FSObject struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	Modified string `json:"modified"`
	RawURL   string `json:"raw_url"`
	Sign     string `json:"sign"`
}

type Client struct {
	mu       sync.RWMutex
	baseURL  string
	username string
	password string
	token    string
	httpCli  *http.Client
}

func NewClient(baseURL, username, password, token string) *Client {
	return &Client{
		baseURL:  strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		username: username,
		password: password,
		token:    token,
		httpCli: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

func (c *Client) UpdateCredentials(baseURL, username, password, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	c.username = username
	c.password = password
	if token != "" {
		c.token = token
	}
}

func (c *Client) Login(ctx context.Context) (string, error) {
	c.mu.RLock()
	base, user, pass := c.baseURL, c.username, c.password
	c.mu.RUnlock()
	if base == "" {
		return "", errors.New("未配置 OpenList 服务地址")
	}
	body, _ := json.Marshal(map[string]string{
		"username": user,
		"password": pass,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpCli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Code != 200 || out.Data.Token == "" {
		return "", fmt.Errorf("OpenList 登录失败: %s (code=%d)", out.Message, out.Code)
	}
	c.mu.Lock()
	c.token = out.Data.Token
	c.mu.Unlock()
	return out.Data.Token, nil
}

func (c *Client) doJSON(ctx context.Context, endpoint string, payload any, target any, allowRetry bool) error {
	c.mu.RLock()
	base, tok, user := c.baseURL, c.token, c.username
	c.mu.RUnlock()
	if base == "" {
		return errors.New("未配置 OpenList 地址")
	}
	if tok == "" && user != "" {
		var err error
		if tok, err = c.Login(ctx); err != nil {
			return err
		}
	}

	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+endpoint, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", tok)
	}

	resp, err := c.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	low := strings.ToLower(string(raw))
	if strings.Contains(low, "flood_wait") || strings.Contains(low, "too many requests") {
		return fmt.Errorf("%w: %s", ErrRateLimited, string(raw))
	}

	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("解析 OpenList 响应失败: %w", err)
	}
	if envelope.Code == 401 && allowRetry && user != "" {
		if _, err := c.Login(ctx); err == nil {
			return c.doJSON(ctx, endpoint, payload, target, false)
		}
	}
	if envelope.Code != 200 {
		return fmt.Errorf("OpenList API(%s) 报错: %s (code=%d)", endpoint, envelope.Message, envelope.Code)
	}
	if target != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, target); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) TestConnection(ctx context.Context) error {
	_, err := c.ListDir(ctx, "/", false)
	return err
}

func (c *Client) ListDir(ctx context.Context, dirPath string, refresh bool) ([]FSObject, error) {
	var data struct {
		Content []FSObject `json:"content"`
	}
	err := c.doJSON(ctx, "/api/fs/list", map[string]any{
		"path":     dirPath,
		"password": "",
		"page":     1,
		"per_page": 0,
		"refresh":  refresh,
	}, &data, true)
	if err != nil {
		return nil, err
	}
	return data.Content, nil
}

func (c *Client) Stat(ctx context.Context, remotePath string) (*FSObject, error) {
	var obj FSObject
	err := c.doJSON(ctx, "/api/fs/get", map[string]any{
		"path":     remotePath,
		"password": "",
	}, &obj, true)
	if err != nil {
		return nil, err
	}
	return &obj, nil
}

func (c *Client) Mkdir(ctx context.Context, remoteDir string) error {
	err := c.doJSON(ctx, "/api/fs/mkdir", map[string]any{
		"path": remoteDir,
	}, nil, true)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "exist") {
		return nil
	}
	return err
}

func (c *Client) Rename(ctx context.Context, remotePath, newName string) error {
	return c.doJSON(ctx, "/api/fs/rename", map[string]any{
		"path": remotePath,
		"name": newName,
	}, nil, true)
}

func (c *Client) Move(ctx context.Context, srcDir, dstDir, fileName string) error {
	return c.doJSON(ctx, "/api/fs/move", map[string]any{
		"src_dir": srcDir,
		"dst_dir": dstDir,
		"names":   []string{fileName},
	}, nil, true)
}

func (c *Client) Remove(ctx context.Context, dir string, fileName string) error {
	return c.doJSON(ctx, "/api/fs/remove", map[string]any{
		"dir":   dir,
		"names": []string{fileName},
	}, nil, true)
}

func (c *Client) downloadURLFor(obj *FSObject, remotePath string) string {
	if obj != nil && obj.RawURL != "" {
		return obj.RawURL
	}
	c.mu.RLock()
	base := c.baseURL
	c.mu.RUnlock()
	dlURL := base + "/d" + remotePath
	if obj != nil && obj.Sign != "" {
		sep := "?"
		if strings.Contains(dlURL, "?") {
			sep = "&"
		}
		dlURL += sep + "sign=" + url.QueryEscape(obj.Sign)
	}
	return dlURL
}

// DownloadFile 通过 OpenList raw_url 流式下载到本地文件
func (c *Client) DownloadFile(ctx context.Context, remotePath, localPath string) (int64, error) {
	obj, err := c.Stat(ctx, remotePath)
	if err != nil {
		return 0, err
	}
	dlURL := c.downloadURLFor(obj, remotePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return 0, err
	}
	dlCli := &http.Client{Timeout: 60 * time.Minute}
	resp, err := dlCli.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return 0, ErrRateLimited
	}
	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("下载失败 HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(localPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.Copy(f, resp.Body)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// StreamCopy 零落盘流式直传：边从源盘下载、边直接流式写入目标盘，不占 VPS 硬盘空间（专治 6GB+ 大文件）
func (c *Client) StreamCopy(ctx context.Context, srcRemotePath, dstRemotePath string, expectedSize int64) error {
	obj, err := c.Stat(ctx, srcRemotePath)
	if err != nil {
		return err
	}
	size := obj.Size
	if size <= 0 {
		size = expectedSize
	}
	dlURL := c.downloadURLFor(obj, srcRemotePath)
	dlReq, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return err
	}
	streamCli := &http.Client{Timeout: 3 * time.Hour}
	dlResp, err := streamCli.Do(dlReq)
	if err != nil {
		return fmt.Errorf("流式直传读取源文件失败: %w", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	if dlResp.StatusCode >= 400 {
		return fmt.Errorf("流式直传读取源文件失败 HTTP %d", dlResp.StatusCode)
	}
	if size <= 0 && dlResp.ContentLength > 0 {
		size = dlResp.ContentLength
	}

	c.mu.RLock()
	base, tok, user := c.baseURL, c.token, c.username
	c.mu.RUnlock()
	if tok == "" && user != "" {
		if tok, err = c.Login(ctx); err != nil {
			return err
		}
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/api/fs/put", dlResp.Body)
	if err != nil {
		return err
	}
	if size > 0 {
		upReq.ContentLength = size
	}
	upReq.Header.Set("Authorization", tok)
	upReq.Header.Set("File-Path", url.PathEscape(dstRemotePath))
	upReq.Header.Set("Content-Type", "application/octet-stream")
	upReq.Header.Set("As-Task", "false")

	upResp, err := streamCli.Do(upReq)
	if err != nil {
		return fmt.Errorf("流式直传写入目标盘失败: %w", err)
	}
	defer upResp.Body.Close()
	if upResp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	raw, _ := io.ReadAll(upResp.Body)
	low := strings.ToLower(string(raw))
	if strings.Contains(low, "flood_wait") || strings.Contains(low, "too many requests") {
		return fmt.Errorf("%w: %s", ErrRateLimited, string(raw))
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("流式直传响应解析失败(HTTP %d): %s", upResp.StatusCode, string(raw))
	}
	if out.Code != 200 {
		return fmt.Errorf("OpenList 流式上传失败(%s): %s (code=%d)", path.Base(dstRemotePath), out.Message, out.Code)
	}
	return nil
}

// UploadFile 使用 /api/fs/put 流式上传本地文件至目标路径
func (c *Client) UploadFile(ctx context.Context, localPath, remotePath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	return c.uploadReader(ctx, f, st.Size(), remotePath, true)
}

func (c *Client) UploadBytes(ctx context.Context, data []byte, remotePath string) error {
	return c.uploadReader(ctx, bytes.NewReader(data), int64(len(data)), remotePath, true)
}

func (c *Client) uploadReader(ctx context.Context, r io.ReadSeeker, size int64, remotePath string, allowRetry bool) error {
	c.mu.RLock()
	base, tok, user := c.baseURL, c.token, c.username
	c.mu.RUnlock()
	if tok == "" && user != "" {
		var err error
		if tok, err = c.Login(ctx); err != nil {
			return err
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/api/fs/put", r)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", tok)
	req.Header.Set("File-Path", url.PathEscape(remotePath))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("As-Task", "false")

	upCli := &http.Client{Timeout: 60 * time.Minute}
	resp, err := upCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		return ErrRateLimited
	}
	raw, _ := io.ReadAll(resp.Body)
	low := strings.ToLower(string(raw))
	if strings.Contains(low, "flood_wait") || strings.Contains(low, "too many requests") {
		return fmt.Errorf("%w: %s", ErrRateLimited, string(raw))
	}

	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("上传响应解析失败(HTTP %d): %s", resp.StatusCode, string(raw))
	}
	if out.Code == 401 && allowRetry && user != "" {
		if _, err := c.Login(ctx); err == nil {
			_, _ = r.Seek(0, io.SeekStart)
			return c.uploadReader(ctx, r, size, remotePath, false)
		}
	}
	if out.Code != 200 {
		return fmt.Errorf("OpenList 上传失败(%s): %s (code=%d)", path.Base(remotePath), out.Message, out.Code)
	}
	return nil
}
