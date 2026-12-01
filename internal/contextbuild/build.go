// Package contextbuild assembles deterministic, task-scoped context packages
// from the memory store. Every build runs the same branches in the same order
// so that the same database snapshot and request always produce the same
// package: lexical recall, bounded topic/conversation navigation, expansion
// through confirmed topic links, optional raw-evidence windows, source-evidence
// deduplication, a byte/item budget and a set of coverage gaps.
//
// The builder never emits chain-of-thought. The optional Reranker only
// reorders the deterministically assembled items; it can never add or remove
// them, and a missing or failing reranker leaves the deterministic result in
// place while flagging the package as degraded.
package contextbuild

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"recordingmcp/internal/decision"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/semantic"
)

const (
	defaultMaxBytes = 16000
	minMaxBytes     = 1
	maxMaxBytes     = 262144

	defaultMaxItems = 12
	minMaxItems     = 1
	maxMaxItems     = 64

	// lexicalLimitFactor scales the lexical recall limit with MaxItems. The
	// floor keeps short requests from under-fetching candidates.
	lexicalLimitFactor = 3
	lexicalLimitFloor  = 36

	maxRequestTopics    = 4
	maxNavTopics        = 2
	maxNavConversations = 2
	maxLinkTopics       = 6
	maxLinksPerTopic    = 8
	maxEvidenceItems    = 3
	evidenceRadius      = 1
	defaultRerankPool   = 64
	maxRerankPool       = 128
	maxRerankInputBytes = 64 * 1024

	degradeNoReranker = "decision rerank not configured; deterministic assembly"
)

// RetrievalSource values reported per returned item. They name the branch that
// produced a candidate; an item reached by several branches carries several.
const (
	SourceLexical  = "lexical"
	SourceSemantic = "semantic"
	SourceLink     = "confirmed_link"
	SourceNav      = "navigation"
)

// branchWeights are the fixed, documented fusion weights. Changing them is a
// retrieval-semantics change and must be recorded in docs/hybrid-retrieval.md.
var branchWeights = map[string]float64{
	SourceLexical:  1.0,
	SourceSemantic: 0.8,
	SourceLink:     0.45,
	SourceNav:      0.30,
}

// branchOrder fixes the summation order of the fused score so floating-point
// addition stays associative and the result is deterministic.
var branchOrder = []string{SourceLexical, SourceSemantic, SourceLink, SourceNav}

// recencyWeight bounds the optional recency bonus; it is only applied when the
// request carries a Now value, so runs without a clock stay deterministic.
const recencyWeight = 0.10

const recencyHalfLifeDays = 30.0

// build modes accepted by Request.Mode. ModeHybrid is the zero value: hybrid
// runs every branch, ModeLexical disables the semantic branch only.
const (
	ModeHybrid  = ""
	ModeLexical = "lexical"
)

// Request describes one context build. At least one of Purpose-adjacent
// selectors (Query, ConversationID, TopicIDs) must be non-empty.
type Request struct {
	Purpose            string     `json:"purpose,omitempty"`
	Query              string     `json:"query,omitempty"`
	ConversationID     string     `json:"conversation_id,omitempty"`
	TopicIDs           []string   `json:"topic_ids,omitempty"`
	StartedAfter       *time.Time `json:"started_after,omitempty"`
	StartedBefore      *time.Time `json:"started_before,omitempty"`
	MaxBytes           int        `json:"max_bytes,omitempty"`
	MaxItems           int        `json:"max_items,omitempty"`
	IncludeRawEvidence bool       `json:"include_raw_evidence,omitempty"`
	// Mode selects the assembly branches: "" or "hybrid" run every branch,
	// "lexical" disables the semantic branch only (navigation and confirmed
	// links stay on). Anything else is an error.
	Mode string `json:"mode,omitempty"`
	// Now enables the optional recency bonus. When nil the bonus is skipped so
	// runs without a clock stay byte-identical.
	Now                  *time.Time `json:"now,omitempty"`
	RetrievalVersion     string     `json:"retrieval_version,omitempty"`
	Fusion               string     `json:"fusion,omitempty"`
	RerankCandidateLimit int        `json:"rerank_candidate_limit,omitempty"`
}

// EvidenceRef is one raw transcript turn exposed as supporting evidence.
// UsedByItemIDs names every selected item that cited the turn.
type EvidenceRef struct {
	TurnID          string   `json:"turn_id"`
	Text            string   `json:"text"`
	SpeakerScopedID *string  `json:"speaker_scoped_id"`
	GlobalStartMS   *int64   `json:"global_start_ms"`
	GlobalEndMS     *int64   `json:"global_end_ms"`
	UsedByItemIDs   []string `json:"used_by_item_ids"`
	// Optional provenance metadata hydrated from the current store. It is
	// additive so existing consumers keep working; an unknown value stays
	// empty/null instead of a fabricated default.
	RecordingID        string  `json:"recording_id,omitempty"`
	ConversationID     string  `json:"conversation_id,omitempty"`
	TranscriptRevision string  `json:"transcript_revision,omitempty"`
	SourceStatus       string  `json:"source_status,omitempty"`
	SpeakerConfirmed   bool    `json:"speaker_confirmed,omitempty"`
	SpeakerPersonID    *string `json:"speaker_person_id,omitempty"`
	RecordingStartedAt string  `json:"recording_started_at,omitempty"`
}

// Gap is one deterministic coverage caveat.
type Gap struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// Package is the assembled context.
type Package struct {
	Items         []memory.Item `json:"items"`
	Evidence      []EvidenceRef `json:"evidence"`
	Coverage      Coverage      `json:"coverage"`
	Gaps          []Gap         `json:"gaps"`
	Truncated     bool          `json:"truncated"`
	Degraded      bool          `json:"degraded"`
	DegradeReason string        `json:"degrade_reason"`
	Trace         Trace         `json:"trace"`
	// Ranking reports, per returned item, why it was retrieved: which branches
	// produced it, the per-branch raw scores and the fused retrieval score.
	Ranking     []ItemRanking       `json:"ranking"`
	Sufficiency *EvidenceAssessment `json:"sufficiency,omitempty"`
}

// EvidenceAssessment reports whether the evidence cited by budgeted output items
// can answer the query. EvidenceRefs contains only validated source turn IDs.
type EvidenceAssessment struct {
	Status       string   `json:"status"`
	EvidenceRefs []string `json:"evidence_refs"`
}

// EvidenceAssessor independently assesses the final, budgeted evidence.
type EvidenceAssessor interface {
	Assess(ctx context.Context, query string, evidence []EvidenceRef) (EvidenceAssessment, error)
}

// TimeRange echoes the requested bounds and reports whether the returned
// package covers conversations whose recording start time is unknown.
type TimeRange struct {
	StartedAfter        *time.Time `json:"started_after"`
	StartedBefore       *time.Time `json:"started_before"`
	UnknownTimeIncluded bool       `json:"unknown_time_included"`
}

// Branches records which assembly branches produced content.
type Branches struct {
	Lexical  bool `json:"lexical"`
	Links    bool `json:"links"`
	Evidence bool `json:"evidence"`
	Semantic bool `json:"semantic"`
}

// Scanned counts the distinct candidates examined before the budget.
type Scanned struct {
	Notes int `json:"notes"`
	Turns int `json:"turns"`
}

// Coverage reports what the package covers.
type Coverage struct {
	Conversations []string  `json:"conversations"`
	TopicIDs      []string  `json:"topic_ids"`
	TimeRange     TimeRange `json:"time_range"`
	Branches      Branches  `json:"branches"`
	Scanned       Scanned   `json:"scanned"`
}

// LexicalTrace records the lexical recall.
type LexicalTrace struct {
	Query  string   `json:"query"`
	HitIDs []string `json:"hit_ids"`
}

// LinkExpansion records one confirmed link traversed during assembly.
type LinkExpansion struct {
	LinkID   string `json:"link_id"`
	Relation string `json:"relation"`
	FromID   string `json:"from_id"`
	ToID     string `json:"to_id"`
}

// BudgetTrace records the realized budget usage. The skipped lists name what
// the budget omitted, in first-traversal order, so a consumer can tell a
// budgeted omission from a hard filter. They stay empty (and absent from JSON)
// when nothing was skipped.
type BudgetTrace struct {
	BytesUsed    int `json:"bytes_used"`
	ItemsUsed    int `json:"items_used"`
	EvidenceUsed int `json:"evidence_used"`
	// SkippedItemIDs lists items the byte budget omitted whole.
	SkippedItemIDs []string `json:"skipped_item_ids,omitempty"`
	// SkippedEvidenceTurnIDs lists cited turns omitted by the byte budget, by
	// a hard scope/current filter, or because the centre turn was unavailable.
	SkippedEvidenceTurnIDs []string `json:"skipped_evidence_turn_ids,omitempty"`
}

// Trace is the assembly audit trail. It contains no model reasoning.
type Trace struct {
	Lexical        LexicalTrace    `json:"lexical"`
	Semantic       SemanticTrace   `json:"semantic"`
	LinksExpanded  []LinkExpansion `json:"links_expanded"`
	StaleFiltered  []string        `json:"stale_filtered"`
	DecisionRerank bool            `json:"decision_rerank"`
	Fusion         string          `json:"fusion,omitempty"`
	Budget         BudgetTrace     `json:"budget"`
	// Admission is present only for v3 requests that reached the gate.
	Admission *AdmissionTrace `json:"admission,omitempty"`
}

// AdmissionTrace records the v3 candidate gate: how many candidates were
// considered, which the bounded pool dropped, which were rejected with what
// reason, and the assessor's per-candidate verdict.
type AdmissionTrace struct {
	Schema    string  `json:"schema,omitempty"`
	Threshold float64 `json:"threshold,omitempty"`
	// LatencyMS is the time spent hydrating candidate evidence and calling the
	// assessor for this package.
	LatencyMS      float64                  `json:"latency_ms,omitempty"`
	AssessorModel  string                   `json:"assessor_model,omitempty"`
	Candidates     int                      `json:"candidates"`
	Admitted       int                      `json:"admitted"`
	PoolLimitedIDs []string                 `json:"pool_limited_ids,omitempty"`
	Rejected       []AdmissionRejection     `json:"rejected,omitempty"`
	Decisions      []AdmissionDecisionTrace `json:"decisions,omitempty"`
}

