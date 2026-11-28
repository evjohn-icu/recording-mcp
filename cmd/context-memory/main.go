package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"recordingmcp/internal/app"
	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/audioanalysis"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/contextbuild"
	"recordingmcp/internal/decision"
	"recordingmcp/internal/mcpserver"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/pipeline"
	"recordingmcp/internal/plane"
	"recordingmcp/internal/profile"
	"recordingmcp/internal/projection"
	"recordingmcp/internal/semantic"
)

// scopedDecisionTrail binds the MCP tool to the resolved profile scope without
// letting a caller pick another profile's events.
type scopedDecisionTrail struct {
	inner *app.DecisionTrailService
	scope string
}

func (s *scopedDecisionTrail) Build(ctx context.Context, _ string, q app.DecisionQuery) (app.DecisionTrail, error) {
	return s.inner.Build(ctx, s.scope, q)
}

type DecisionTrailInput struct {
	Scope          string `json:"scope,omitempty" jsonschema:"ignored; the server uses the resolved profile scope"`
	TopicID        string `json:"topic_id,omitempty"`
	KnownAt        string `json:"known_at,omitempty"`
	IncludeHistory *bool  `json:"include_history,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	MaxBytes       int    `json:"max_bytes,omitempty"`
}

type ConversationInput struct {
	ConversationID string `json:"conversation_id"`
	IncludeTurns   bool   `json:"include_turns,omitempty"`
	IncludeAmbient bool   `json:"include_ambient,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Offset         int    `json:"offset,omitempty"`
}
type ItemInput struct {
	ID           string `json:"id"`
	IncludeStale bool   `json:"include_stale,omitempty"`
}
type TopicsInput struct {
	ConversationID string `json:"conversation_id,omitempty"`
}
type StatusInput struct {
	ConversationID string `json:"conversation_id"`
}
type IngestSourceInput struct {
	Provider           string  `json:"provider"`
	ProviderRequestID  string  `json:"provider_request_id"`
	DeviceID           string  `json:"device_id"`
	RecordingID        string  `json:"recording_id"`
	ConversationID     string  `json:"conversation_id,omitempty"`
	SegmentID          string  `json:"segment_id"`
	SegmentOffsetMS    int64   `json:"segment_offset_ms"`
	SegmentDurationMS  int64   `json:"segment_duration_ms"`
	TranscriptRevision string  `json:"transcript_revision"`
	SupersedesRevision string  `json:"supersedes_revision,omitempty"`
	CompletionStatus   string  `json:"completion_status"`
	RecordingStartedAt *string `json:"recording_started_at,omitempty"`
	CaptureTimezone    *string `json:"capture_timezone,omitempty"`
	SourceAudioSHA256  *string `json:"source_audio_sha256,omitempty"`
	SourceRef          *string `json:"source_ref,omitempty"`
	ReceivedAt         *string `json:"received_at,omitempty"`
	Model              *string `json:"model,omitempty"`
	ResourceID         *string `json:"resource_id,omitempty"`
	ServerLogID        *string `json:"server_log_id,omitempty"`
	RawEnvelope        any     `json:"raw_envelope,omitempty"`
}
type IngestTurnInput struct {
	ID              string   `json:"id"`
	OriginalIndex   int      `json:"original_index"`
	Text            string   `json:"text"`
	LocalStartMS    *int64   `json:"local_start_ms,omitempty"`
	LocalEndMS      *int64   `json:"local_end_ms,omitempty"`
	GlobalStartMS   *int64   `json:"global_start_ms,omitempty"`
	GlobalEndMS     *int64   `json:"global_end_ms,omitempty"`
	SpeakerScopedID *string  `json:"speaker_scoped_id,omitempty"`
	SpeakerEntityID *string  `json:"speaker_entity_id,omitempty"`
	Confidence      *float64 `json:"confidence,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}
type IngestInput struct {
	ContractVersion string            `json:"contract_version"`
	Source          IngestSourceInput `json:"source"`
	Turns           []IngestTurnInput `json:"turns"`
	RawSource       any               `json:"raw_source,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
}
type ApplyAnnotationsInput struct {
	ConversationID    string                       `json:"conversation_id"`
	ExpectedVersion   string                       `json:"expected_version"`
	AnnotationVersion string                       `json:"annotation_version"`
	AnnotationBasis   string                       `json:"annotation_basis,omitempty"`
	Summary           string                       `json:"summary,omitempty"`
	Title             string                       `json:"title"`
	RecordingID       string                       `json:"recording_id,omitempty"`
	Topics            []memory.TopicAnnotation     `json:"topics"`
	Notes             []memory.NoteAnnotation      `json:"notes"`
	TurnTopics        []memory.TurnTopicAnnotation `json:"turn_topics"`
}
type HistoryInput struct {
	ConversationID string `json:"conversation_id"`
}
type HistoryResult struct {
	Experimental   bool                        `json:"experimental"`
	ConversationID string                      `json:"conversation_id"`
	Revisions      []memory.AnnotationSnapshot `json:"revisions"`
}
type ConversationResult struct {
	Experimental   bool                    `json:"experimental"`
	ConversationID string                  `json:"conversation_id"`
	Title          string                  `json:"title"`
	Topics         memory.TopicList        `json:"topics"`
	Context        memory.Page             `json:"context"`
	Processing     memory.ProcessingStatus `json:"processing"`
}
type ListConversationsInput struct {
	TopicID       string `json:"topic_id,omitempty"`
	Status        string `json:"status,omitempty"`
	StartedAfter  string `json:"started_after,omitempty"`
	StartedBefore string `json:"started_before,omitempty"`
	Limit         int    `json:"limit,omitempty"`
	Cursor        string `json:"cursor,omitempty"`
}
type GetEvidenceContextInput struct {
	TurnID   string `json:"turn_id"`
	Radius   int    `json:"radius,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}
type SearchMemoryInput struct {
	Text           string `json:"text"`
	Scope          string `json:"scope,omitempty"`
	TopicID        string `json:"topic_id,omitempty"`
	StartedAfter   string `json:"started_after,omitempty"`
	StartedBefore  string `json:"started_before,omitempty"`
	Limit          int    `json:"limit,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	IncludeStale   bool   `json:"include_stale,omitempty"`
	IncludeAmbient bool   `json:"include_ambient,omitempty"`
}
type CurrentContextInput struct {
	Query          string   `json:"query,omitempty"`
	PersonID       string   `json:"person_id,omitempty"`
	TopicID        string   `json:"topic_id,omitempty"`
	ConversationID string   `json:"conversation_id,omitempty"`
	Kinds          []string `json:"kinds,omitempty"`
	StartedAfter   string   `json:"started_after,omitempty"`
	StartedBefore  string   `json:"started_before,omitempty"`
	Audit          bool     `json:"audit,omitempty"`
	Limit          int      `json:"limit,omitempty"`
}
type ListMemoryLinksInput struct {
	Status  string `json:"status,omitempty"`
	TopicID string `json:"topic_id,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}
type ReviewMemoryLinkInput struct {
	LinkID string `json:"link_id"`
	Action string `json:"action"`
}
type MemoryLinkView struct {
	LinkID          string   `json:"link_id"`
	FromKind        string   `json:"from_kind"`
	FromID          string   `json:"from_id"`
	FromTitle       string   `json:"from_title,omitempty"`
	ToKind          string   `json:"to_kind"`
	ToID            string   `json:"to_id"`
	ToTitle         string   `json:"to_title,omitempty"`
	Relation        string   `json:"relation"`
	Reason          string   `json:"reason"`
	EvidenceTurnIDs []string `json:"evidence_turn_ids"`
	Confidence      float64  `json:"confidence"`
	Status          string   `json:"status"`
	Stale           bool     `json:"stale"`
	Model           string   `json:"model,omitempty"`
	CreatedAtMS     int64    `json:"created_at_ms"`
}
type MemoryLinkList struct {
	Links []MemoryLinkView `json:"links"`
}

type ProposeSpeakerBindingInput struct {
	RecordingID        string   `json:"recording_id"`
	SpeakerScopedID    string   `json:"speaker_scoped_id"`
	TranscriptRevision string   `json:"transcript_revision"`
	EvidenceTurnIDs    []string `json:"evidence_turn_ids,omitempty"`
	Model              string   `json:"model,omitempty"`
}
type ReviewSpeakerBindingInput struct {
	BindingID string `json:"binding_id"`
	Action    string `json:"action"`
	PersonID  string `json:"person_id,omitempty"`
	Reviewer  string `json:"reviewer"`
	Note      string `json:"note,omitempty"`
}
type GetSpeakerProjectionInput struct {
	RecordingID        string `json:"recording_id"`
	TranscriptRevision string `json:"transcript_revision"`
}
type SpeakerProjectionResult struct {
	Experimental       bool              `json:"experimental"`
	RecordingID        string            `json:"recording_id"`
	TranscriptRevision string            `json:"transcript_revision"`
	Projection         map[string]string `json:"projection"`
}
type ListSpeakerBindingsInput struct {
	RecordingID     string `json:"recording_id"`
	SpeakerScopedID string `json:"speaker_scoped_id,omitempty"`
}
type SpeakerBindingList struct {
	Experimental bool                    `json:"experimental"`
	Bindings     []memory.SpeakerBinding `json:"bindings"`
}

type ListConsolidationsInput struct {
	RegistrationID string `json:"registration_id,omitempty"`
	Limit          int    `json:"limit,omitempty"`
}

func memoryLinkView(l pipeline.MemoryLink) MemoryLinkView {
	return MemoryLinkView{
		LinkID: l.ID, FromKind: l.FromKind, FromID: l.FromID, FromTitle: l.FromTitle,
		ToKind: l.ToKind, ToID: l.ToID, ToTitle: l.ToTitle, Relation: l.Relation,
		Reason: l.Reason, EvidenceTurnIDs: l.EvidenceTurnIDs, Confidence: l.Confidence,
		Status: l.Status, Stale: l.Stale, Model: l.Model, CreatedAtMS: l.CreatedAt.UnixMilli(),
	}
}

// parseRFC3339 converts an optional RFC3339 timestamp string into a *time.Time.
// An empty value yields nil so callers can distinguish "unset" from a zero time.
func parseRFC3339(label, value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("%s must be an RFC3339 timestamp: %w", label, err)
	}
	return &t, nil
}

// decisionTrailBuilder is the read-only surface the MCP tool needs; the scope
// is fixed by the server, never by a tool argument.
type decisionTrailBuilder interface {
	Build(ctx context.Context, scope string, q app.DecisionQuery) (app.DecisionTrail, error)
}

func newServer(store *memory.Store, svc *app.Service, trail decisionTrailBuilder, readOnly bool) *mcp.Server {
	no := false
	s := mcp.NewServer(&mcp.Implementation{Name: "context-memory-experimental", Version: "0.1-experimental"}, &mcp.ServerOptions{Instructions: "Experimental local conversation memory for private audio transcripts. Results preserve source evidence and are not verified facts. Speaker labels are recording-scoped and never identify real people. No audio is downloaded or processed by this server."})
	read := func(name, desc string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: "EXPERIMENTAL: " + desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &no}}
	}
	mcp.AddTool(s, read("get_decision_trail", "只读决策轨迹：返回某主题的候选、确认、取代与待解决记录及来源证据。确认只来自人工 review；confidence 不代表真实性；valid_from 未知时不推断；known_at 按系统记录时间过滤历史；来源失效或已遗忘的内容不返回。"), func(ctx context.Context, _ *mcp.CallToolRequest, in DecisionTrailInput) (*mcp.CallToolResult, app.DecisionTrail, error) {
		if trail == nil {
			return nil, app.DecisionTrail{}, fmt.Errorf("decision trail is not configured")
		}
		q := app.DecisionQuery{TopicID: strings.TrimSpace(in.TopicID), IncludeHistory: true}
		if in.IncludeHistory != nil {
			q.IncludeHistory = *in.IncludeHistory
		}
		if raw := strings.TrimSpace(in.KnownAt); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return nil, app.DecisionTrail{}, fmt.Errorf("known_at must be an RFC3339 timestamp: %w", err)
			}
			q.KnownAt = &parsed
		}
		q.Limit = in.Limit
		q.MaxBytes = in.MaxBytes
		result, err := trail.Build(ctx, in.Scope, q)
		if err != nil {
			if errors.Is(err, app.ErrDecisionNotFound) {
				return nil, app.DecisionTrail{}, fmt.Errorf("decision topic not found")
			}
			return nil, app.DecisionTrail{}, err
		}
		return nil, result, nil
	})
	mcp.AddTool(s, read("list_highlights", "List user attention markers for one recording, with current source revision and needs_relink state. Markers do not confirm facts."), func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		RecordingID string `json:"recording_id"`
	}) (*mcp.CallToolResult, app.HighlightList, error) {
		out, e := svc.ListHighlights(ctx, in.RecordingID)
		return nil, out, e
	})
	mcp.AddTool(s, read("build_context_brief", "Build a deterministic evidence-backed brief within explicit person, topic, conversation or project sources. Current evidence is not verified fact; no data is written or sent to a model."), func(ctx context.Context, _ *mcp.CallToolRequest, in contextbrief.Request) (*mcp.CallToolResult, contextbrief.Result, error) {
		out, e := svc.BuildContextBrief(ctx, in)
		return nil, out, e
	})
	mcp.AddTool(s, read("query_context", "Find annotated discussion notes and optionally stored transcript turns. query is literal Unicode lowercase substring matching. Filters are ANDed. A speaker filter requires recording_id. Turns are excluded unless include_turns=true. Ambient sound is excluded by default; include_ambient=true opts in and marks such hits with ambient."), func(ctx context.Context, _ *mcp.CallToolRequest, in memory.Query) (*mcp.CallToolResult, memory.Page, error) {
		p, e := svc.Query(ctx, in)
		return nil, p, e
	})
	mcp.AddTool(s, read("get_conversation_context", "Read one conversation summary, topics and annotated notes; include_turns explicitly includes transcript text. Offset pagination applies to the combined context page. Ambient sound is excluded by default; include_ambient=true opts in and marks such items with ambient."), func(ctx context.Context, _ *mcp.CallToolRequest, in ConversationInput) (*mcp.CallToolResult, ConversationResult, error) {
		cc, e := svc.ConversationContext(ctx, app.ConversationContextInput{ConversationID: in.ConversationID, IncludeTurns: in.IncludeTurns, IncludeAmbient: in.IncludeAmbient, Limit: in.Limit, Offset: in.Offset})
		if e != nil {
			return nil, ConversationResult{}, e
		}
		return nil, ConversationResult{Experimental: true, ConversationID: cc.ConversationID, Title: cc.Title, Topics: cc.Topics, Context: cc.Context, Processing: cc.Processing}, nil
	})
	mcp.AddTool(s, read("get_context_item", "Read one annotated note, a complete stored transcript turn, or the conversation summary by stable ID. Note results include their source turns. When audio analysis is configured, an optional audio_analysis projection is attached."), func(ctx context.Context, _ *mcp.CallToolRequest, in ItemInput) (*mcp.CallToolResult, app.ItemDetail, error) {
		r, e := svc.ItemWithAudio(ctx, in.ID, in.IncludeStale)
		return nil, r, e
	})
	mcp.AddTool(s, read("list_topics", "List the topics available in the local memory database, optionally scoped to one conversation."), func(ctx context.Context, _ *mcp.CallToolRequest, in TopicsInput) (*mcp.CallToolResult, memory.TopicList, error) {
		r, e := svc.Topics(ctx, in.ConversationID)
		return nil, r, e
	})
	write := func(name, desc string) *mcp.Tool {
		return &mcp.Tool{Name: name, Description: "EXPERIMENTAL: " + desc, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, IdempotentHint: true, OpenWorldHint: &no}}
	}
	if !readOnly {
		mcp.AddTool(s, write("ingest_transcript", "Store one provider-neutral final ASR segment snapshot. Replaying identical input is safe; no audio is fetched or transcribed."), func(ctx context.Context, req *mcp.CallToolRequest, _ IngestInput) (*mcp.CallToolResult, memory.IngestReport, error) {
			// Decode the original wire JSON: schema DTO any fields would round large
			// provider integers through float64 and change immutable source evidence.
			var normalized asrinput.Result
			if e := json.Unmarshal(req.Params.Arguments, &normalized); e != nil {
				return nil, memory.IngestReport{}, e
			}
			r, e := store.IngestTranscript(ctx, normalized)
			return nil, r, e
		})
	}
	mcp.AddTool(s, read("get_processing_status", "Report received transcript coverage, topic-linked and unclassified turns. Pending means analysis has not been completed."), func(ctx context.Context, _ *mcp.CallToolRequest, in StatusInput) (*mcp.CallToolResult, memory.ProcessingStatus, error) {
		r, e := svc.ProcessingStatus(ctx, in.ConversationID)
		return nil, r, e
	})
	if !readOnly {
		mcp.AddTool(s, write("apply_annotations", "Apply a new interpretation revision to a conversation. Supply expected_version for optimistic concurrency; evidence accepts exact full turn IDs or original transcript turn IDs."), func(ctx context.Context, _ *mcp.CallToolRequest, in ApplyAnnotationsInput) (*mcp.CallToolResult, map[string]any, error) {
			a := memory.Annotations{ConversationID: in.ConversationID, AnnotationVersion: in.AnnotationVersion, AnnotationBasis: in.AnnotationBasis, Summary: in.Summary, Title: in.Title, RecordingID: in.RecordingID, Topics: in.Topics, Notes: in.Notes, TurnTopics: in.TurnTopics}
			e := svc.ApplyAnnotations(ctx, in.ConversationID, in.ExpectedVersion, a)
			return nil, map[string]any{"conversation_id": in.ConversationID, "annotation_version": in.AnnotationVersion, "applied": e == nil}, e
		})
	}
	mcp.AddTool(s, read("get_annotation_history", "List current and archived annotation revisions for a conversation."), func(ctx context.Context, _ *mcp.CallToolRequest, in HistoryInput) (*mcp.CallToolResult, HistoryResult, error) {
		r, e := svc.AnnotationHistory(ctx, in.ConversationID)
		return nil, HistoryResult{Experimental: true, ConversationID: in.ConversationID, Revisions: r}, e
	})
	mcp.AddTool(s, read("list_conversations", "列出本地记忆库中的会话：可按主题、分析状态与录音开始时间过滤，并按录音开始时间倒序游标分页返回摘要。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ListConversationsInput) (*mcp.CallToolResult, memory.ConversationPage, error) {
		after, e := parseRFC3339("started_after", in.StartedAfter)
		if e != nil {
			return nil, memory.ConversationPage{}, e
		}
		before, e := parseRFC3339("started_before", in.StartedBefore)
		if e != nil {
			return nil, memory.ConversationPage{}, e
		}
		r, e := svc.ListConversations(ctx, memory.ConversationFilter{Limit: in.Limit, Cursor: in.Cursor, TopicID: in.TopicID, Status: in.Status, StartedAfter: after, StartedBefore: before})
		return nil, r, e
	})
	mcp.AddTool(s, read("get_evidence_context", "读取某个转录轮次及其同一录音内相邻轮次的上下文，用于核对原始证据；超出 max_bytes 预算时会截断并置 Truncated。"), func(ctx context.Context, _ *mcp.CallToolRequest, in GetEvidenceContextInput) (*mcp.CallToolResult, memory.EvidenceContext, error) {
		r, e := svc.EvidenceContext(ctx, in.TurnID, in.Radius, in.MaxBytes, true)
		return nil, r, e
	})
	mcp.AddTool(s, read("search_memory", "在原始转录与派生笔记中执行大小写不敏感的子串检索；scope 可选 raw（仅转录）、derived（仅笔记）或 both（全部），并可按主题与录音开始时间过滤。环境音（广播、设备指令、媒体播放）默认不混入结果；include_ambient=true 时显式纳入并以 ambient 标记。"), func(ctx context.Context, _ *mcp.CallToolRequest, in SearchMemoryInput) (*mcp.CallToolResult, memory.SearchPage, error) {
		after, e := parseRFC3339("started_after", in.StartedAfter)
		if e != nil {
			return nil, memory.SearchPage{}, e
		}
		before, e := parseRFC3339("started_before", in.StartedBefore)
		if e != nil {
			return nil, memory.SearchPage{}, e
		}
		r, e := svc.Search(ctx, memory.MemorySearch{Text: in.Text, Scope: in.Scope, Limit: in.Limit, Cursor: in.Cursor, TopicID: in.TopicID, StartedAfter: after, StartedBefore: before, IncludeStale: in.IncludeStale, IncludeAmbient: in.IncludeAmbient})
		return nil, r, e
	})
	mcp.AddTool(s, read("build_context", "实验性：为任务组装带预算与来源的上下文包（items / evidence / coverage / gaps / trace / ranking）。默认排除已失效的派生记忆；mode 可选 hybrid（默认，含语义召回）或 lexical；retrieval_version 默认 v1，显式 v2 启用中文召回、预算前重排及充分性状态。fusion 省略或 raw 保持原分数融合；实验性 rrf 仅支持 v2、非空 query、无 now 且无 topic_ids，只融合 lexical/semantic 直接排名；导航与确认关联保持原排序层次。未配置模型或语义索引时在 degraded/gaps 中报告。"), func(ctx context.Context, _ *mcp.CallToolRequest, in contextbuild.Request) (*mcp.CallToolResult, contextbuild.Package, error) {
		pkg, e := svc.BuildContext(ctx, in)
		return nil, pkg, e
	})
	mcp.AddTool(s, read("get_current_context", "实验性：读取当前上下文投影（person / topic / commitment / preference / event 对象），带证据、来源、状态（current/proposed/superseded/unresolved）与冲突。由笔记派生的 commitment/preference 一律为 proposed 且 status_reason=unconfirmed：没有任何自动确认，消费方不得把 proposed 对象当作已确认事实。全部由当前（非 stale、非 ambient）证据在读取时推导，可重复构建。提供 query 时先做一次小规模检索，把命中会话/主题作为硬性范围（该检索在显式 conversation_id/topic_id 之内执行，只会收窄不会放宽）；检索的 query 自身零召回（字面与语义分支都没命中）时，会在 unresolved 里追加一条 reason=no_retrieval_hits（kind 与 subject 为空，query 写在 detail 里），同时仍按请求的过滤条件返回投影。"), func(ctx context.Context, _ *mcp.CallToolRequest, in CurrentContextInput) (*mcp.CallToolResult, projection.Result, error) {
		after, e := parseRFC3339("started_after", in.StartedAfter)
		if e != nil {
			return nil, projection.Result{}, e
		}
		before, e := parseRFC3339("started_before", in.StartedBefore)
		if e != nil {
			return nil, projection.Result{}, e
		}
		req := projection.Request{
			StartedAfter:  after,
			StartedBefore: before,
			Audit:         in.Audit,
			Limit:         in.Limit,
		}
		if in.PersonID != "" {
			req.PersonIDs = []string{in.PersonID}
		}
		if in.TopicID != "" {
			req.TopicIDs = []string{in.TopicID}
		}
		if in.ConversationID != "" {
			req.ConversationIDs = []string{in.ConversationID}
		}
		known := map[string]bool{}
		for _, k := range []projection.Kind{projection.KindPerson, projection.KindTopic, projection.KindCommitment, projection.KindPreference, projection.KindEvent} {
			known[string(k)] = true
		}
		for _, k := range in.Kinds {
			if !known[strings.TrimSpace(k)] {
				return nil, projection.Result{}, fmt.Errorf("kinds must be person, topic, commitment, preference or event")
			}
			req.Kinds = append(req.Kinds, projection.Kind(strings.TrimSpace(k)))
		}
		// With a query, one small hybrid retrieval narrows the projection to
		// the conversations/topics the query actually reaches. The retrieval
		// runs INSIDE the caller's explicit scope, so the resulting coverage can
		// only narrow a pinned conversation/topic, never widen or replace it.
		// An unavailable semantic backend only makes this path lexical; the
		// projection itself still runs.
		if strings.TrimSpace(in.Query) != "" {
			buildReq := contextbuild.Request{
				Purpose:  "current_context",
				Query:    in.Query,
				MaxItems: 12,
				MaxBytes: 16000,
			}
			if in.ConversationID != "" {
				buildReq.ConversationID = in.ConversationID
			}
			if in.TopicID != "" {
				buildReq.TopicIDs = []string{in.TopicID}
			}
			pkg, e := svc.BuildContext(ctx, buildReq)
			if e != nil {
				return nil, projection.Result{}, e
			}
			// The no-hits signal must come from the query-driven branches
			// (lexical + semantic), not from the item list or the coverage: a
			// pinned conversation adds its own items and always lands in
			// coverage, so both would hide "your query recalled nothing".
			queryHits := len(pkg.Trace.Lexical.HitIDs) + len(pkg.Trace.Semantic.HitIDs)
			if queryHits == 0 {
				result, e := projection.Build(ctx, store, store.DB(), req)
				if e != nil {
					return nil, projection.Result{}, e
				}
				result.Unresolved = append(result.Unresolved, projection.Unresolved{
					Reason: "no_retrieval_hits",
					Detail: fmt.Sprintf("neither the lexical nor the semantic branch recalled anything for query %q; the projection runs under the requested filters and reports why", in.Query),
				})
				return nil, result, nil
			}
			req.ConversationIDs = pkg.Coverage.Conversations
			req.TopicIDs = pkg.Coverage.TopicIDs
		}
		result, e := projection.Build(ctx, store, store.DB(), req)
		return nil, result, e
	})
	mcp.AddTool(s, read("list_memory_links", "列出话题之间的记忆关联（proposed 建议 / confirmed 已确认 / rejected 已拒绝），可按状态与话题过滤；返回端点标题、理由、证据轮次与置信度，用于人工复核和避免重复提议。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ListMemoryLinksInput) (*mcp.CallToolResult, MemoryLinkList, error) {
		switch in.Status {
		case "", pipeline.LinkStatusProposed, pipeline.LinkStatusConfirmed, pipeline.LinkStatusRejected:
		default:
			return nil, MemoryLinkList{}, fmt.Errorf("status must be proposed, confirmed, rejected or empty")
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		links, e := pipeline.ListLinks(ctx, store.DB(), pipeline.LinkFilter{Status: in.Status, TopicID: in.TopicID, Limit: limit})
		if e != nil {
			return nil, MemoryLinkList{}, e
		}
		views := make([]MemoryLinkView, 0, len(links))
		for _, l := range links {
			views = append(views, memoryLinkView(l))
		}
		return nil, MemoryLinkList{Links: views}, nil
	})
	if !readOnly {
		mcp.AddTool(s, write("review_memory_link", "复核一条记忆关联建议。confirm 把 proposed 变为 confirmed；reject 把 proposed 或 confirmed 变为 rejected；reopen 把 confirmed 或 rejected 退回 proposed 以便重新考虑；重复提交同一动作是幂等的，复核只改状态、不删除记录，也不合并话题。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ReviewMemoryLinkInput) (*mcp.CallToolResult, MemoryLinkView, error) {
			if strings.TrimSpace(in.LinkID) == "" {
				return nil, MemoryLinkView{}, fmt.Errorf("link_id is required")
			}
			l, e := pipeline.ReviewLink(ctx, store.DB(), in.LinkID, in.Action)
			if e != nil {
				return nil, MemoryLinkView{}, e
			}
			return nil, memoryLinkView(l), nil
		})
	}
	mcp.AddTool(s, read("get_speaker_projection", "解析某次转录修订中一个录音已确认的说话人标签到 person id 的映射。只有 confirmed 绑定参与解析，proposed/rejected/revoked 一律不解析，因此身份不会跨修订泄漏。"), func(ctx context.Context, _ *mcp.CallToolRequest, in GetSpeakerProjectionInput) (*mcp.CallToolResult, SpeakerProjectionResult, error) {
		recordingID := strings.TrimSpace(in.RecordingID)
		revision := strings.TrimSpace(in.TranscriptRevision)
		if recordingID == "" {
			return nil, SpeakerProjectionResult{}, fmt.Errorf("recording_id is required")
		}
		if revision == "" {
			return nil, SpeakerProjectionResult{}, fmt.Errorf("transcript_revision is required")
		}
		proj, e := store.SpeakerProjection(ctx, recordingID, revision)
		if e != nil {
			return nil, SpeakerProjectionResult{}, e
		}
		if proj == nil {
			proj = map[string]string{}
		}
		return nil, SpeakerProjectionResult{Experimental: true, RecordingID: recordingID, TranscriptRevision: revision, Projection: proj}, nil
	})
	mcp.AddTool(s, read("list_speaker_bindings", "列出某个录音的全部说话人绑定（所有版本与状态，含 proposed/rejected/revoked 历史），按 speaker_scoped_id 再按 version 升序，可用 speaker_scoped_id 收窄到单个标签。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ListSpeakerBindingsInput) (*mcp.CallToolResult, SpeakerBindingList, error) {
		recordingID := strings.TrimSpace(in.RecordingID)
		if recordingID == "" {
			return nil, SpeakerBindingList{}, fmt.Errorf("recording_id is required")
		}
		bindings, e := store.ListSpeakerBindings(ctx, recordingID, strings.TrimSpace(in.SpeakerScopedID))
		if e != nil {
			return nil, SpeakerBindingList{}, e
		}
		if bindings == nil {
			bindings = []memory.SpeakerBinding{}
		}
		return nil, SpeakerBindingList{Experimental: true, Bindings: bindings}, nil
	})
	if !readOnly {
		mcp.AddTool(s, write("propose_speaker_binding", "为某个录音的某个 diarization 说话人标签提出身份假设，并记录支撑该假设的证据轮次。绑定按转录修订隔离：身份绝不跨修订沿用；重放会就地刷新仍为 proposed 的草稿，同一修订已 confirmed 时重放幂等。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ProposeSpeakerBindingInput) (*mcp.CallToolResult, memory.SpeakerBinding, error) {
			recordingID := strings.TrimSpace(in.RecordingID)
			speakerScopedID := strings.TrimSpace(in.SpeakerScopedID)
			revision := strings.TrimSpace(in.TranscriptRevision)
			if recordingID == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("recording_id is required")
			}
			if speakerScopedID == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("speaker_scoped_id is required")
			}
			if revision == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("transcript_revision is required")
			}
			b, e := store.ProposeSpeakerBinding(ctx, recordingID, speakerScopedID, revision, in.EvidenceTurnIDs, in.Model)
			return nil, b, e
		})
		mcp.AddTool(s, write("review_speaker_binding", "复核一条说话人绑定。confirm 需要 person_id，接受 proposed 绑定；reject 拒绝 proposed 或 confirmed 绑定；revoke 撤回已 confirmed 绑定。动作大小写不敏感，对同一目标状态幂等，且只改状态、不删除历史。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ReviewSpeakerBindingInput) (*mcp.CallToolResult, memory.SpeakerBinding, error) {
			bindingID := strings.TrimSpace(in.BindingID)
			action := strings.ToLower(strings.TrimSpace(in.Action))
			reviewer := strings.TrimSpace(in.Reviewer)
			if bindingID == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("binding_id is required")
			}
			if action == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("action is required")
			}
			if reviewer == "" {
				return nil, memory.SpeakerBinding{}, fmt.Errorf("reviewer is required")
			}
			switch action {
			case "confirm":
				personID := strings.TrimSpace(in.PersonID)
				if personID == "" {
					return nil, memory.SpeakerBinding{}, fmt.Errorf("person_id is required for confirm")
				}
				b, e := store.ConfirmSpeakerBinding(ctx, bindingID, personID, reviewer)
				return nil, b, e
			case "reject":
				b, e := store.RejectSpeakerBinding(ctx, bindingID, reviewer, in.Note)
				return nil, b, e
			case "revoke":
				b, e := store.RevokeSpeakerBinding(ctx, bindingID, reviewer, in.Note)
				return nil, b, e
			default:
				return nil, memory.SpeakerBinding{}, fmt.Errorf("action must be confirm, reject or revoke")
			}
		})
	}
	viewMap := func(view consolidate.View) (map[string]any, error) {
		raw, err := json.Marshal(view)
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	mcp.AddTool(s, read("list_consolidations", "实验性只读：列出或读取跨会话归纳注册。不带 registration_id 返回注册元数据；带 registration_id 时直接返回该 View，并现场重建快照复核来源。摘要永远是 proposed，消费方不得当作已确认事实。"), func(ctx context.Context, _ *mcp.CallToolRequest, in ListConsolidationsInput) (*mcp.CallToolResult, map[string]any, error) {
		if svc.Consolidations == nil {
			return nil, nil, fmt.Errorf("consolidations unavailable")
		}
		if id := strings.TrimSpace(in.RegistrationID); id != "" {
			view, err := svc.Consolidations.Current(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			out, err := viewMap(view)
			return nil, out, err
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 20
		}
		views, err := svc.Consolidations.List(ctx, limit)
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"consolidations": views}, nil
	})
	return s
}
func main() {
	log.SetOutput(os.Stderr)
	db := flag.String("db", "data/context-memory.db", "experimental SQLite memory database")
	profileCLI := profile.RegisterCLI(flag.CommandLine)
	readOnly := flag.Bool("read-only", false, "register only the read tools; ingest_transcript, apply_annotations, review_memory_link, propose_speaker_binding and review_speaker_binding are not exposed (consolidation tools are read-only and always registered)")
	audioAnalysisConfig := flag.String("audio-analysis-config", "", "path to an audio-analysis-config-v1 JSON (empty disables audio analysis)")
	decisionURL := flag.String("decision-url", "", "optional Decision engine endpoint used to rerank build_context items (empty disables reranking)")
	sufficiencyURL := flag.String("sufficiency-url", "", "optional Decision endpoint for v2 evidence sufficiency (empty disables assessment)")
	sufficiencyModel := flag.String("sufficiency-model", "", "model identity for v2/v3 evidence assessment")
	admissionPolicyPath := flag.String("admission-policy", "", "path to an evidence-admission-policy-v1 JSON; enables the experimental retrieval v3 gate")
	decisionModel := flag.String("decision-model", "jev-style-2b-v2", "model name sent to the Decision engine for build_context reranking")
	useSemanticIndex := flag.Bool("semantic-index", false, "opt in to the experimental profile-owned HNSW sidecar; exact search remains default")
	semanticProvider := flag.String("semantic-provider", "hash", "semantic recall backend: off, hash (offline deterministic embedder) or openai")
	semanticDims := flag.Int("semantic-dims", semantic.DefaultHashDims, "embedding dimensions (hash provider; openai provider validates the endpoint against it)")
	semanticEndpoint := flag.String("semantic-endpoint", "", "OpenAI-compatible embeddings endpoint (required when --semantic-provider=openai)")
	semanticModel := flag.String("semantic-model", "", "embedding model name (required when --semantic-provider=openai)")
	semanticKeyEnv := flag.String("semantic-key-env", "", "environment variable holding the embeddings API key (openai only)")
	semanticInputType := flag.Bool("semantic-input-type", false, "send the non-standard input_type field (needed by the bundled Qwen embedding server)")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatalf("unexpected arguments: %v", flag.Args())
	}
	var audioCfg *audioanalysis.Config
	if raw := strings.TrimSpace(*audioAnalysisConfig); raw != "" {
		loaded, err := audioanalysis.LoadConfig(raw)
		if err != nil {
			log.Fatal(err)
		}
		audioCfg = loaded
	}
	var admissionPolicy *contextbuild.AdmissionPolicy
	if raw := strings.TrimSpace(*admissionPolicyPath); raw != "" {
		policy, err := contextbuild.LoadAdmissionPolicy(raw)
		if err != nil {
			log.Fatal(err)
		}
		if err := policy.Validate(false); err != nil {
			log.Fatal(err)
		}
		if strings.TrimSpace(*sufficiencyURL) == "" || *sufficiencyModel != policy.AssessorModel {
			log.Fatal("--admission-policy requires --sufficiency-url and --sufficiency-model matching the policy assessor_model")
		}
		admissionPolicy = policy
	}
	resolvedDB, _, profileErr := profileCLI.Resolve(*db, "")
	if profileErr != nil {
		log.Fatal(profileErr)
	}
	if resolvedDB != "" {
		*db = resolvedDB
	}
	if *db != ":memory:" {
		if e := os.MkdirAll(filepath.Dir(*db), 0700); e != nil {
			log.Fatal(e)
		}
	}
	store, e := memory.Open(*db)
	if e != nil {
		log.Fatal(e)
	}
	defer store.Close()
	// The event-archive prototype shares this database file: its immutable
	// events table is disjoint from the memory schema, so one MCP server
	// carries both tool families. (With --db :memory: each connection is its
	// own database, so the event family sees an empty archive.)
	// Profile mode stores events in the profile's own plane, never inside the
	// memory database. Legacy databases keep the shared-file prototype.
	scope, eventsPath := "local", *db
	if profileCLI.Selected() {
		scope, eventsPath, e = profileCLI.WorldlinePlane(*db, "")
		if e != nil {
			log.Fatal(e)
		}
	}
	events, e := plane.Open(eventsPath)
	if e != nil {
		log.Fatal(e)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	var rerank contextbuild.Reranker
	if strings.TrimSpace(*decisionURL) != "" {
		rerank = &contextbuild.DecisionReranker{Engine: &decision.SystemOneClient{Endpoint: strings.TrimSpace(*decisionURL), Model: *decisionModel}}
	}
	// The provider selection is shared with context-web and context-eval, so a
	// flag spelling resolves to the same backend everywhere. "off" and any
	// unknown value yield a nil retriever: build_context and
	// get_current_context then degrade to lexical retrieval and record why.
	indexPath := ""
	if *useSemanticIndex {
		dir, err := profileCLI.IndexDirectory(*db)
		if err != nil {
			log.Fatal(err)
		}
		indexPath = filepath.Join(dir, "semantic.vec")
	}
	retriever, e := semantic.RetrieverFromConfig(semantic.Config{
		IndexPath:      indexPath,
		Provider:       *semanticProvider,
		Dims:           *semanticDims,
		Endpoint:       *semanticEndpoint,
		Model:          *semanticModel,
		KeyEnv:         *semanticKeyEnv,
		InputTypeField: *semanticInputType,
	}, store.DB())
	if e != nil {
		log.Fatal(e)
	}
	svc := app.New(store, retriever, rerank, "")
	svc.AdmissionPolicy = admissionPolicy
	// Cross-session consolidation is optional: the read tool reports
	// "consolidations unavailable" instead of an empty list when unset, and no
	// MCP write surface exists (workers own generation and maintenance).
	svc.Consolidations = consolidate.New(store, store.DB())
	if audioCfg != nil {
		svc.AudioConfig = audioCfg
		svc.AudioRuns = audioanalysis.NewStore(store.DB())
	}
	if admissionPolicy != nil {
		svc.CandidateAssessor = contextbuild.DecisionCandidateAssessor{Engine: &decision.SystemOneClient{Endpoint: strings.TrimSpace(*sufficiencyURL), Model: *sufficiencyModel}}
	}
	if strings.TrimSpace(*sufficiencyURL) != "" {
		svc.Assessor = &contextbuild.DecisionEvidenceAssessor{Engine: &decision.SystemOneClient{Endpoint: strings.TrimSpace(*sufficiencyURL), Model: *sufficiencyModel}}
	}
	timeSvc := &app.TimeService{Store: store, Events: events}
	worldlineSvc := &app.WorldlineService{Time: timeSvc}
	decisionSvc := &app.DecisionTrailService{Worldline: worldlineSvc, Time: timeSvc}
	trail := &scopedDecisionTrail{inner: decisionSvc, scope: scope}
	srv := newServer(store, svc, trail, *readOnly)
	mcpserver.Register(srv, events, nil, *readOnly)
	if e = srv.Run(ctx, &mcp.StdioTransport{}); e != nil && ctx.Err() == nil {
		log.Fatal(e)
	}
}
