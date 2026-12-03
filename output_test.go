package main

import (
	"path/filepath"
	"testing"
)

func TestNormalizeOutputPath(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"  ", "", false},
		{`D:`, `D:\ReelStudio`, false},
		{`D:\`, `D:\ReelStudio`, false},
		{`E:\My Videos\Reels`, `E:\My Videos\Reels`, false},
		{`"F:\Videos"`, `F:\Videos`, false},
		{"/home/user/Videos", "/home/user/Videos", false},
		{"relative/path", "", true},
		{"Videos", "", true},
	}
	for _, c := range cases {
		got, err := normalizeOutputPath(c.in)
		if c.wantErr && err == nil {
			t.Errorf("normalizeOutputPath(%q): want error, got %q", c.in, got)
		}
		if !c.wantErr && (err != nil || got != c.want) {
			t.Errorf("normalizeOutputPath(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestOutputRootForAndJobOutDir(t *testing.T) {
	old := outputRoot
	outputRoot = "/default/root"
	defer func() { outputRoot = old }()

	u := &User{}
	if outputRootFor(u) != "/default/root" {
		t.Fatal("empty setting should use default")
	}
	u.Settings.OutputFolder = "/custom/videos"
	if outputRootFor(u) != "/custom/videos" {
		t.Fatal("custom setting not honored")
	}
	if outputRootFor(nil) != "/default/root" {
		t.Fatal("nil user should use default")
	}
	j := &Job{ID: 7}
	if jobOutDir(j) != filepath.Join("/default/root", "7") {
		t.Fatalf("legacy job dir wrong: %s", jobOutDir(j))
	}
	j.OutputDir = "/custom/videos/7"
	if jobOutDir(j) != "/custom/videos/7" {
		t.Fatal("recorded output dir not honored")
	}
}
