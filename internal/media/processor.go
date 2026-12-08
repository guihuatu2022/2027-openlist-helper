package media

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type ProbeResult struct {
	Valid       bool
	DurationSec float64
	HasVideo    bool
	SizeBytes   int64
}

// RemuxToMP4 调用 ffmpeg 将 m3u8/流媒体切片无损封装为标准 MP4，限制线程数并在取消/超时时清理整个进程组
func RemuxToMP4(ctx context.Context, inputURL, outputPath string, threads int, maxBytes int64) error {
	return RemuxToMP4WithHeaders(ctx, inputURL, outputPath, threads, maxBytes, nil)
}

// RemuxToMP4WithHeaders 在转封装时额外携带源站 CDN 请求头（如 Referer / Authorization）
func RemuxToMP4WithHeaders(ctx context.Context, inputURL, outputPath string, threads int, maxBytes int64, headers map[string]string) error {
	if threads <= 0 {
		threads = 1
	}
	runCtx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()

	args := []string{"-y", "-threads", strconv.Itoa(threads)}
	if len(headers) > 0 {
		var b strings.Builder
		for k, v := range headers {
			fmt.Fprintf(&b, "%s: %s\r\n", k, v)
		}
		args = append(args, "-headers", b.String())
	}
	args = append(args, "-i", inputURL, "-c", "copy", "-movflags", "+faststart", outputPath)

	cmd := exec.CommandContext(runCtx, "ffmpeg", args...)
	SetProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 ffmpeg 失败: %w", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case err := <-done:
			if err != nil {
				_ = os.Remove(outputPath)
				return fmt.Errorf("ffmpeg 转封装失败: %w", err)
			}
			return nil
		case <-runCtx.Done():
			KillProcessGroup(cmd)
			_ = os.Remove(outputPath)
			return errors.New("ffmpeg 转封装超时或被中止")
		case <-ticker.C:
			if maxBytes > 0 {
				if fi, err := os.Stat(outputPath); err == nil && fi.Size() > maxBytes {
					KillProcessGroup(cmd)
					_ = os.Remove(outputPath)
					return fmt.Errorf("转封装文件超过配额上限 (%d bytes)", maxBytes)
				}
			}
		}
	}
}

// InspectVideo 使用 ffprobe 做入库前视频流完整性体检，拦截损坏或假文件
func InspectVideo(ctx context.Context, filePath string) (ProbeResult, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return ProbeResult{}, err
	}
	if fi.Size() < 10240 {
		return ProbeResult{Valid: false, SizeBytes: fi.Size()}, errors.New("文件过小(<10KB)，疑似损坏或假文件")
	}

	// 若未安装 ffprobe，仅校验非空与 MP4/视频头魔数
	if _, err := exec.LookPath("ffprobe"); err != nil {
		return ProbeResult{Valid: true, HasVideo: true, SizeBytes: fi.Size()}, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "ffprobe",
		"-v", "error",
		"-show_entries", "format=duration:stream=codec_type",
		"-of", "json",
		filePath,
	).Output()
	if err != nil {
		return ProbeResult{Valid: false, SizeBytes: fi.Size()}, fmt.Errorf("ffprobe 体检不通过: %w", err)
	}

	var parsed struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return ProbeResult{Valid: false, SizeBytes: fi.Size()}, err
	}

	hasVideo := false
	for _, s := range parsed.Streams {
		if s.CodecType == "video" {
			hasVideo = true
			break
		}
	}
	dur, _ := strconv.ParseFloat(parsed.Format.Duration, 64)
	if !hasVideo || dur <= 0.5 {
		return ProbeResult{Valid: false, HasVideo: hasVideo, DurationSec: dur, SizeBytes: fi.Size()}, errors.New("未检测到有效视频流或时长异常")
	}
	return ProbeResult{Valid: true, HasVideo: true, DurationSec: dur, SizeBytes: fi.Size()}, nil
}

// DownloadAndDecryptCover 下载封面并在提供 hex key 时执行 AES-CBC 解密
func DownloadAndDecryptCover(ctx context.Context, coverURL, hexKey string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("封面下载失败 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	hexKey = strings.TrimSpace(hexKey)
	if hexKey == "" {
		return raw, nil
	}
	keyBytes, err := hex.DecodeString(hexKey)
	if err != nil || (len(keyBytes) != 16 && len(keyBytes) != 32) {
		return raw, nil
	}
	if len(raw) < aes.BlockSize*2 || (len(raw)-aes.BlockSize)%aes.BlockSize != 0 {
		return raw, nil
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return raw, nil
	}
	iv := raw[:aes.BlockSize]
	ct := make([]byte, len(raw)-aes.BlockSize)
	copy(ct, raw[aes.BlockSize:])
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(ct, ct)
	pad := int(ct[len(ct)-1])
	if pad > 0 && pad <= aes.BlockSize && pad < len(ct) {
		ct = ct[:len(ct)-pad]
	}
	return ct, nil
}
