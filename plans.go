package main

// Admin-configurable plan limits and feature switches.
// The admin decides, per plan (Free/Pro/Agency), how many reels and daily
// videos users get and which features are enabled (subtitles, SRT upload,
// background music, logo, text, AI captions, effects, batch, thumbnail,
// brand kit). Enforcement is server-side; the UI mirrors it.

import (
	"encoding/json"
	"net/http"
)

type FeatureSet struct {
	Subtitles bool `json:"subtitles"`
	SRTUpload bool `json:"srtUpload"`
	Music     bool `json:"music"`
	Logo      bool `json:"logo"`
	Text      bool `json:"text"`
	AICaption bool `json:"aiCaption"`
	Effects   bool `json:"effects"`
	Batch     bool `json:"batch"`
	Thumbnail bool `json:"thumbnail"`
	BrandKit  bool `json:"brandKit"`
}

func allFeatures() FeatureSet {
	return FeatureSet{Subtitles: true, SRTUpload: true, Music: true, Logo: true, Text: true,
		AICaption: true, Effects: true, Batch: true, Thumbnail: true, BrandKit: true}
}

type PlanConfig struct {
	MaxReels   int        `json:"maxReels"`
	DailyJobs  int        `json:"dailyJobs"`
	MaxQuality int        `json:"maxQuality"`
	Story      bool       `json:"story"`
	Features   FeatureSet `json:"features"`
}

func defaultPlanConfigs() map[string]PlanConfig {
	return map[string]PlanConfig{
		"free":   {MaxReels: 4, DailyJobs: 3, MaxQuality: 720, Story: false, Features: allFeatures()},
		"pro":    {MaxReels: 8, DailyJobs: 20, MaxQuality: 1080, Story: false, Features: allFeatures()},
		"agency": {MaxReels: 12, DailyJobs: 9999, MaxQuality: 1080, Story: true, Features: allFeatures()},
	}
}

// planConfigs returns the effective configs (defaults merged with saved).
func planConfigs() map[string]PlanConfig {
	out := defaultPlanConfigs()
	for k, v := range store.Settings.Plans {
		if _, ok := out[k]; ok {
			out[k] = v
		}
	}
	return out
}

func planConfigFor(u *User) PlanConfig {
	return planConfigs()[effectivePlan(u)]
}

func featuresFor(u *User) FeatureSet {
	if u.Role == "superadmin" {
		return allFeatures()
	}
	return planConfigFor(u).Features
}

// applyFeatures strips disabled features from a job (server-side enforcement).
func applyFeatures(job *Job, f FeatureSet) {
	if !f.Music {
		job.MusicFile = ""
	}
	if !f.Logo {
		job.LogoFile = ""
	}
	if !f.Text {
		job.TextOverlay = ""
	}
	if !f.Subtitles {
		job.Subtitles = false
	}
	if !f.SRTUpload {
		job.SubFile = ""
		if job.Subtitles && job.SourceType != "url" {
			// uploaded-file jobs can only get subtitles from an SRT
			job.Subtitles = false
		}
	}
	if !f.Effects {
		job.Zoom = false
		job.Enhance = false
		job.Fade = false
		job.SilenceCut = false
		job.Speed = 1
	}
}

func sanitizePlanConfig(c PlanConfig) PlanConfig {
	if c.MaxReels < 1 {
		c.MaxReels = 1
	}
	if c.MaxReels > 20 {
		c.MaxReels = 20
	}
	if c.DailyJobs < 0 {
		c.DailyJobs = 0
	}
	if c.DailyJobs > 9999 {
		c.DailyJobs = 9999
	}
	if c.MaxQuality != 480 && c.MaxQuality != 720 && c.MaxQuality != 1080 {
		c.MaxQuality = 720
	}
	return c
}

func handleAdminGetPlans(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil || !isAdmin(u) {
		writeErr(w, 403, "অ্যাডমিন অ্যাক্সেস লাগবে")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	writeJSON(w, 200, map[string]any{"plans": planConfigs()})
}

func handleAdminSavePlans(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil || !isAdmin(u) {
		writeErr(w, 403, "অ্যাডমিন অ্যাক্সেস লাগবে")
		return
	}
	var req struct {
		Plans map[string]PlanConfig `json:"plans"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Plans) == 0 {
		writeErr(w, 400, "ভুল তথ্য")
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if store.Settings.Plans == nil {
		store.Settings.Plans = map[string]PlanConfig{}
	}
	for k, v := range req.Plans {
		if k == "free" || k == "pro" || k == "agency" {
			store.Settings.Plans[k] = sanitizePlanConfig(v)
		}
	}
	saveStoreLocked()
	writeJSON(w, 200, map[string]any{"ok": true, "plans": planConfigs()})
}
