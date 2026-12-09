package naming

import (
	"testing"

	"github.com/guihuatu2022/2027-openlist-helper/internal/config"
)

func TestExtractCode(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"hhd800.com@SSIS-816_4K.mp4", "SSIS-816"},
		{"IPX-952_English_Title_1080p.mkv", "IPX-952"},
		{"FC2-PPV-1234567_HD.mp4", "FC2-PPV-1234567"},
		{"2026周末自驾游记录.mp4", ""},
		{"第001集.mp4", ""},
	}
	for _, tc := range cases {
		if got := ExtractCode(tc.in); got != tc.want {
			t.Errorf("ExtractCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCleanDramaTitleAndFolderName(t *testing.T) {
	if got := CleanDramaTitle("爸爸去哪儿了 [连载中]"); got != "爸爸去哪儿了" {
		t.Errorf("CleanDramaTitle got %q", got)
	}
	if got := CleanDramaTitle("妈妈去哪儿了【已完结】"); got != "妈妈去哪儿了" {
		t.Errorf("CleanDramaTitle got %q", got)
	}
	gotFolder := FolderName(config.NamingProfile{Mode: "drama"}, "爸爸去哪儿了", "连载中")
	if gotFolder != "爸爸去哪儿了 [连载中]" {
		t.Errorf("FolderName fallback got %q", gotFolder)
	}
}

func TestFormatCodeFilename(t *testing.T) {
	got := FormatCodeFilename("ssis-816", "三上悠亚", "特别纪念典藏版", ".mp4")
	want := "【SSIS-816】【三上悠亚】【特别纪念典藏版】.mp4"
	if got != want {
		t.Errorf("FormatCodeFilename = %q, want %q", got, want)
	}
}

func TestFormatCodeFilenameStripsDuplicateCode(t *testing.T) {
	got := FormatCodeFilename("SSIS-816", "三上悠亚", "SSIS-816 毕业纪念特别篇", ".mp4")
	want := "【SSIS-816】【三上悠亚】【毕业纪念特别篇】.mp4"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
