package main

import "testing"

func TestApplyFeatures(t *testing.T) {
	job := Job{MusicFile: "m.mp3", LogoFile: "l.png", TextOverlay: "hi", Subtitles: true, SubFile: "s.srt",
		Zoom: true, Enhance: true, Fade: true, SilenceCut: true, Speed: 1.5, SourceType: "file"}
	applyFeatures(&job, FeatureSet{})
	if job.MusicFile != "" || job.LogoFile != "" || job.TextOverlay != "" {
		t.Fatalf("media features not stripped: %+v", job)
	}
	if job.Subtitles || job.SubFile != "" {
		t.Fatalf("subtitle features not stripped: %+v", job)
	}
	if job.Zoom || job.Enhance || job.Fade || job.SilenceCut || job.Speed != 1 {
		t.Fatalf("effects not stripped: %+v", job)
	}
	// URL job with subtitles on but SRT upload off keeps auto subtitles
	job2 := Job{Subtitles: true, SubFile: "s.srt", SourceType: "url"}
	f := allFeatures()
	f.SRTUpload = false
	applyFeatures(&job2, f)
	if !job2.Subtitles || job2.SubFile != "" {
		t.Fatalf("url auto-subtitle should survive SRT-off: %+v", job2)
	}
}

func TestSanitizePlanConfig(t *testing.T) {
	c := sanitizePlanConfig(PlanConfig{MaxReels: 99, DailyJobs: -5, MaxQuality: 999})
	if c.MaxReels != 20 || c.DailyJobs != 0 || c.MaxQuality != 720 {
		t.Fatalf("bad sanitize: %+v", c)
	}
}

func TestDefaultPlanConfigs(t *testing.T) {
	d := defaultPlanConfigs()
	if d["free"].MaxReels != 4 || d["free"].DailyJobs != 3 || d["free"].Story {
		t.Fatalf("free defaults wrong: %+v", d["free"])
	}
	if !d["agency"].Story {
		t.Fatalf("agency should allow story")
	}
}
