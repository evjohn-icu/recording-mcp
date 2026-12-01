package app

import (
	"context"
	"slices"
	"strings"
	"time"

	"recordingmcp/internal/workerstatus"
)

// ASRCapability describes whether an upload can be transcribed right now.
// GPU diagnostics come from the freshest live worker so the UI can explain a
// degraded local runtime instead of only reporting a boolean.
type ASRCapability struct {
	Provider        string `json:"provider"`
	Configured      bool   `json:"configured"`
	WorkerAvailable bool   `json:"worker_available"`
	Available       bool   `json:"available"`
	Reason          string `json:"reason,omitempty"`
	GPUName         string `json:"gpu_name,omitempty"`
	VRAMTotalMB     int    `json:"vram_total_mb"`
	VRAMFreeMB      int    `json:"vram_free_mb"`
	Device          string `json:"device,omitempty"`
	Dtype           string `json:"dtype,omitempty"`
	Error           string `json:"error,omitempty"`
}

// GeneratorCapability reports whether candidate extraction is enabled.
type GeneratorCapability struct {
	Enabled bool `json:"enabled"`
}

// ConsolidationsCapability reports whether cross-session consolidation can run
// right now. It needs both a configured consolidation generator and a live
// worker executing the consolidate stage.
type ConsolidationsCapability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// RetrievalCapability reports which retrieval versions can be selected. The
// default stays v1 unless daily search is enabled at startup: even then v2
// only becomes the default through the daily profile, never silently.
type RetrievalCapability struct {
	DefaultVersion string `json:"default_version"`
	// DailySearch reports the startup --daily-search profile: hybrid search
	// defaults to v2 with rrf fusion unless the caller constrains the query.
	DailySearch bool `json:"daily_search,omitempty"`
	// DefaultFusion is only set under the daily profile ("rrf"); it names the
	// fusion the web layer applies when the request omits fusion.
	DefaultFusion string `json:"default_fusion,omitempty"`
	V2Available   bool   `json:"v2_available"`
	// V3Available reports an experimentally configured admission policy. It
	// never changes the default version.
	V3Available bool `json:"v3_available"`
}

// WorkerCapability describes the live worker pool.
type WorkerCapability struct {
	Alive bool `json:"alive"`
	Count int  `json:"count"`
}

// Limits carries request limits the UI needs to enforce before uploading.
type Limits struct {
	UploadBytes int64 `json:"upload_bytes"`
}

// Capabilities is the single startup answer the UI uses to explain what this
// installation can do instead of letting a user queue work nothing can run.
type Capabilities struct {
	Version        string                   `json:"version"`
	ASR            ASRCapability            `json:"asr"`
	Generator      GeneratorCapability      `json:"generator"`
	Retrieval      RetrievalCapability      `json:"retrieval"`
	Worker         WorkerCapability         `json:"worker"`
	Consolidations ConsolidationsCapability `json:"consolidations"`
	Limits         Limits                   `json:"limits"`
}

// MaxUploadBytes is the hard multipart upload bound shared by the importer and
// the capabilities response.
const MaxUploadBytes int64 = 2 << 30

// Capabilities derives the answer from the configured ASR provider and the
// fresh worker heartbeats.
func (s *Service) Capabilities(ctx context.Context) (Capabilities, error) {
	retrieval := RetrievalCapability{
		DefaultVersion: "v1",
		V2Available:    true,
		V3Available: s.AdmissionPolicy != nil && s.AdmissionPolicy.Validate(false) == nil &&
			s.CandidateAssessor != nil && s.Semantic != nil && s.AdmissionPolicy.MatchesIdentity(s.Semantic.Describe()),
	}
	if s.DailySearch {
		retrieval.DefaultVersion = "v2"
		retrieval.DailySearch = true
		retrieval.DefaultFusion = "rrf"
	}
	out := Capabilities{
		Version:   "beta",
		Retrieval: retrieval,
		Limits:    Limits{UploadBytes: MaxUploadBytes},
	}
	provider := strings.TrimSpace(s.ASRProvider)
	out.ASR.Provider = provider
	out.ASR.Configured = provider != "" && provider != "off"

	workers, err := workerstatus.ReadHeartbeats(ctx, s.Store.DB(), time.Now(), 30*time.Second)
	if err != nil {
		return Capabilities{}, err
	}
	var freshest *workerstatus.Heartbeat
	for i, w := range workers {
		if !w.Alive {
			continue
		}
		out.Worker.Alive = true
		out.Worker.Count++
		if w.GeneratorEnabled {
			out.Generator.Enabled = true
		}
		if w.ASRAvailable {
			out.ASR.WorkerAvailable = true
		}
		// A worker only maintains consolidations when it both runs the
		// consolidate stage and carries a non-off consolidation generator.
		if w.ConsolidateAvailable && w.ConsolidateEnabled && slices.Contains(w.Stages, "consolidate") {
			out.Consolidations.Available = true
		}
		if freshest == nil || w.LastSeenAt.After(freshest.LastSeenAt) {
			freshest = &workers[i]
		}
	}
	if freshest != nil {
		out.ASR.GPUName = freshest.GPUName
		out.ASR.VRAMTotalMB = freshest.VRAMTotalMB
		out.ASR.VRAMFreeMB = freshest.VRAMFreeMB
		out.ASR.Device = freshest.ASRDevice
		out.ASR.Dtype = freshest.ASRDtype
		out.ASR.Error = freshest.ASRError
	}
	asrReason := strings.TrimSpace(s.ASRInitError)
	if asrReason == "" && freshest != nil {
		asrReason = strings.TrimSpace(freshest.ASRError)
	}

	out.ASR.Available = out.ASR.Configured && out.Worker.Alive && out.ASR.WorkerAvailable && asrReason == ""
	switch {
	case !out.ASR.Configured:
		out.ASR.Reason = "asr_not_configured"
	case !out.Worker.Alive:
		out.ASR.Reason = "worker_offline"
	case strings.HasPrefix(asrReason, "gpu_unavailable"):
		out.ASR.Reason = "gpu_unavailable"
	case asrReason != "":
		out.ASR.Reason = "model_probe_failed"
	case !out.ASR.WorkerAvailable:
		out.ASR.Reason = "worker_asr_mismatch"
	}
	if !out.Consolidations.Available {
		out.Consolidations.Reason = "no_consolidate_worker"
	}
	return out, nil
}