// AdmissionRejection names one candidate the gate refused and why.
type AdmissionRejection struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
}

// AdmissionDecisionTrace mirrors one assessor verdict for audit.
type AdmissionDecisionTrace struct {
	ItemID      string  `json:"item_id"`
	Relation    string  `json:"relation"`
	Probability float64 `json:"probability"`
}

// SemanticTrace records the semantic recall branch. Indexed counts the hits the
// backend returned; HitIDs lists the ones that entered the package;
// RejectedStale/RejectedScope count the ones the hard guards refused.
type SemanticTrace struct {
	Query         string   `json:"query,omitempty"`
	Backend       string   `json:"backend,omitempty"`
	Indexed       int      `json:"indexed"`
	HitIDs        []string `json:"hit_ids"`
	RejectedStale int      `json:"rejected_stale"`
	RejectedScope int      `json:"rejected_scope"`
}

// ItemRanking is the per-item retrieval provenance. It is emitted alongside the
// items so a consumer can see why it was retrieved without changing the item schema.
type ItemRanking struct {
	ItemID   string             `json:"item_id"`
	Kind     string             `json:"kind"`
	Sources  []string           `json:"retrieval_sources"`
	Score    float64            `json:"retrieval_score"`
	Branches map[string]float64 `json:"retrieval_branches,omitempty"`
	Ranks    map[string]int     `json:"retrieval_ranks,omitempty"`
	LinkIDs  []string           `json:"retrieval_link_ids,omitempty"`
}

// Reranker optionally reorders the deterministically assembled items. It must
// return a permutation of the items it was given.
type Reranker interface {
	Rerank(ctx context.Context, query string, items []memory.Item) ([]memory.Item, error)
}

// DecisionReranker adapts the decision engine into a Reranker. It asks one
// score question per item and orders items by the returned score descending,
// breaking ties with the original deterministic order. It never fabricates or
// drops items.
type DecisionReranker struct {
	Engine decision.Engine
}

// DecisionRerankerV2 enforces bounded-input and strict result validation for
// explicit v2 builds. Build upgrades a DecisionReranker dependency on v2.
type DecisionRerankerV2 struct{ Engine decision.Engine }

// DecisionEvidenceAssessor adapts the decision engine to evidence sufficiency.
type DecisionEvidenceAssessor struct{ Engine decision.Engine }

// Assess classifies only the final evidence supplied by Build.
func (a DecisionEvidenceAssessor) Assess(ctx context.Context, query string, evidence []EvidenceRef) (EvidenceAssessment, error) {
	if a.Engine == nil {
		return EvidenceAssessment{}, errors.New("contextbuild: decision engine is required")
	}
	var b strings.Builder
	b.WriteString("query: ")
	b.WriteString(query)
	b.WriteString("\nfinal evidence:\n")
	refs := make([]string, 0, len(evidence))
	for _, ev := range evidence {
		line := fmt.Sprintf("%s: %s\n", ev.TurnID, ev.Text)
		if b.Len()+len(line) > maxRerankInputBytes {
			return EvidenceAssessment{}, errors.New("contextbuild: evidence assessment input exceeds 64 KiB")
		}
		b.WriteString(line)
		refs = append(refs, ev.TurnID)
	}
	if b.Len() > maxRerankInputBytes {
		return EvidenceAssessment{}, errors.New("contextbuild: evidence assessment input exceeds 64 KiB")
	}
	q := decision.Question{ID: "sufficiency", Type: decision.TypeChoice, Instructions: "Determine whether the final evidence supports a complete answer to the query, including relevant qualifiers, negation, and time constraints. Use insufficient when relevant evidence does not establish all requested details; use unknown only when the evidence cannot be judged.", Criteria: map[string]string{"sufficient": "Evidence supports all requested answer details and qualifiers", "insufficient": "Evidence is relevant but does not support a complete answer", "unknown": "Evidence cannot be judged"}}
	request, err := json.Marshal(struct {
		State     string              `json:"state"`
		Questions []decision.Question `json:"questions"`
	}{State: b.String(), Questions: []decision.Question{q}})
	if err != nil || len(request) > maxRerankInputBytes {
		return EvidenceAssessment{}, errors.New("contextbuild: evidence assessment request exceeds 64 KiB")
	}
	result, err := a.Engine.Evaluate(ctx, b.String(), []decision.Question{q})
	if err != nil {
		return EvidenceAssessment{}, err
	}
	answer, ok := result.Answers[q.ID]
	if !ok || answer.Type != decision.TypeChoice {
		return EvidenceAssessment{}, errors.New("contextbuild: decision engine returned invalid sufficiency answer")
	}
	if answer.Choice != "sufficient" && answer.Choice != "insufficient" && answer.Choice != "unknown" {
		return EvidenceAssessment{}, fmt.Errorf("contextbuild: invalid sufficiency status %q", answer.Choice)
	}
	if math.IsNaN(answer.Confidence) || math.IsInf(answer.Confidence, 0) || answer.Confidence < 0 || answer.Confidence > 1 || len(answer.Distribution) != 3 {
		return EvidenceAssessment{}, errors.New("contextbuild: decision engine returned malformed sufficiency distribution")
	}
	total := 0.0
	for _, status := range []string{"sufficient", "insufficient", "unknown"} {
		p, exists := answer.Distribution[status]
		if !exists || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
			return EvidenceAssessment{}, errors.New("contextbuild: decision engine returned malformed sufficiency distribution")
		}
		total += p
	}
	if math.Abs(total-1) > 1e-6 {
		return EvidenceAssessment{}, errors.New("contextbuild: decision engine returned malformed sufficiency distribution")
	}
	if answer.Choice != "sufficient" {
		refs = []string{}
	}
	return EvidenceAssessment{Status: answer.Choice, EvidenceRefs: refs}, nil
}

// rerankRubric is the ordered score rubric used for every rerank question.
var rerankRubric = []string{"irrelevant", "weak", "relevant", "critical"}

// Rerank implements Reranker.
func (d DecisionReranker) Rerank(ctx context.Context, query string, items []memory.Item) ([]memory.Item, error) {
	return rerankWithDecisionEngine(ctx, d.Engine, query, items, false)
}

func (d DecisionRerankerV2) Rerank(ctx context.Context, query string, items []memory.Item) ([]memory.Item, error) {
	return rerankWithDecisionEngine(ctx, d.Engine, query, items, true)
}

func rerankWithDecisionEngine(ctx context.Context, engine decision.Engine, query string, items []memory.Item, strict bool) ([]memory.Item, error) {
	if engine == nil {
		return nil, errors.New("contextbuild: decision engine is required")
	}
	if len(items) == 0 {
		return items, nil
	}
	if strict && rerankInputBytes(query, items) > maxRerankInputBytes {
		return nil, errors.New("contextbuild: rerank input exceeds 64 KiB")
	}
	questions := make([]decision.Question, len(items))
	for i := range items {
		instructions := fmt.Sprintf("Rate how relevant item_%d is to the query %q against the rubric.", i, query)
		if strict {
			instructions = fmt.Sprintf("Rate how relevant item_%d is to the query in the state against the rubric.", i)
		}
		questions[i] = decision.Question{
			ID:           fmt.Sprintf("item_%d", i),
			Type:         decision.TypeScore,
			Instructions: instructions,
			Rubric:       append([]string(nil), rerankRubric...),
		}
	}
	result, err := engine.Evaluate(ctx, rerankState(query, items), questions)
	if err != nil {
		return nil, err
	}
	if strict && len(result.Answers) != len(questions) {
		return nil, errors.New("contextbuild: decision engine returned unexpected answer count")
	}
	type scoredItem struct {
		item  memory.Item
		score float64
		index int
	}
	scored := make([]scoredItem, len(items))
	for i, item := range items {
		answer, ok := result.Answers[questions[i].ID]
		if !ok {
			return nil, fmt.Errorf("contextbuild: decision engine returned no answer for %s", questions[i].ID)
		}
		if strict && !validRerankAnswer(answer) {
			return nil, fmt.Errorf("contextbuild: decision engine returned invalid score for %s", questions[i].ID)
		}
		scored[i] = scoredItem{item: item, score: answer.Score, index: i}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].index < scored[j].index
	})
	out := make([]memory.Item, len(items))
	for i, s := range scored {
		out[i] = s.item
	}
	return out, nil
}

// rerankState renders the items into the single state string the decision
// engine sees. It is deterministic and contains only item content, never
// instructions to reason step by step.
func rerankState(query string, items []memory.Item) string {
	var b strings.Builder
	b.WriteString("query: ")
	b.WriteString(query)
	b.WriteString("\n")
	for i, item := range items {
		fmt.Fprintf(&b, "item_%d kind=%s id=%s\n", i, item.Kind, item.ID)
		if item.Summary != "" {
			fmt.Fprintf(&b, "summary: %s\n", item.Summary)
		}
		if item.Content != "" {
			fmt.Fprintf(&b, "content: %s\n", item.Content)
		}
	}
	return b.String()
}

func rerankInputBytes(query string, items []memory.Item) int {
	questions := make([]decision.Question, len(items))
	for i := range items {
		questions[i] = decision.Question{ID: fmt.Sprintf("item_%d", i), Type: decision.TypeScore, Instructions: fmt.Sprintf("Rate how relevant item_%d is to the query in the state against the rubric.", i), Rubric: append([]string(nil), rerankRubric...)}
	}
	data, err := json.Marshal(struct {
		State     string              `json:"state"`
		Questions []decision.Question `json:"questions"`
	}{State: rerankState(query, items), Questions: questions})
	if err != nil {
		return maxRerankInputBytes + 1
	}
	return len(data)
}

func validRerankAnswer(answer decision.Answer) bool {
	if answer.Type != decision.TypeScore || math.IsNaN(answer.Score) || math.IsInf(answer.Score, 0) || answer.Score < 0 || answer.Score > float64(len(rerankRubric)-1) || math.IsNaN(answer.Confidence) || math.IsInf(answer.Confidence, 0) || answer.Confidence < 0 || answer.Confidence > 1 || len(answer.Distribution) != len(rerankRubric) {
		return false
	}
	total := 0.0
	for _, label := range rerankRubric {
		p, ok := answer.Distribution[label]
		if !ok || math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
			return false
		}
		total += p
	}
	return math.Abs(total-1) <= 1e-6
}

