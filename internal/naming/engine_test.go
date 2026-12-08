package naming

import (
	"strings"
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

func TestNormalizeKeyStripsStatusNoise(t *testing.T) {
	cases := map[string]string{
		"剧名 [连载中]":  "剧名",
		"【剧名】已完结":   "剧名",
		"全班地鐵求生":    "全班地铁求生",
		"剧名 更新至12集": "剧名",
		"剧名-Full":   "剧名full",
	}
	for in, want := range cases {
		if got := NormalizeKey(in); got != want {
			t.Errorf("NormalizeKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEpisodeFileName(t *testing.T) {
	drama := config.NamingProfile{Mode: "drama", FileTemplate: "第{ep:03d}集.mp4"}
	if got := EpisodeFileName(drama, "剧名", "连载中", 7, ".mp4"); got != "第007集.mp4" {
		t.Errorf("got %q", got)
	}
	raw := config.NamingProfile{Mode: "raw", FileTemplate: "不该生效.mp4"}
	if got := EpisodeFileName(raw, "剧名", "", 12, ".mp4"); got != "第012集.mp4" {
		t.Errorf("raw 模式应退回标准命名，got %q", got)
	}
	noExt := config.NamingProfile{Mode: "drama", FileTemplate: "第{ep:03d}集"}
	if got := EpisodeFileName(noExt, "剧名", "", 3, ".mp4"); got != "第003集.mp4" {
		t.Errorf("模板缺扩展名时应补 .mp4，got %q", got)
	}
	empty := config.NamingProfile{Mode: "drama"}
	if got := EpisodeFileName(empty, "剧名", "", 1, ".mp4"); got != "第001集.mp4" {
		t.Errorf("空模板应退回标准命名，got %q", got)
	}
}

func TestFolderName(t *testing.T) {
	drama := config.NamingProfile{Mode: "drama", FolderTemplate: "{title} [{status}]"}
	if got := FolderName(drama, "剧名", "连载中"); got != "剧名 [连载中]" {
		t.Errorf("got %q", got)
	}
	raw := config.NamingProfile{Mode: "raw", FolderTemplate: "{title}"}
	if got := FolderName(raw, "剧名", "已完结"); got != "剧名 [已完结]" {
		t.Errorf("raw 模式应退回默认目录名，got %q", got)
	}
	// 目录模板里的多级路径应保留层级；空字段会被安全剔除，不会产生空目录名
	multi := config.NamingProfile{Mode: "code", FolderTemplate: "{actor}/{code}"}
	if got := FolderName(multi, "剧名", ""); got != "未知主演" {
		t.Errorf("多级模板输出 = %q, want 未知主演", got)
	}
}

func TestSanitizeFileNameRemovesIllegalChars(t *testing.T) {
	got := sanitizeFileName(`a/b\c:d*e?f"g<h>i|j`)
	for _, bad := range []string{"/", "\\", ":", "*", "?", "\"", "<", ">", "|"} {
		if strings.Contains(got, bad) {
			t.Errorf("sanitizeFileName 未清理字符 %q: %q", bad, got)
		}
	}
}

func TestResolveDramaTitleSeasonFallback(t *testing.T) {
	if got := ResolveDramaTitle("/归档/某剧/第2季"); got != "某剧 第2季" {
		t.Errorf("got %q", got)
	}
	if got := ResolveDramaTitle("/归档/某剧"); got != "某剧" {
		t.Errorf("got %q", got)
	}
}

func TestApplyProfileRawKeepsFileName(t *testing.T) {
	res := ApplyProfile(nil, config.NamingProfile{Mode: "raw"}, ResolveInput{
		RawFileName: "【1080P】原名.mp4",
		ParentDir:   "/src/sub",
	})
	if res.TargetFile != "【1080P】原名.mp4" {
		t.Errorf("raw 模式应保持原文件名，got %q", res.TargetFile)
	}
}

func TestApplyProfileDramaWithoutEpisodeFallsBack(t *testing.T) {
	prof := config.NamingProfile{
		Mode:           "drama",
		FolderTemplate: "{title} [{status}]",
		FileTemplate:   "第{ep:03d}集.mp4",
	}
	res := ApplyProfile(nil, prof, ResolveInput{
		RawFileName: "花絮特辑.mp4",
		ParentDir:   "/归档/某剧",
		Status:      "连载中",
	})
	if !res.Fallback {
		t.Errorf("未识别集数时应标记 Fallback")
	}
	if res.TargetFile != "花絮特辑.mp4" {
		t.Errorf("兜底应保留原文件名，got %q", res.TargetFile)
	}
}
