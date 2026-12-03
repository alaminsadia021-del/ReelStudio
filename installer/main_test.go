package main

import (
	"testing"
)

func TestNormalizeDir(t *testing.T) {
	def := `C:\Users\x\AppData\Local\ReelStudio`
	cases := []struct{ in, want string }{
		{"", def},
		{"   ", def},
		{`D:\ReelStudio`, `D:\ReelStudio`},
		{`D:`, `D:\ReelStudio`},
		{`D:\`, `D:\ReelStudio`},
		{`E:\Apps\RS`, `E:\Apps\RS`},
		{`"F:\My Apps\ReelStudio"`, `F:\My Apps\ReelStudio`},
		{`d:/Games/RS`, `d:\Games\RS`},
	}
	for _, c := range cases {
		if got := normalizeDir(c.in, def); got != c.want {
			t.Errorf("normalizeDir(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