// candidate is one recalled item plus the retrieval branches that produced it.
type candidate struct {
	item           memory.Item
	score          float64
	evidence       []string
	queryMatchTier uint8
	// sources maps branch -> raw branch score (max per branch).
	sources map[string]float64
	// ranks maps direct lexical/semantic branches to their original backend rank.
	ranks map[string]int
	// linkIDs lists the confirmed links whose expansion contributed this item.
	linkIDs []string
}

// fusedScore sums weight*raw over the branches that touched the candidate, in
// the fixed branchOrder so floating-point addition is deterministic.
func fusedScore(sources map[string]float64) float64 {
	var score float64
	for _, branch := range branchOrder {
		if raw, ok := sources[branch]; ok {
			score += branchWeights[branch] * raw
		}
	}
	return score
}

// rrfScore uses only direct lexical and semantic ranks. Navigation and
// confirmed-link expansion remain outside the direct recall fusion.
func rrfScore(c *candidate) float64 {
	var score float64
	if rank := c.ranks[SourceLexical]; rank > 0 {
		score += 1.0 / float64(60+rank)
	}
	if rank := c.ranks[SourceSemantic]; rank > 0 {
		score += 0.8 / float64(60+rank)
	}
	if score == 0 {
		return fusedScore(c.sources)
	}
	return score
}

// Deps are the build dependencies. Semantic may be nil, in which case hybrid
// mode degrades to lexical retrieval and the package records why.
type Deps struct {
	Store    *memory.Store
	DB       *sql.DB
	Reranker Reranker
	Semantic semantic.SemanticRetriever
	Assessor EvidenceAssessor
	// CandidateAssessor gates v3 admission. It is optional: when it is nil
	// and v3 is requested the package reports admission_unavailable instead of
	// silently falling back to v1/v2.
	CandidateAssessor CandidateAssessor
	// AdmissionPolicy pins the v3 provider/model, assessor and threshold.
	AdmissionPolicy *AdmissionPolicy
	// AllowCalibrationPolicy lets the offline runner exercise a calibration
	// policy. Served requests never set it, so they reject calibration
	// policies.
	AllowCalibrationPolicy bool
}

