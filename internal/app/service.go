package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"recordingmcp/internal/asrinput"
	"recordingmcp/internal/audioanalysis"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/contextbrief"
	"recordingmcp/internal/contextbuild"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/plane"
	"recordingmcp/internal/projection"
	"recordingmcp/internal/semantic"
)

// Service is the shared business facade. The MCP server and the local web
// server both call these methods; no transport owns retrieval or write rules.
type Service struct {
	// BriefPolisher is nil unless explicitly configured at startup.
	BriefPolisher contextbrief.Polisher
	Store         *memory.Store
	Semantic      semantic.SemanticRetriever
	Reranker      contextbuild.Reranker
	Assessor      contextbuild.EvidenceAssessor
	// CandidateAssessor gates explicit retrieval v3. Nil keeps v3 unavailable
	// and never falls back to v1/v2 silently.
	CandidateAssessor contextbuild.CandidateAssessor
	// AdmissionPolicy pins the v3 provider, assessor and threshold.
	AdmissionPolicy *contextbuild.AdmissionPolicy
	// AudioRuns is the vector-free projection source for audio-analysis runs.
	// Nil disables the projection.
	AudioRuns *audioanalysis.Store
	// AudioConfig decides whether a capability is configured and verified.
	AudioConfig *audioanalysis.Config
	// ASRProvider names the configured transcription provider ("off" or empty
	// when uploads cannot be transcribed). It is reported by Capabilities.
	ASRProvider string
	// ASRInitError is non-empty when local ASR failed to initialize at startup.
	// The rest of the product keeps working; Capabilities reports the reason.
	ASRInitError string
	// DailySearch switches the web search defaults: retrieval_version
	// defaults to v2 and an unconstrained v2 query defaults to rrf fusion.
	// It is set only at startup from --daily-search, never per request, and
	// requires a real semantic provider.
	DailySearch bool

	// AudioDir is the cloud-sync audio directory. Every served clip must live
	// beneath it; an empty value disables audio serving instead of allowing
	// paths relative to the process working directory.
	AudioDir string
	// Managed retention roots are provided by the profile resolver, never by
	// request parameters. Empty means no managed copy of that type exists.
	ManagedIndexDir  string
	ManagedBackupDir string
	ForgetPlane      *plane.Service

	// Consolidations serves optional cross-session consolidation
	// registrations. Nil disables the HTTP surface explicitly instead of
	// hiding registrations; the HTTP layer never calls a model itself.
	Consolidations *consolidate.Service

	audioRoot string
}

// New builds the facade. audioDir may be relative; it is resolved once so a
// later working-directory change cannot move the allowed audio root.
func New(store *memory.Store, sem semantic.SemanticRetriever, rerank contextbuild.Reranker, audioDir string) *Service {
	s := &Service{Store: store, Semantic: sem, Reranker: rerank, AudioDir: audioDir}
	if strings.TrimSpace(audioDir) != "" {
		if abs, err := filepath.Abs(audioDir); err == nil {
			s.audioRoot = abs
		} else {
			s.audioRoot = audioDir
		}
	}
	return s
}

// Query reads one combined note/turn page.
func (s *Service) Query(ctx context.Context, q memory.Query) (memory.Page, error) {
	return s.Store.Query(ctx, q)
}

// ConversationContextInput is the shared conversation read request.
type ConversationContextInput struct {
	ConversationID string
	IncludeTurns   bool
	IncludeAmbient bool
	Limit          int
	Offset         int
}

// ConversationContext is the shared conversation read result. The MCP layer
// adds its own Experimental marker; the fields here are transport-neutral.
type ConversationContext struct {
	ConversationID string
	Title          string
	Topics         memory.TopicList
	Context        memory.Page
	Processing     memory.ProcessingStatus
}

// ConversationContext reads one conversation summary, its topics, one context
// page and its processing status, in the order the MCP tool documents.
func (s *Service) ConversationContext(ctx context.Context, in ConversationContextInput) (ConversationContext, error) {
	if in.ConversationID == "" {
		return ConversationContext{}, validationError("conversation_id is required")
	}
	title, err := s.Store.Conversation(ctx, in.ConversationID)
	if err != nil {
		return ConversationContext{}, err
	}
	topics, err := s.Store.Topics(ctx, in.ConversationID)
	if err != nil {
		return ConversationContext{}, err
	}
	page, err := s.Store.Query(ctx, memory.Query{ConversationID: in.ConversationID, IncludeTurns: in.IncludeTurns, IncludeAmbient: in.IncludeAmbient, Limit: in.Limit, Offset: in.Offset})
	if err != nil {
		return ConversationContext{}, err
	}
	status, err := s.Store.GetProcessingStatus(ctx, in.ConversationID)
	if err != nil {
		return ConversationContext{}, err
	}
	return ConversationContext{ConversationID: in.ConversationID, Title: title, Topics: topics, Context: page, Processing: status}, nil
}

// ListConversations reads one cursor page of conversation summaries.
func (s *Service) ListConversations(ctx context.Context, f memory.ConversationFilter) (memory.ConversationPage, error) {
	return s.Store.ListConversations(ctx, f)
}

// GetItem reads one note, turn or conversation by stable id.
func (s *Service) GetItem(ctx context.Context, id string, includeStale bool) (memory.ItemDetail, error) {
	if strings.TrimSpace(id) == "" {
		return memory.ItemDetail{}, validationError("id is required")
	}
	return s.Store.GetItem(ctx, id, includeStale)
}

// Topics lists topics, optionally scoped to one conversation.
func (s *Service) Topics(ctx context.Context, conversationID string) (memory.TopicList, error) {
	return s.Store.Topics(ctx, conversationID)
}

