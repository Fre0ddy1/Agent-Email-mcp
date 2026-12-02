package provider

import "testing"

func TestDetectPreset(t *testing.T) {
	cases := []struct {
		email string
		want  string
	}{
		{"alice@qq.com", "qq"},
		{"bob@foxmail.com", "qq"},
		{"carol@163.com", "163"},
		{"dave@126.com", "126"},
		{"eve@icloud.com", "icloud"},
		{"frank@aliyun.com", "aliyun"},
		{"grace@example.org", "custom"},
	}
	for _, tc := range cases {
		got := DetectPreset(tc.email)
		if got.ID != tc.want {
			t.Errorf("DetectPreset(%q) = %q, want %q", tc.email, got.ID, tc.want)
		}
	}
}

func TestResolveSpecialFolder(t *testing.T) {
	folders := []Folder{
		{Name: "INBOX", SpecialUse: SpecialInbox},
		{Name: "Sent Messages"},
		{Name: "已删除"},
		{Name: "CustomTrash", SpecialUse: SpecialTrash},
	}
	if got := ResolveSpecialFolder(folders, SpecialTrash); got != "CustomTrash" {
		t.Fatalf("expected SPECIAL-USE priority, got %q", got)
	}
	if got := ResolveSpecialFolder(folders, SpecialSent); got != "Sent Messages" {
		t.Fatalf("expected fallback Sent Messages, got %q", got)
	}
}