// Build assembles a deterministic context package.
func Build(ctx context.Context, deps Deps, req Request) (Package, error) {
	store, db := deps.Store, deps.DB
	rerank := deps.Reranker
	if err := ctx.Err(); err != nil {
		return Package{}, err
	}
	if store == nil {
		return Package{}, errors.New("build_context: store is required")
	}
	if db == nil {
		return Package{}, errors.New("build_context: db is required")
	}
	switch req.Mode {
	case ModeHybrid, ModeLexical, "hybrid":
	default:
		return Package{}, fmt.Errorf("build_context: mode must be hybrid or lexical")
	}
	if req.Mode == "hybrid" {
		req.Mode = ModeHybrid
	}
	if req.Fusion != "" && req.Fusion != "raw" && req.Fusion != "rrf" {
		return Package{}, errors.New("build_context: fusion must be raw or rrf")
	}
	if req.RetrievalVersion == "" {
		req.RetrievalVersion = "v1"
	}
	if req.RetrievalVersion != "v1" && req.RetrievalVersion != "v2" && req.RetrievalVersion != "v3" {
		return Package{}, errors.New("build_context: retrieval_version must be v1, v2 or v3")
	}
	fusion := req.Fusion
	if fusion == "" {
		fusion = "raw"
	}
	if fusion == "rrf" && req.RetrievalVersion != "v2" {
		return Package{}, errors.New("build_context: rrf requires retrieval_version v2")
	}
	if req.RetrievalVersion == "v2" || req.RetrievalVersion == "v3" {
		switch typed := rerank.(type) {
		case DecisionReranker:
			rerank = DecisionRerankerV2{Engine: typed.Engine}
		case *DecisionReranker:
			if typed != nil {
				rerank = DecisionRerankerV2{Engine: typed.Engine}
			} else {
				rerank = nil
			}
		}
	}

	query := strings.TrimSpace(req.Query)
	convID := strings.TrimSpace(req.ConversationID)
	topics := normalizeIDs(req.TopicIDs)
	if fusion == "rrf" {
		if query == "" || req.Now != nil {
			return Package{}, errors.New("build_context: rrf requires a non-empty query and no recency bonus")
		}
		if len(req.TopicIDs) > 0 {
			return Package{}, errors.New("build_context: rrf does not support topic-scoped queries")
		}
	}
	if query == "" && convID == "" && len(topics) == 0 {
		return Package{}, errors.New("build_context: at least one of query, conversation_id, topic_ids is required")
	}
	maxBytes := clampInt(req.MaxBytes, defaultMaxBytes, minMaxBytes, maxMaxBytes)
	maxItems := clampInt(req.MaxItems, defaultMaxItems, minMaxItems, maxMaxItems)
	recallLimit := maxOf(lexicalLimitFactor*maxItems, lexicalLimitFloor)
	if req.RetrievalVersion == "v2" {
		poolLimit := req.RerankCandidateLimit
		if poolLimit <= 0 {
			poolLimit = defaultRerankPool
		}
		if poolLimit > maxRerankPool {
			poolLimit = maxRerankPool
		}
		if poolLimit > recallLimit {
			recallLimit = poolLimit
		}
	}

	pkg := Package{
		Items:    []memory.Item{},
		Evidence: []EvidenceRef{},
		Gaps:     []Gap{},
		Ranking:  []ItemRanking{},
		Trace: Trace{
			LinksExpanded: []LinkExpansion{},
			StaleFiltered: []string{},
		},
	}
	if fusion == "rrf" {
		pkg.Trace.Fusion = "rrf"
	}
	pkg.Trace.Lexical.Query = query
	pkg.Trace.Lexical.HitIDs = []string{}
	pkg.Trace.Semantic.HitIDs = []string{}

	degradeReasons := []string{}

	candidates := newCandidateSet()
	scope := newRequestScope(store, convID, topics, req.StartedAfter, req.StartedBefore)

	// addItem applies the hard scope and staleness guards before one item can
	// enter the candidate set. Every branch funnels through it, so no branch
	// can leak out-of-scope or superseded content into the package.
	addItem := func(item memory.Item, branch string, raw float64, rank int, evidence []string, linkIDs []string) (accepted bool, reason string, err error) {
		if item.Stale {
			return false, "stale", nil
		}
		ok, err := scope.allows(ctx, db, item)
		if err != nil {
			return false, "scope", err
		}
		if !ok {
			return false, "scope", nil
		}
		filteredEvidence := make([]string, 0, len(evidence))
		for _, id := range evidence {
			allowed, err := scope.allowsEvidence(ctx, db, id)
			if err != nil {
				return false, "scope", err
			}
			if allowed {
				filteredEvidence = append(filteredEvidence, id)
			}
		}
		if isNoteKind(item.Kind) {
			if len(evidence) > 0 && len(filteredEvidence) == 0 {
				return false, "scope", nil
			}
			item.EvidenceTurnIDs = append([]string(nil), filteredEvidence...)
		}
		if fusion != "rrf" {
			rank = 0
		}
		candidates.add(item, branch, raw, rank, filteredEvidence, linkIDs)
		return true, "accepted", nil
	}

	// addQueryPage folds one store.Query page into the candidate set. The
	// query view does not populate note evidence, so it is hydrated from
	// note_evidence first: items discovered through navigation or confirmed
	// links must stay citable and take part in the source-evidence dedupe.
	addQueryPage := func(page memory.Page, branch string, linkIDs []string) error {
		evMap, err := hydrateEvidence(ctx, db, page.Items, false)
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			ev := evMap[item.ID]
			if len(ev) == 0 {
				ev = evidenceOf(item)
			}
			if len(item.EvidenceTurnIDs) == 0 && isNoteKind(item.Kind) {
				item.EvidenceTurnIDs = ev
			}
			if _, _, err := addItem(item, branch, 1.0, 0, ev, linkIDs); err != nil {
				return err
			}
		}
		return nil
	}

	// addHits folds one lexical recall page into the candidate set.
	addHits := func(page memory.SearchPage) error {
		for i, hit := range page.Hits {
			item, evidence, err := itemFromHit(ctx, store, hit)
			if err != nil {
				return err
			}
			added, _, err := addItem(item, SourceLexical, hit.Score, i+1, evidence, nil)
			if err != nil {
				return err
			}
			if added {
				pkg.Trace.Lexical.HitIDs = append(pkg.Trace.Lexical.HitIDs, hit.ID)
			}
		}
		return nil
	}
	if query != "" && !scope.topicScoped() {
		limit := recallLimit
		search := memory.MemorySearch{
			Text:           query,
			ConversationID: convID,
			Scope:          "both",
			Limit:          limit,
			StartedAfter:   req.StartedAfter,
			StartedBefore:  req.StartedBefore,
		}
		var page memory.SearchPage
		var err error
		if req.RetrievalVersion == "v2" {
			page, err = store.SearchMemoryV2(ctx, search)
		} else {
			page, err = store.SearchMemory(ctx, search)
		}
		if err != nil {
			return Package{}, err
		}
		if err := addHits(page); err != nil {
			return Package{}, err
		}
	}
	for _, tid := range firstN(topics, maxRequestTopics) {
		if query != "" {
			search := memory.MemorySearch{
				Text:           query,
				ConversationID: convID,
				Scope:          "both",
				TopicID:        tid,
				Limit:          recallLimit,
				StartedAfter:   req.StartedAfter,
				StartedBefore:  req.StartedBefore,
			}
			var page memory.SearchPage
			var err error
			if req.RetrievalVersion == "v2" {
				page, err = store.SearchMemoryV2(ctx, search)
			} else {
				page, err = store.SearchMemory(ctx, search)
			}
			if err != nil {
				return Package{}, err
			}
			if err := addHits(page); err != nil {
				return Package{}, err
			}
		} else {
			page, err := store.Query(ctx, memory.Query{TopicID: tid, IncludeTurns: true, Limit: maxItems})
			if err != nil {
				return Package{}, err
			}
			if err := addQueryPage(page, SourceNav, nil); err != nil {
				return Package{}, err
			}
		}
	}
	if convID != "" {
		page, err := store.Query(ctx, memory.Query{ConversationID: convID, IncludeTurns: true, Limit: maxItems})
		if err != nil {
			return Package{}, err
		}
		if err := addQueryPage(page, SourceNav, nil); err != nil {
			return Package{}, err
		}
	}

	// Step 1b: semantic recall. The branch is optional and degrades instead of
	// failing: no backend, an empty index or an empty query yields lexical
	// retrieval only, and the package records why. The backend's own SQL
	// already excludes stale and ambient rows; resolving the hit through
	// GetItem keeps the same hard guards behind every other branch.
	if req.Mode != ModeLexical {
		ready := false
		readinessFailed := false
		if deps.Semantic != nil {
			var readyErr error
			ready, readyErr = deps.Semantic.Ready(ctx)
			if readyErr != nil {
				// A cancelled request wins over any backend diagnosis: the
				// caller asked for the work to stop.
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Package{}, ctxErr
				}
				// A broken store is not an empty index and not a provider
				// outage. Keep the lexical result set, but report the failure
				// instead of silently pretending the index was empty.
				readinessFailed = true
				ready = false
				pkg.Degraded = true
				degradeReasons = append(degradeReasons, "semantic readiness_db_error")
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "semantic_unavailable", Detail: "semantic readiness_db_error: " + safeErrorDetail(readyErr)})
			}
		}
		switch {
		case deps.Semantic == nil:
			pkg.Degraded = true
			degradeReasons = append(degradeReasons, "semantic backend not configured")
			pkg.Gaps = append(pkg.Gaps, Gap{Kind: "semantic_unavailable", Detail: "no semantic backend configured; lexical retrieval only"})
		case !ready:
			if !readinessFailed {
				pkg.Degraded = true
				degradeReasons = append(degradeReasons, "semantic index empty")
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "semantic_index_empty", Detail: "semantic index has no rows for the configured provider/model"})
			}
			pkg.Trace.Semantic.Backend = deps.Semantic.Describe()
		default:
			pkg.Trace.Semantic.Backend = deps.Semantic.Describe()
			if query != "" {
				limit := recallLimit
				hits, err := deps.Semantic.Search(ctx, query, semantic.SearchOptions{ConversationID: convID, Limit: limit})
				if err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return Package{}, ctxErr
					}
					var unavailable *semantic.ProviderUnavailableError
					if !errors.As(err, &unavailable) {
						return Package{}, err
					}
					// Degradable provider outage: keep the lexical, navigation
					// and confirmed-link results already collected.
					pkg.Degraded = true
					degradeReasons = append(degradeReasons, "semantic search unavailable: "+unavailable.Reason)
					pkg.Gaps = append(pkg.Gaps, Gap{Kind: "semantic_unavailable", Detail: "semantic search unavailable: " + unavailable.Reason})
					hits = nil
				}
				pkg.Trace.Semantic.Query = query
				pkg.Trace.Semantic.Indexed = len(hits)
				for i, hit := range hits {
					detail, err := store.GetItem(ctx, hit.ArtifactID, true)
					if errors.Is(err, memory.ErrNotFound) {
						continue // orphan index row
					}
					if err != nil {
						return Package{}, err
					}
					item := detail.Item
					evidence := evidenceOf(item)
					if len(evidence) == 0 {
						ids := make([]string, 0, len(detail.Evidence))
						for _, ev := range detail.Evidence {
							if ev.ID != "" {
								ids = append(ids, ev.ID)
							}
						}
						evidence = ids
					}
					if len(item.EvidenceTurnIDs) == 0 && isNoteKind(item.Kind) {
						item.EvidenceTurnIDs = evidence
					}
					if item.Stale {
						pkg.Trace.Semantic.RejectedStale++
						continue
					}
					if ambient, err := store.ItemAmbient(ctx, item); err != nil {
						return Package{}, err
					} else if ambient {
						continue
					}
					accepted, reason, err := addItem(item, SourceSemantic, hit.Score, i+1, evidence, nil)
					if err != nil {
						return Package{}, err
					}
					if accepted {
						pkg.Trace.Semantic.HitIDs = append(pkg.Trace.Semantic.HitIDs, item.ID)
						continue
					}
					switch reason {
					case "stale":
						pkg.Trace.Semantic.RejectedStale++
					case "scope":
						pkg.Trace.Semantic.RejectedScope++
					}
				}
			}
		}
	}

	// Step 2: navigation. Expand a bounded number of unseen topics and
	// conversations discovered in the recalled items.
	requestTopics := map[string]bool{}
	for _, tid := range topics {
		requestTopics[tid] = true
	}
	navTopics := []string{}
	for _, tid := range candidates.topicIDs() {
		if requestTopics[tid] || !scope.topicAllowed(tid) {
			continue
		}
		navTopics = append(navTopics, tid)
	}
	for _, tid := range firstN(navTopics, maxNavTopics) {
		page, err := store.Query(ctx, memory.Query{TopicID: tid, Limit: maxItems})
		if err != nil {
			return Package{}, err
		}
		if err := addQueryPage(page, SourceNav, nil); err != nil {
			return Package{}, err
		}
	}
	navConversations := []string{}
	for _, cid := range candidates.conversationIDs() {
		if cid == convID || !scope.conversationAllowed(cid) {
			continue
		}
		navConversations = append(navConversations, cid)
	}
	for _, cid := range firstN(navConversations, maxNavConversations) {
		page, err := store.Query(ctx, memory.Query{ConversationID: cid, Limit: maxItems})
		if err != nil {
			return Package{}, err
		}
		if err := addQueryPage(page, SourceNav, nil); err != nil {
			return Package{}, err
		}
	}

	// Step 3: confirmed-link expansion across at most six distinct topics.
	linkTopics := firstN(candidates.topicIDs(), maxLinkTopics)
	seenLinks := map[string]bool{}
	for _, tid := range linkTopics {
		links, err := memorylink.ListLinks(ctx, db, memorylink.LinkFilter{
			Status:  memorylink.LinkStatusConfirmed,
			TopicID: tid,
			Limit:   maxLinksPerTopic,
		})
		if err != nil {
			return Package{}, err
		}
		for _, link := range links {
			if seenLinks[link.ID] {
				continue
			}
			// A confirmed link is a review verdict, not current truth: when any
			// of its evidence turns has been superseded the link is audit-only
			// and must not navigate current retrieval.
			if link.Stale {
				continue
			}
			other := otherTopic(link, tid)
			if other == "" {
				continue
			}
			// A link can never pull the package out of the requested scope:
			// a target topic outside an explicit topic scope is not traversed,
			// and the target query is narrowed to the requested conversation.
			if !scope.topicAllowed(other) {
				continue
			}
			seenLinks[link.ID] = true
			pkg.Trace.LinksExpanded = append(pkg.Trace.LinksExpanded, LinkExpansion{
				LinkID:   link.ID,
				Relation: link.Relation,
				FromID:   link.FromID,
				ToID:     link.ToID,
			})
			q := memory.Query{TopicID: other, Limit: maxItems}
			if convID != "" {
				q.ConversationID = convID
			}
			page, err := store.Query(ctx, q)
			if err != nil {
				return Package{}, err
			}
			if err := addQueryPage(page, SourceLink, []string{link.ID}); err != nil {
				return Package{}, err
			}
		}
	}

	if fusion == "rrf" {
		candidates.applyRRF()
	}

	// Recency bonus. Only applied when the caller hands in a clock, so the
	// same request without a Now value stays byte-identical.
	if req.Now != nil {
		for _, cand := range candidates.order {
			started, err := scope.conversationStartedAt(ctx, db, cand.item.ConversationID)
			if err != nil {
				return Package{}, err
			}
			if started == nil {
				continue
			}
			ageDays := req.Now.Sub(*started).Hours() / 24
			if ageDays < 0 {
				ageDays = 0
			}
			cand.score += recencyWeight * math.Exp(-ageDays/recencyHalfLifeDays)
		}
	}

	pkg.Coverage.Scanned = candidates.scanned()

	// Step 5 (before budgeting): rank the candidates. Source-evidence dedupe is
	// applied only when an item is actually accepted (step 6), never here: a
	// candidate the budget skips must not reserve its sources, or an oversized
	// note would silently hide a smaller turn citing the same turn.
	rankingQuery := query
	if req.RetrievalVersion == "v3" {
		rankingQuery = ""
	}
	ordered := candidates.sorted(rankingQuery)
	poolLimitedIDs := []string{}
	if (req.RetrievalVersion == "v2" || req.RetrievalVersion == "v3") && len(ordered) > 0 {
		limit := req.RerankCandidateLimit
		if limit <= 0 {
			limit = defaultRerankPool
		}
		if limit > maxRerankPool {
			limit = maxRerankPool
		}
		// The bounded pool prefers original order but spends its slots on
		// distinct source-ref sets first: candidates sharing the same
		// non-empty, sorted, deduplicated ref set only fill the remaining
		// positions. In-pool candidates keep their original order; the
		// post-budget source dedupe still drops leftover duplicates, and an
		// oversized representative can fall back to an in-pool duplicate of
		// its ref set.
		pool := make([]candidate, 0, minInt(limit, len(ordered)))
		seenRefSets := map[string]bool{}
		chosen := make([]bool, len(ordered))
		duplicates := []int{}
		for i, cand := range ordered {
			refs := candidateEvidenceIDs(cand)
			if len(refs) > 0 && seenRefSets[refSetKey(refs)] {
				duplicates = append(duplicates, i)
				continue
			}
			if len(pool) >= limit {
				continue
			}
			if len(refs) > 0 {
				seenRefSets[refSetKey(refs)] = true
			}
			pool = append(pool, cand)
			chosen[i] = true
		}
		for _, i := range duplicates {
			if len(pool) >= limit {
				break
			}
			pool = append(pool, ordered[i])
			chosen[i] = true
		}
		poolLimitedIDs = []string{}
		for i, cand := range ordered {
			if !chosen[i] {
				poolLimitedIDs = append(poolLimitedIDs, cand.item.ID)
			}
		}
		if len(poolLimitedIDs) > 0 {
			if req.RetrievalVersion == "v3" {
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "admission_pool_limited", Detail: fmt.Sprintf("v3 admission pool limited to %d candidates", len(pool))})
			} else {
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "candidate_pool_limited", Detail: fmt.Sprintf("v2 candidate pool limited to %d items", len(pool))})
			}
		}
		ordered = pool
		if rerank == nil {
			pkg.Degraded = true
			degradeReasons = append(degradeReasons, degradeNoReranker)
			pkg.Gaps = append(pkg.Gaps, Gap{Kind: "rerank_unavailable", Detail: "v2 reranking not configured; deterministic candidate order used"})
		} else {
			// The 64 KiB input cap skips oversized candidates individually and
			// keeps every smaller one, so the submitted subset stays in its
			// original slots after the permutation is validated.
			subset, omitted := fitRerankSubset(query, ordered)
			if len(omitted) > 0 {
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "rerank_input_limited", Detail: fmt.Sprintf("v2 rerank input skipped %d oversized candidate(s) by the 64 KiB cap", len(omitted))})
			}
			if len(subset) == 0 {
				pkg.Degraded = true
				degradeReasons = append(degradeReasons, "decision rerank input exceeds 64 KiB")
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "rerank_failed", Detail: "no candidate fits the 64 KiB rerank input limit"})
			} else {
				original := make([]memory.Item, 0, len(subset))
				for _, idx := range subset {
					original = append(original, ordered[idx].item)
				}
				returned, err := rerank.Rerank(ctx, query, cloneItems(original))
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Package{}, ctxErr
				}
				if err != nil || !validPermutation(original, returned) {
					pkg.Degraded = true
					detail := "reranker returned an invalid item permutation"
					if err != nil {
						detail = "reranker failed: " + err.Error()
					}
					degradeReasons = append(degradeReasons, detail)
					pkg.Gaps = append(pkg.Gaps, Gap{Kind: "rerank_failed", Detail: detail})
				} else {
					pkg.Trace.DecisionRerank = true
					ordered = fillRerankSlots(ordered, subset, returned)
				}
			}
		}
	}

	// Step 5b: v3 evidence admission, after ranking/reranking and before dedupe
	// and the budget. Only admitted candidates can become items or evidence.
	// admittedEvidence holds the assessor-reviewed refs of every admitted
	// candidate, keyed like the items; the v3 evidence assembly may only emit
	// these refs, never a neighbour window.
	admittedEvidence := map[string][]EvidenceRef{}
	if req.RetrievalVersion == "v3" {
		if query == "" {
			// An explicit navigation request has no question to assess: the
			// navigation context is still returned, but nothing claims to
			// answer the query.
			pkg.Gaps = append(pkg.Gaps, Gap{Kind: "assessment_query_missing", Detail: "no query to assess; navigation context only"})
			pkg.Sufficiency = &EvidenceAssessment{Status: "unknown", EvidenceRefs: []string{}}
		} else {
			switch {
			case deps.AdmissionPolicy.Validate(deps.AllowCalibrationPolicy) != nil:
				return admissionBlocked(pkg, degradeReasons, "admission_unavailable", deps.AdmissionPolicy.Validate(deps.AllowCalibrationPolicy).Error()), nil
			case deps.Semantic == nil:
				return admissionBlocked(pkg, degradeReasons, "admission_unavailable", "semantic backend not configured"), nil
			case !deps.AdmissionPolicy.MatchesIdentity(deps.Semantic.Describe()):
				return admissionBlocked(pkg, degradeReasons, "admission_unavailable", "admission policy does not match the configured embedding provider"), nil
			case deps.CandidateAssessor == nil:
				return admissionBlocked(pkg, degradeReasons, "admission_unavailable", "candidate assessor not configured"), nil
			}
			admissionStarted := time.Now()
			candidatesForAdmission, rejections, err := buildAdmissionCandidates(ctx, store, db, scope, ordered)
			if err != nil {
				return Package{}, err
			}
			decisions, err := deps.CandidateAssessor.AssessCandidates(ctx, query, candidatesForAdmission)
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Package{}, ctxErr
				}
				return admissionBlocked(pkg, degradeReasons, "admission_failed", "candidate assessment failed"), nil
			}
			if err := validateAdmissionDecisions(candidatesForAdmission, decisions, deps.AdmissionPolicy.Threshold); err != nil {
				return admissionBlocked(pkg, degradeReasons, "admission_failed", err.Error()), nil
			}
			decisionByID := make(map[string]AdmissionDecision, len(decisions))
			for _, decision := range decisions {
				decisionByID[decision.ItemID] = decision
			}
			admitted := map[string]bool{}
			decisionTraces := make([]AdmissionDecisionTrace, 0, len(decisions))
			rejected := append([]AdmissionRejection(nil), rejections...)
			for _, cand := range candidatesForAdmission {
				decision, ok := decisionByID[cand.Item.ID]
				if !ok {
					continue
				}
				decisionTraces = append(decisionTraces, AdmissionDecisionTrace{ItemID: decision.ItemID, Relation: decision.Relation, Probability: decision.Probability})
				if decision.Relation != RelationSupports && decision.Relation != RelationRefutes {
					rejected = append(rejected, AdmissionRejection{ItemID: cand.Item.ID, Reason: "relation_" + decision.Relation})
					continue
				}
				if decision.Probability < deps.AdmissionPolicy.Threshold {
					rejected = append(rejected, AdmissionRejection{ItemID: cand.Item.ID, Reason: "below_threshold"})
					continue
				}
				admitted[cand.Item.ID] = true
				admittedEvidence[candidateKey(cand.Item)] = cand.Evidence
			}
			kept := make([]candidate, 0, len(ordered))
			for _, cand := range ordered {
				if admitted[cand.item.ID] {
					kept = append(kept, cand)
				}
			}
			ordered = kept
			admissionLatency := float64(time.Since(admissionStarted)) / float64(time.Millisecond)
			pkg.Trace.Admission = &AdmissionTrace{
				LatencyMS:      admissionLatency,
				Schema:         AdmissionPolicySchema,
				Threshold:      deps.AdmissionPolicy.Threshold,
				AssessorModel:  deps.AdmissionPolicy.AssessorModel,
				Candidates:     len(candidatesForAdmission),
				Admitted:       len(kept),
				PoolLimitedIDs: poolLimitedIDs,
				Rejected:       rejected,
				Decisions:      decisionTraces,
			}
		}
	}

	// Step 6: budget the ranked items first, then attach evidence windows. An
	// item that cannot fit is skipped whole (never truncated) and its sources
	// never block a later, smaller item. Invalid UTF-8 is a hard error and is
	// checked after the hard filters but before any budget decision.
	for _, c := range ordered {
		if !utf8.ValidString(c.item.Summary) || !utf8.ValidString(c.item.Content) {
			return Package{}, fmt.Errorf("contextbuild: invalid_utf8_content: item %q is not valid UTF-8", c.item.ID)
		}
	}
	selected := []candidate{}
	seenSources := map[string]bool{}
	skippedItemIDs := []string{}
	skippedEvidenceTurnIDs := []string{}
	bytesUsed := 0
	itemBudgetExceeded := false
	maxItemsReached := false
	for _, c := range ordered {
		if len(selected) >= maxItems {
			maxItemsReached = true
			break
		}
		if candidateSourcesCovered(c, seenSources) {
			// Source-evidence dedupe is not a budget omission: it must not set
			// Truncated or emit a budget gap.
			continue
		}
		itemBytes := len(c.item.Summary) + len(c.item.Content)
		if bytesUsed+itemBytes > maxBytes {
			skippedItemIDs = appendUnique(skippedItemIDs, c.item.ID)
			itemBudgetExceeded = true
			continue
		}
		selected = append(selected, c)
		claimCandidateSources(c, seenSources)
		bytesUsed += itemBytes
	}

	// Step 7: evidence for accepted items, in their final stable order. v1/v2
	// and the queryless v3 navigation use the legacy windows: the centre turn
	// gates the window, neighbours are tried centre -> previous -> next within
	// one of the three allowed window slots and the emitted refs stay in
	// transcript order. An explicit v3 query instead assembles only the refs
	// its admitted candidates presented to the assessor, revalidated against
	// the current store and scope.
	evidence := []EvidenceRef{}
	evidenceIndex := map[string]int{}
	windowsAccepted := 0
	evidenceBudgetExceeded := false
	evidenceMissing := false
	includeBudgetedEvidence := req.IncludeRawEvidence || req.RetrievalVersion == "v3" || (req.RetrievalVersion == "v2" && deps.Assessor != nil)
	v3QueryEvidence := req.RetrievalVersion == "v3" && query != ""
	for _, c := range selected {
		if v3QueryEvidence || !includeBudgetedEvidence || windowsAccepted >= maxEvidenceItems {
			continue
		}
		turnID := c.firstEvidenceTurn()
		if turnID == "" {
			continue
		}
		window, err := store.GetCurrentEvidenceWindow(ctx, turnID, evidenceRadius)
		if err != nil {
			if errors.Is(err, memory.ErrNotFound) {
				skippedEvidenceTurnIDs = appendUnique(skippedEvidenceTurnIDs, turnID)
				evidenceMissing = true
				continue
			}
			return Package{}, err
		}
		for _, turn := range window.Turns {
			if !utf8.ValidString(turn.Text) {
				return Package{}, fmt.Errorf("contextbuild: invalid_utf8_content: turn %q is not valid UTF-8", turn.ID)
			}
		}
		center := -1
		for i := range window.Turns {
			if window.Turns[i].IsTarget {
				center = i
			}
		}
		allowed := make([]bool, len(window.Turns))
		for i, turn := range window.Turns {
			ok, err := scope.allowsEvidence(ctx, db, turn.ID)
			if err != nil {
				return Package{}, err
			}
			allowed[i] = ok
		}
		if center < 0 || !allowed[center] {
			// The centre is gone from the current scope (superseded, ambient,
			// outside the requested scope). Its neighbours cannot stand in for
			// it, so the window contributes nothing.
			skippedEvidenceTurnIDs = appendUnique(skippedEvidenceTurnIDs, turnID)
			evidenceMissing = true
			continue
		}
		if _, seen := evidenceIndex[window.Turns[center].ID]; !seen {
			// A centre already carried by an earlier window is reused before
			// the byte cap: charging it again would drop this item's whole
			// window and its attribution for bytes already paid.
			centerBytes := len(window.Turns[center].Text)
			if bytesUsed+centerBytes > maxBytes {
				skippedEvidenceTurnIDs = appendUnique(skippedEvidenceTurnIDs, window.Turns[center].ID)
				evidenceBudgetExceeded = true
				continue
			}
		}
		windowsAccepted++
		attempts := []int{center}
		if center > 0 {
			attempts = append(attempts, center-1)
		}
		if center+1 < len(window.Turns) {
			attempts = append(attempts, center+1)
		}
		acceptedIdx := make([]int, 0, len(attempts))
		windowBytes := bytesUsed
		for _, idx := range attempts {
			turn := window.Turns[idx]
			if !allowed[idx] {
				if idx != center {
					skippedEvidenceTurnIDs = appendUnique(skippedEvidenceTurnIDs, turn.ID)
				}
				continue
			}
			if _, ok := evidenceIndex[turn.ID]; ok {
				acceptedIdx = append(acceptedIdx, idx)
				continue
			}
			if windowBytes+len(turn.Text) > maxBytes {
				skippedEvidenceTurnIDs = appendUnique(skippedEvidenceTurnIDs, turn.ID)
				evidenceBudgetExceeded = true
				continue
			}
			windowBytes += len(turn.Text)
			acceptedIdx = append(acceptedIdx, idx)
		}
		// Emit this window's accepted refs in transcript order.
		sort.Ints(acceptedIdx)
		for _, idx := range acceptedIdx {
			turn := window.Turns[idx]
			if existing, ok := evidenceIndex[turn.ID]; ok {
				evidence[existing].UsedByItemIDs = appendUnique(evidence[existing].UsedByItemIDs, c.item.ID)
				continue
			}
			evidenceIndex[turn.ID] = len(evidence)
			evidence = append(evidence, EvidenceRef{
				TurnID:          turn.ID,
				Text:            turn.Text,
				SpeakerScopedID: turn.SpeakerScopedID,
				GlobalStartMS:   turn.GlobalStartMS,
				GlobalEndMS:     turn.GlobalEndMS,
				UsedByItemIDs:   []string{c.item.ID},
			})
		}
		bytesUsed = windowBytes
	}
	if v3QueryEvidence && includeBudgetedEvidence {
		var skipped []string
		var assembleErr error
		evidence, bytesUsed, skipped, evidenceBudgetExceeded, evidenceMissing, assembleErr = assembleAdmittedEvidence(ctx, store, db, scope, selected, admittedEvidence, maxBytes, bytesUsed)
		if assembleErr != nil {
			return Package{}, assembleErr
		}
		skippedEvidenceTurnIDs = append(skippedEvidenceTurnIDs, skipped...)
	}
	truncated := itemBudgetExceeded || evidenceBudgetExceeded || maxItemsReached
	if itemBudgetExceeded {
		pkg.Gaps = append(pkg.Gaps, Gap{Kind: "item_budget_exceeded", Detail: fmt.Sprintf("%d item(s) skipped by the byte budget", len(skippedItemIDs))})
	}
	if evidenceBudgetExceeded {
		pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_budget_exceeded", Detail: fmt.Sprintf("%d evidence turn(s) skipped by the byte budget", len(skippedEvidenceTurnIDs))})
	}
	if evidenceMissing {
		pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_missing", Detail: "cited evidence is no longer available in the current scope"})
	}

	// v1 preserves its historical post-budget shadow rerank.
	items := make([]memory.Item, 0, len(selected))
	for _, c := range selected {
		items = append(items, c.item)
	}
	if len(items) == 0 {
		items = []memory.Item{}
	}
	if req.RetrievalVersion == "v2" {
		// v2 already ranked the bounded candidate pool before budgeting.
	} else if req.RetrievalVersion == "v3" {
		// v3 keeps the pool permutation that ran before admission and the
		// budget; the post-budget shadow rerank is a v1-only behaviour.
	} else if rerank == nil {
		pkg.Degraded = true
		degradeReasons = append([]string{degradeNoReranker}, degradeReasons...)
	} else if len(items) > 0 {
		reordered, err := rerank.Rerank(ctx, query, items)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Package{}, ctxErr
		}
		if err != nil {
			pkg.Degraded = true
			degradeReasons = append(degradeReasons, "decision rerank failed: "+err.Error())
		} else {
			pkg.Trace.DecisionRerank = true
			items = reordered
			if items == nil {
				items = []memory.Item{}
			}
		}
	}
	pkg.DegradeReason = strings.Join(degradeReasons, "; ")

	pkg.Items = items
	pkg.Evidence = evidence
	pkg.Truncated = truncated
	pkg.Trace.Budget = BudgetTrace{
		BytesUsed:              bytesUsed,
		ItemsUsed:              len(items),
		EvidenceUsed:           len(evidence),
		SkippedItemIDs:         skippedItemIDs,
		SkippedEvidenceTurnIDs: skippedEvidenceTurnIDs,
	}
	pkg.Coverage.Conversations = coveredConversations(items, convID)
	pkg.Coverage.TopicIDs = coveredTopics(items)
	if scope.topicScoped() || scope.conversationID != "" {
		inScope := make([]string, 0, len(pkg.Coverage.Conversations))
		for _, cid := range pkg.Coverage.Conversations {
			if scope.conversationAllowed(cid) {
				inScope = append(inScope, cid)
			}
		}
		pkg.Coverage.Conversations = inScope
		topicScope := make([]string, 0, len(pkg.Coverage.TopicIDs))
		for _, tid := range pkg.Coverage.TopicIDs {
			if scope.topicAllowed(tid) {
				topicScope = append(topicScope, tid)
			}
		}
		pkg.Coverage.TopicIDs = topicScope
	}
	pkg.Coverage.TimeRange = TimeRange{
		StartedAfter:  req.StartedAfter,
		StartedBefore: req.StartedBefore,
	}
	pkg.Coverage.Branches = Branches{
		Lexical:  query != "",
		Links:    len(pkg.Trace.LinksExpanded) > 0,
		Evidence: len(evidence) > 0,
		Semantic: len(pkg.Trace.Semantic.HitIDs) > 0,
	}

	if unknown, err := hasUnknownTimeConversation(ctx, db, pkg.Coverage.Conversations); err != nil {
		return Package{}, err
	} else {
		pkg.Coverage.TimeRange.UnknownTimeIncluded = unknown
	}

	if err := collectGaps(ctx, db, &pkg, truncated); err != nil {
		return Package{}, err
	}
	if err := hydrateFinalEvidence(ctx, store, pkg.Evidence); err != nil {
		return Package{}, err
	}
	if req.RetrievalVersion == "v2" || req.RetrievalVersion == "v3" {
		pkg.Sufficiency = &EvidenceAssessment{Status: "unknown", EvidenceRefs: []string{}}
		if deps.Assessor == nil {
			pkg.Degraded = true
			degradeReasons = append(degradeReasons, "evidence assessor not configured")
			pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_assessment_unavailable", Detail: "v2 evidence sufficiency was not assessed"})
			if !hasItemEvidence(items) {
				pkg.Sufficiency = &EvidenceAssessment{Status: "insufficient", EvidenceRefs: []string{}}
			}
		} else {
			assessmentEvidence, allowedRefs, evidenceErr := evidenceForAssessment(items, pkg.Evidence)
			if evidenceErr != nil {
				pkg.Degraded = true
				degradeReasons = append(degradeReasons, "evidence assessment input exceeds 64 KiB")
				pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_assessment_failed", Detail: "final budgeted evidence exceeds the 64 KiB assessment input limit"})
			} else if len(assessmentEvidence) == 0 {
				pkg.Sufficiency = &EvidenceAssessment{Status: "insufficient", EvidenceRefs: []string{}}
			} else {
				assessment, err := deps.Assessor.Assess(ctx, query, assessmentEvidence)
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Package{}, ctxErr
				}
				if err != nil {
					pkg.Degraded = true
					degradeReasons = append(degradeReasons, "evidence assessment failed: "+err.Error())
					pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_assessment_failed", Detail: "evidence sufficiency could not be determined"})
				} else if validAssessment(assessment, allowedRefs) {
					pkg.Sufficiency = &assessment
				} else {
					pkg.Degraded = true
					degradeReasons = append(degradeReasons, "evidence assessment returned invalid status or references")
					pkg.Gaps = append(pkg.Gaps, Gap{Kind: "evidence_assessment_failed", Detail: "evidence assessment returned invalid status or references"})
				}
			}
		}
	}
	pkg.Ranking = rankingFor(items, candidates, fusion == "rrf")
	pkg.DegradeReason = strings.Join(degradeReasons, "; ")
	if err := ctx.Err(); err != nil {
		return Package{}, err
	}
	return pkg, nil
}

