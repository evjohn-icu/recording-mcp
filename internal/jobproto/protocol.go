// Package jobproto defines the persisted processing stages and their payloads.
package jobproto

const (
	StageIngest      = "ingest"
	StageASR         = "asr"
	StageExtract     = "extract"
	StagePublish     = "publish"
	StageCurate      = "curate"
	StageEmbed       = "embed"
	StageConsolidate = "consolidate"
	StageWorldline   = "worldline"
	StageAudioPrefix = "audio_"

	// ExtractProcessorVersion versions both extract job identity and analysis coverage.
	ExtractProcessorVersion = "extract-v1"
)

type ExtractPayload struct {
	ConversationID string   `json:"conversation_id"`
	RecordingID    string   `json:"recording_id"`
	SegmentID      string   `json:"segment_id"`
	TurnIDs        []string `json:"turn_ids"`
}

type PublishPayload struct {
	ConversationID string `json:"conversation_id"`
}

type CuratePayload struct {
	ConversationID    string `json:"conversation_id"`
	AnnotationVersion string `json:"annotation_version"`
}

type EmbedPayload struct {
	ConversationID string `json:"conversation_id"`
}