// ProcessingStatus reports coverage and indexing status for one conversation.
func (s *Service) ProcessingStatus(ctx context.Context, conversationID string) (memory.ProcessingStatus, error) {
	if strings.TrimSpace(conversationID) == "" {
		return memory.ProcessingStatus{}, validationError("conversation_id is required")
	}
	return s.Store.GetProcessingStatus(ctx, conversationID)
}

// AnnotationHistory lists current and archived annotation revisions.
func (s *Service) AnnotationHistory(ctx context.Context, conversationID string) ([]memory.AnnotationSnapshot, error) {
	if strings.TrimSpace(conversationID) == "" {
		return nil, validationError("conversation_id is required")
	}
	return s.Store.GetAnnotationHistory(ctx, conversationID)
}

// Search runs literal substring search over current notes and turns.
func (s *Service) Search(ctx context.Context, q memory.MemorySearch) (memory.SearchPage, error) {
	if strings.TrimSpace(q.Text) == "" {
		return memory.SearchPage{}, validationError("text is required")
	}
	return s.Store.SearchMemory(ctx, q)
}

// EvidenceContext reads the neighborhood of one turn. audit=true is the
// explicit history path (including superseded revisions); audit=false is the
// current-state path and returns not_found for a stale target.
func (s *Service) EvidenceContext(ctx context.Context, turnID string, radius, maxBytes int, audit bool) (memory.EvidenceContext, error) {
	if strings.TrimSpace(turnID) == "" {
		return memory.EvidenceContext{}, validationError("turn_id is required")
	}
	if audit {
		return s.Store.GetEvidenceContext(ctx, turnID, radius, maxBytes)
	}
	return s.Store.GetCurrentEvidenceContext(ctx, turnID, radius, maxBytes)
}

// BuildContext assembles a hybrid context package with the service's fixed
// dependency set.
func (s *Service) BuildContext(ctx context.Context, req contextbuild.Request) (contextbuild.Package, error) {
	return contextbuild.Build(ctx, contextbuild.Deps{
		Store:             s.Store,
		DB:                s.Store.DB(),
		Reranker:          s.Reranker,
		Assessor:          s.Assessor,
		Semantic:          s.Semantic,
		CandidateAssessor: s.CandidateAssessor,
		AdmissionPolicy:   s.AdmissionPolicy,
	}, req)
}

// ApplyAnnotations applies one full annotation revision. It is a passthrough:
// the MCP tool's semantics, including expected_version and typed errors, stay
// exactly the store's.
func (s *Service) ApplyAnnotations(ctx context.Context, conversationID, expectedVersion string, a memory.Annotations) error {
	return s.Store.ApplyAnnotations(ctx, conversationID, expectedVersion, a)
}

// Health checks the authoritative store without exposing its SQL handle.
func (s *Service) Health(ctx context.Context) error {
	return s.Store.Health(ctx)
}

func (s *Service) ConversationTitles(ctx context.Context, ids []string) (map[string]string, error) {
	return s.Store.ConversationTitles(ctx, ids)
}

func (s *Service) ProfileRetirement(ctx context.Context) (string, bool, error) {
	return s.Store.ProfileRetirement(ctx)
}

func (s *Service) ForgetStatus(ctx context.Context, id string) (memory.ForgetStatus, error) {
	return s.Store.ForgetStatus(ctx, id)
}

func (s *Service) IngestTranscript(ctx context.Context, result asrinput.Result) (memory.IngestReport, error) {
	return s.Store.IngestTranscript(ctx, result)
}

func (s *Service) ListMemoryLinks(ctx context.Context, filter memorylink.LinkFilter) ([]memorylink.MemoryLink, error) {
	return memorylink.ListLinks(ctx, s.Store.DB(), filter)
}

func (s *Service) ReviewMemoryLink(ctx context.Context, id, action string) (memorylink.MemoryLink, error) {
	return memorylink.ReviewLink(ctx, s.Store.DB(), id, action)
}

// CurrentContext narrows an explicit projection scope with the query's actual
// recall before deriving current objects. Empty recall keeps the scope intact.
func (s *Service) CurrentContext(ctx context.Context, query string, req projection.Request) (projection.Result, error) {
	if strings.TrimSpace(query) == "" {
		return projection.Build(ctx, s.Store, s.Store.DB(), req)
	}
	buildReq := contextbuild.Request{Purpose: "current_context", Query: query, MaxItems: 12, MaxBytes: 16000, TopicIDs: req.TopicIDs}
	scopes := req.ConversationIDs
	if len(scopes) == 0 {
		scopes = []string{""}
	}
	var conversations, topics []string
	hasHits := false
	for _, scope := range scopes {
		buildReq.ConversationID = scope
		pkg, err := s.BuildContext(ctx, buildReq)
		if err != nil {
			return projection.Result{}, err
		}
		if len(pkg.Trace.Lexical.HitIDs)+len(pkg.Trace.Semantic.HitIDs) == 0 {
			continue
		}
		hasHits = true
		conversations = append(conversations, pkg.Coverage.Conversations...)
		topics = append(topics, pkg.Coverage.TopicIDs...)
	}
	if !hasHits {
		result, err := projection.Build(ctx, s.Store, s.Store.DB(), req)
		if err != nil {
			return projection.Result{}, err
		}
		result.Unresolved = append(result.Unresolved, projection.Unresolved{
			Reason: "no_retrieval_hits",
			Detail: fmt.Sprintf("neither the lexical nor the semantic branch recalled anything for query %q; the projection runs under the requested filters and reports why", query),
		})
		return result, nil
	}
	req.ConversationIDs = conversations
	req.TopicIDs = topics
	return projection.Build(ctx, s.Store, s.Store.DB(), req)
}