// safeErrorDetail renders an error for a public gap without leaking response
// bodies, tokens or endpoint parameters. Database diagnostics rarely contain
// any of those, but URLs are redacted and the detail is bounded anyway.
func safeErrorDetail(err error) string {
	if err == nil {
		return ""
	}
	detail := strings.TrimSpace(err.Error())
	if idx := strings.Index(detail, "http://"); idx >= 0 {
		detail = detail[:idx] + "[url]"
	}
	if idx := strings.Index(detail, "https://"); idx >= 0 {
		detail = detail[:idx] + "[url]"
	}
	detail = strings.ReplaceAll(detail, "Bearer ", "Bearer [redacted]")
	if len(detail) > 240 {
		detail = detail[:240]
	}
	return detail
}

// rankingFor reports the retrieval provenance of every returned item, in item
// order. Items that somehow lost their candidate entry still carry an identity
// entry so ranking[i] always describes items[i].
func rankingFor(items []memory.Item, candidates *candidateSet, rrf bool) []ItemRanking {
	byKey := make(map[string]ItemRanking, len(candidates.order))
	for _, cand := range candidates.order {
		ranking := ItemRanking{
			ItemID: cand.item.ID, Kind: cand.item.Kind, Sources: sortedSources(cand.sources),
			Score: cand.score, Branches: cand.sources, LinkIDs: append([]string(nil), cand.linkIDs...),
		}
		if rrf {
			ranking.Ranks = cand.ranks
		}
		byKey[candidateKey(cand.item)] = ranking
	}
	out := make([]ItemRanking, 0, len(items))
	for _, item := range items {
		if rank, ok := byKey[candidateKey(item)]; ok {
			out = append(out, rank)
			continue
		}
		out = append(out, ItemRanking{ItemID: item.ID, Kind: item.Kind, Sources: []string{}, Branches: map[string]float64{}})
	}
	return out
}

