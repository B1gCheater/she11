package commander

import (
	"strings"
	"testing"
)

func TestRemoteBaseName(t *testing.T) {
	cases := map[string]string{
		"/var/log/app.log":         "app.log",
		"/var/log/":                "log",
		"D:\\data\\report.txt":     "report.txt",
		"D:\\data\\sub\\":          "sub",
		"C:/Users/ghost/a b.txt":   "a b.txt",
		"\\\\server\\share\\f.txt": "f.txt",
		"":                         "",
		"plain.txt":                "plain.txt",
		"D:\\":                     "D",
	}
	for in, want := range cases {
		if got := remoteBaseName(in); got != want {
			t.Errorf("remoteBaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAttachmentDisposition(t *testing.T) {
	if got := attachmentDisposition("report.txt"); got != `attachment; filename="report.txt"` {
		t.Fatalf("ascii disposition = %q", got)
	}
	got := attachmentDisposition("中文 文件.txt")
	if !strings.Contains(got, `filename="__ __.txt"`) {
		t.Fatalf("missing ascii fallback: %q", got)
	}
	if !strings.Contains(got, "filename*=UTF-8''%E4%B8%AD%E6%96%87%20%E6%96%87%E4%BB%B6.txt") {
		t.Fatalf("missing rfc5987 name: %q", got)
	}
	if got := attachmentDisposition(`a"b\\c.txt`); strings.Contains(got, `"a"b`) {
		t.Fatalf("unsafe quote kept: %q", got)
	}
}