func candidateItems(candidates []candidate) []memory.Item {
	out := make([]memory.Item, len(candidates))
	for i, c := range candidates {
		out[i] = c.item
	}
	return out
}

func cloneItems(items []memory.Item) []memory.Item {
	out := make([]memory.Item, len(items))
	for i, item := range items {
		out[i] = item
		out[i].TopicIDs = cloneStrings(item.TopicIDs)
		out[i].EvidenceTurnIDs = cloneStrings(item.EvidenceTurnIDs)
		out[i].DerivedFrom = cloneStrings(item.DerivedFrom)
		if item.SpeakerScopedID != nil {
			v := *item.SpeakerScopedID
			out[i].SpeakerScopedID = &v
		}
		if item.SpeakerEntityID != nil {
			v := *item.SpeakerEntityID
			out[i].SpeakerEntityID = &v
		}
		if item.SpeakerPersonID != nil {
			v := *item.SpeakerPersonID
			out[i].SpeakerPersonID = &v
		}
		if item.GlobalStartMS != nil {
			v := *item.GlobalStartMS
			out[i].GlobalStartMS = &v
		}
		if item.GlobalEndMS != nil {
			v := *item.GlobalEndMS
			out[i].GlobalEndMS = &v
		}
	}
	return out
}

func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

func validPermutation(original, reordered []memory.Item) bool {
	if len(original) != len(reordered) {
		return false
	}
	used := make([]bool, len(original))
	for _, got := range reordered {
		found := -1
		for i, want := range original {
			if !used[i] && candidateKey(want) == candidateKey(got) && reflect.DeepEqual(want, got) {
				found = i
				break
			}
		}
		if found < 0 {
			return false
		}
		used[found] = true
	}
	return true
}

func validAssessment(a EvidenceAssessment, evidence []EvidenceRef) bool {
	if a.Status != "sufficient" && a.Status != "insufficient" && a.Status != "unknown" {
		return false
	}
	allowed := make(map[string]bool, len(evidence))
	for _, ev := range evidence {
		allowed[ev.TurnID] = true
	}
	seen := map[string]bool{}
	for _, id := range a.EvidenceRefs {
		if !allowed[id] || seen[id] {
			return false
		}
		seen[id] = true
	}
	if a.Status == "sufficient" && len(a.EvidenceRefs) == 0 {
		return false
	}
	return true
}

// evidenceForAssessment uses only evidence that is present in the final budgeted
// package: returned evidence windows and raw turn items whose text used item budget.
func evidenceForAssessment(items []memory.Item, finalEvidence []EvidenceRef) ([]EvidenceRef, []EvidenceRef, error) {
	byID := make(map[string]EvidenceRef, len(finalEvidence))
	for _, ev := range finalEvidence {
		byID[ev.TurnID] = ev
	}
	allowed := make(map[string]bool, len(finalEvidence))
	for _, ev := range finalEvidence {
		allowed[ev.TurnID] = true
	}
	for _, item := range items {
		if item.Kind != "turn" || item.Content == "" {
			continue
		}
		id := item.ID
		if id == "" {
			id = item.TurnID
		}
		if id == "" {
			continue
		}
		if _, ok := byID[id]; !ok {
			byID[id] = EvidenceRef{TurnID: id, Text: item.Content, SpeakerScopedID: item.SpeakerScopedID, GlobalStartMS: item.GlobalStartMS, GlobalEndMS: item.GlobalEndMS}
			allowed[id] = true
		}
	}
	ids := sortedKeys(allowed)
	out := make([]EvidenceRef, 0, len(ids))
	refs := make([]EvidenceRef, 0, len(ids))
	used := 0
	for _, id := range ids {
		ev, ok := byID[id]
		if !ok {
			continue
		}
		lineSize := len(ev.TurnID) + len(ev.Text) + 2
		if used+lineSize > maxRerankInputBytes {
			return nil, nil, errors.New("final evidence exceeds 64 KiB model input limit")
		}
		used += lineSize
		out = append(out, ev)
		refs = append(refs, EvidenceRef{TurnID: id})
	}
	return out, refs, nil
}

func hasItemEvidence(items []memory.Item) bool {
	for _, item := range items {
		if len(item.EvidenceTurnIDs) > 0 || (item.Kind == "turn" && item.TurnID != "") {
			return true
		}
	}
	return false
}

// sortedSources returns the branch names in the fixed branchOrder.
func sortedSources(sources map[string]float64) []string {
	out := make([]string, 0, len(sources))
	for _, branch := range branchOrder {
		if _, ok := sources[branch]; ok {
			out = append(out, branch)
		}
	}
	return out
}

// candidateSet accumulates deduplicated candidates in first-seen order.
type candidateSet struct {
	order []*candidate
	index map[string]int
}

func newCandidateSet() *candidateSet {
	return &candidateSet{index: map[string]int{}}
}

func candidateKey(item memory.Item) string { return item.Kind + "\x00" + item.ID }

func (c *candidateSet) add(item memory.Item, branch string, raw float64, rank int, evidence []string, linkIDs []string) {
	key := candidateKey(item)
	if idx, ok := c.index[key]; ok {
		cand := c.order[idx]
		if cand.sources == nil {
			cand.sources = map[string]float64{}
		}
		if raw > cand.sources[branch] {
			cand.sources[branch] = raw
		}
		if rank > 0 && (branch == SourceLexical || branch == SourceSemantic) {
			if cand.ranks == nil {
				cand.ranks = map[string]int{}
			}
			if old := cand.ranks[branch]; old == 0 || rank < old {
				cand.ranks[branch] = rank
			}
		}
		cand.score = fusedScore(cand.sources)
		if len(cand.evidence) == 0 && len(evidence) > 0 {
			cand.evidence = evidence
		}
		cand.linkIDs = mergeSortedUnique(cand.linkIDs, linkIDs)
		return
	}
	sources := map[string]float64{branch: raw}
	var ranks map[string]int
	if rank > 0 && (branch == SourceLexical || branch == SourceSemantic) {
		ranks = map[string]int{branch: rank}
	}
	c.index[key] = len(c.order)
	c.order = append(c.order, &candidate{
		item: item, score: fusedScore(sources), evidence: evidence, sources: sources, ranks: ranks,
		linkIDs: mergeSortedUnique(nil, linkIDs),
	})
}

func (c *candidateSet) applyRRF() {
	for _, cand := range c.order {
		cand.score = rrfScore(cand)
	}
}

// mergeSortedUnique unions two sorted, deduplicated string slices.
func mergeSortedUnique(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	set := make(map[string]bool, len(a)+len(b))
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		set[s] = true
	}
	return sortedKeys(set)
}

func (c *candidateSet) topicIDs() []string {
	set := map[string]bool{}
	for _, cand := range c.order {
		for _, tid := range cand.item.TopicIDs {
			if tid != "" {
				set[tid] = true
			}
		}
	}
	return sortedKeys(set)
}

func (c *candidateSet) conversationIDs() []string {
	set := map[string]bool{}
	for _, cand := range c.order {
		if cand.item.ConversationID != "" {
			set[cand.item.ConversationID] = true
		}
	}
	return sortedKeys(set)
}

func (c *candidateSet) scanned() Scanned {
	var s Scanned
	for _, cand := range c.order {
		switch {
		case isNoteKind(cand.item.Kind):
			s.Notes++
		case cand.item.Kind == "turn":
			s.Turns++
		}
	}
	return s
}

// sorted puts direct matches ahead of expansions for text queries. Without a
// ranking query, it orders by kind, score, then ID for browsing and v3.
func (c *candidateSet) sorted(query string) []candidate {
	const (
		fullQueryMatch uint8 = iota
		directMatch
		expandedMatch
	)
	query = strings.ToLower(query)
	out := make([]candidate, 0, len(c.order))
	for _, cand := range c.order {
		ranked := *cand
		if query != "" {
			_, lexical := cand.sources[SourceLexical]
			_, semantic := cand.sources[SourceSemantic]
			ranked.queryMatchTier = expandedMatch
			if lexical || semantic {
				ranked.queryMatchTier = directMatch
			}
			if lexical {
				text := cand.item.Summary
				if cand.item.Kind == "turn" {
					text = cand.item.Content
				}
				if strings.Contains(strings.ToLower(text), query) {
					ranked.queryMatchTier = fullQueryMatch
				}
			}
		}
		out = append(out, ranked)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := &out[i], &out[j]
		if query != "" {
			if a.queryMatchTier != b.queryMatchTier {
				return a.queryMatchTier < b.queryMatchTier
			}
			if a.score != b.score {
				return a.score > b.score
			}
		}
		ri, rj := kindRank(a.item.Kind), kindRank(b.item.Kind)
		if ri != rj {
			return ri < rj
		}
		if a.score != b.score {
			return a.score > b.score
		}
		return a.item.ID < b.item.ID
	})
	return out
}

// candidateEvidenceIDs returns the source turn ids a candidate cites: the
// hydrated evidence when present, otherwise the item's own evidence ids.
func candidateEvidenceIDs(c candidate) []string {
	if len(c.evidence) > 0 {
		return c.evidence
	}
	return evidenceOf(c.item)
}

// refSetKey builds the bounded-pool grouping key: a candidate's non-empty
// source refs, sorted and deduplicated, joined by NUL so distinct ref sets
// never collide through concatenation.
func refSetKey(refs []string) string {
	sortedRefs := append([]string(nil), refs...)
	sort.Strings(sortedRefs)
	deduped := sortedRefs[:0]
	for i, ref := range sortedRefs {
		if i == 0 || ref != sortedRefs[i-1] {
			deduped = append(deduped, ref)
		}
	}
	return strings.Join(deduped, "\x00")
}

// minInt returns the smaller of two ints.
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// candidateSourcesCovered reports whether every source turn of the candidate
// is already claimed by an accepted item. An item with no sources is never
// deduped.
func candidateSourcesCovered(c candidate, seen map[string]bool) bool {
	ev := candidateEvidenceIDs(c)
	if len(ev) == 0 {
		return false
	}
	for _, id := range ev {
		if !seen[id] {
			return false
		}
	}
	return true
}

// claimCandidateSources reserves the candidate's source turns. It is called
// only for accepted items, so a skipped candidate never hides a later one.
func claimCandidateSources(c candidate, seen map[string]bool) {
	for _, id := range candidateEvidenceIDs(c) {
		seen[id] = true
	}
}

// fitRerankSubset keeps every candidate that still fits the 64 KiB decision
// request, skipping oversized ones individually. The returned indices are the
// submitted slots in their original order; omitted candidates keep their
// pre-rerank slot.
func fitRerankSubset(query string, ordered []candidate) ([]int, []string) {
	subset := make([]int, 0, len(ordered))
	omitted := []string{}
	items := make([]memory.Item, 0, len(ordered))
	for i, cand := range ordered {
		trial := append(append([]memory.Item(nil), items...), cand.item)
		if rerankInputBytes(query, trial) > maxRerankInputBytes {
			omitted = append(omitted, cand.item.ID)
			continue
		}
		items = trial
		subset = append(subset, i)
	}
	return subset, omitted
}

// fillRerankSlots writes the reranked subset back into the submitted slots and
// leaves omitted candidates exactly where they were.
func fillRerankSlots(ordered []candidate, subset []int, reordered []memory.Item) []candidate {
	out := append([]candidate(nil), ordered...)
	for k, idx := range subset {
		out[idx].item = reordered[k]
	}
	return out
}

func (c candidate) firstEvidenceTurn() string {
	if c.item.Kind == "turn" {
		// Item.ID is the stored turn row id; Item.TurnID carries the original
		// transcript reference, which evidence lookups do not accept.
		if c.item.ID != "" {
			return c.item.ID
		}
		return c.item.TurnID
	}
	if len(c.item.EvidenceTurnIDs) > 0 {
		return c.item.EvidenceTurnIDs[0]
	}
	if len(c.evidence) > 0 {
		return c.evidence[0]
	}
	return ""
}

// hydrateEvidence resolves evidence turn ids (ordered by ordinal) for note
// items in one query per page. With allNotes=false only items whose stored
// view carries none are resolved, matching the legacy no-evidence convention.
// With allNotes=true every note is resolved so a caller that must compare a
// candidate against its canonical stored refs (v3 admission) never trusts the
// scope-trimmed in-memory subset. Items with no evidence rows yield nothing.
func hydrateEvidence(ctx context.Context, db *sql.DB, items []memory.Item, allNotes bool) (map[string][]string, error) {
	ids := []string{}
	for _, it := range items {
		if isNoteKind(it.Kind) && (allNotes || len(it.EvidenceTurnIDs) == 0) {
			ids = append(ids, it.ID)
		}
	}
	out := map[string][]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT ne.note_id, ne.turn_id FROM note_evidence ne WHERE ne.note_id IN (`+placeholders(len(ids))+`) ORDER BY ne.note_id, ne.ordinal`, stringsToAny(ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var noteID, turnID string
		if err := rows.Scan(&noteID, &turnID); err != nil {
			return nil, err
		}
		out[noteID] = append(out[noteID], turnID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// itemFromHit resolves a search hit into its full item. Note evidence ids come
// from the hit when present; otherwise they are hydrated from the stored item
// or its evidence window, so items discovered through navigation and link
// expansion also carry their source turns.
func itemFromHit(ctx context.Context, store *memory.Store, hit memory.SearchHit) (memory.Item, []string, error) {
	detail, err := store.GetItem(ctx, hit.ID, false)
	if err != nil {
		return memory.Item{}, nil, err
	}
	evidence := hit.EvidenceTurnIDs
	if len(evidence) == 0 {
		evidence = evidenceOf(detail.Item)
	}
	if len(evidence) == 0 {
		ids := make([]string, 0, len(detail.Evidence))
		for _, ev := range detail.Evidence {
			if ev.ID != "" {
				ids = append(ids, ev.ID)
			}
		}
		evidence = ids
	}
	if len(detail.Item.EvidenceTurnIDs) == 0 && detail.Item.Kind != "turn" {
		detail.Item.EvidenceTurnIDs = evidence
	}
	return detail.Item, evidence, nil
}

// evidenceOf returns the source evidence turn ids of an item: the turn's own
// id for turn items and the note's evidence list otherwise.
func evidenceOf(item memory.Item) []string {
	switch {
	case item.Kind == "turn":
		// Item.ID is the stored turn row id; Item.TurnID carries the original
		// transcript reference, which evidence lookups do not accept.
		if item.ID != "" {
			return []string{item.ID}
		}
		if item.TurnID != "" {
			return []string{item.TurnID}
		}
		return nil
	case isNoteKind(item.Kind):
		return item.EvidenceTurnIDs
	default:
		return nil
	}
}

func isNoteKind(kind string) bool { return kind != "turn" && kind != "conversation" }

func kindRank(kind string) int {
	switch {
	case isNoteKind(kind):
		return 0
	case kind == "turn":
		return 1
	default:
		return 2
	}
}

// otherTopic returns the topic endpoint of a link that is not tid.
func otherTopic(link memorylink.MemoryLink, tid string) string {
	if link.FromKind == "topic" && link.FromID != tid {
		return link.FromID
	}
	if link.ToKind == "topic" && link.ToID != tid {
		return link.ToID
	}
	return ""
}

// collectGaps appends the deterministic coverage gaps that apply.
func collectGaps(ctx context.Context, db *sql.DB, pkg *Package, truncated bool) error {
	if len(pkg.Items) == 0 {
		pkg.Gaps = append(pkg.Gaps, Gap{Kind: "no_matches", Detail: "no current memory matched the query"})
	}
	if truncated {
		pkg.Gaps = append(pkg.Gaps, Gap{Kind: "budget_exhausted", Detail: "item or byte budget exhausted before all candidates were added"})
	}

	conversations := pkg.Coverage.Conversations
	if len(conversations) > 0 {
		stale, err := staleArtifactIDs(ctx, db, conversations)
		if err != nil {
			return err
		}
		pkg.Trace.StaleFiltered = stale
		if len(stale) > 0 {
			pkg.Gaps = append(pkg.Gaps, Gap{
				Kind:   "stale_pending_reprocessing",
				Detail: fmt.Sprintf("%d stale artifact(s) pending reprocessing", len(stale)),
			})
		}

		unanalysed, err := unanalysedTurnCount(ctx, db, conversations)
		if err != nil {
			return err
		}
		if unanalysed > 0 {
			pkg.Gaps = append(pkg.Gaps, Gap{
				Kind:   "unanalysed_turns",
				Detail: fmt.Sprintf("%d turn(s) lack %s analysis coverage", unanalysed, jobproto.ExtractProcessorVersion),
			})
		}

		incomplete, err := recordingsWithoutAttachments(ctx, db, conversations)
		if err != nil {
			return err
		}
		if incomplete > 0 {
			pkg.Gaps = append(pkg.Gaps, Gap{
				Kind:   "transcript_incomplete",
				Detail: fmt.Sprintf("%d recording(s) have no source attachment", incomplete),
			})
		}
	}

	unknown := 0
	for _, item := range pkg.Items {
		if item.SpeakerScopedID == nil {
			unknown++
		}
	}
	for _, ref := range pkg.Evidence {
		if ref.SpeakerScopedID == nil {
			unknown++
		}
	}
	if unknown > 0 {
		pkg.Gaps = append(pkg.Gaps, Gap{
			Kind:   "speaker_identity_unknown",
			Detail: fmt.Sprintf("%d returned item(s)/evidence turn(s) have an unknown speaker identity", unknown),
		})
	}
	return nil
}

func staleArtifactIDs(ctx context.Context, db *sql.DB, conversations []string) ([]string, error) {
	query := fmt.Sprintf(`SELECT DISTINCT artifact_id FROM derived_artifacts WHERE stale=1 AND conversation_id IN (%s) ORDER BY artifact_id`, placeholders(len(conversations)))
	rows, err := db.QueryContext(ctx, query, stringsToAny(conversations)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func unanalysedTurnCount(ctx context.Context, db *sql.DB, conversations []string) (int, error) {
	query := fmt.Sprintf(`SELECT COUNT(*) FROM turns t WHERE t.conversation_id IN (%s) AND `+memory.CurrentTurnPredicate("t")+` AND NOT EXISTS(SELECT 1 FROM analysis_coverage ac WHERE ac.turn_id=t.id AND ac.processor_version=?)`, placeholders(len(conversations)))
	args := append(stringsToAny(conversations), jobproto.ExtractProcessorVersion)
	var count int
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func recordingsWithoutAttachments(ctx context.Context, db *sql.DB, conversations []string) (int, error) {
	query := fmt.Sprintf(`SELECT COUNT(*) FROM recordings r WHERE r.conversation_id IN (%s) AND NOT EXISTS(SELECT 1 FROM source_attachments a WHERE a.recording_id=r.id)`, placeholders(len(conversations)))
	var count int
	if err := db.QueryRowContext(ctx, query, stringsToAny(conversations)...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func hasUnknownTimeConversation(ctx context.Context, db *sql.DB, conversations []string) (bool, error) {
	if len(conversations) == 0 {
		return false, nil
	}
	query := fmt.Sprintf(`SELECT COUNT(*) FROM conversations c LEFT JOIN recordings r ON r.id=c.recording_id WHERE c.id IN (%s) AND r.recording_started_at IS NULL`, placeholders(len(conversations)))
	var count int
	if err := db.QueryRowContext(ctx, query, stringsToAny(conversations)...).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func coveredConversations(items []memory.Item, requestConversation string) []string {
	set := map[string]bool{}
	for _, item := range items {
		if item.ConversationID != "" {
			set[item.ConversationID] = true
		}
	}
	if requestConversation != "" {
		set[requestConversation] = true
	}
	return sortedKeys(set)
}

func coveredTopics(items []memory.Item) []string {
	set := map[string]bool{}
	for _, item := range items {
		for _, tid := range item.TopicIDs {
			if tid != "" {
				set[tid] = true
			}
		}
	}
	return sortedKeys(set)
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func normalizeIDs(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func appendUnique(in []string, value string) []string {
	for _, existing := range in {
		if existing == value {
			return in
		}
	}
	return append(in, value)
}

func firstN(in []string, n int) []string {
	if len(in) <= n {
		return in
	}
	return in[:n]
}

func maxOf(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, def, lo, hi int) int {
	if v <= 0 {
		v = def
	}
	if v < lo {
		v = lo
	}
	if v > hi {
		v = hi
	}
	return v
}
