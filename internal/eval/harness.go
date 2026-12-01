package eval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"recordingmcp/internal/contextbuild"
	"recordingmcp/internal/decision"
	"recordingmcp/internal/generate"
	"recordingmcp/internal/jobproto"
	"recordingmcp/internal/memory"
	"recordingmcp/internal/pipeline"
	"recordingmcp/internal/process"
	"recordingmcp/internal/semantic"
)

// Options configures one harness run.
type Options struct {
	DBPath        string
	CorpusPath    string
	QuestionsPath string
	LinksPath     string
	MaxItems      int
	MaxBytes      int
	// RetrievalPath enables the hybrid/lexical retrieval pass over a separate
	// question fixture. Empty disables the pass.
	RetrievalPath string
	// ProjectionPath enables the projection pass over its fixture. Empty
	// disables the pass.
	ProjectionPath string
	// SemanticProvider overrides the default offline hashing embedder.
	SemanticProvider semantic.Provider
	// SemanticProviderConfigured distinguishes an explicit off provider from
	// the zero-value options default, which remains the offline hash provider.
	SemanticProviderConfigured bool
	// LexicalOnly skips semantic indexing and the hybrid pass.
	LexicalOnly bool
	// MinimumSimilarity optionally overrides semantic admission for calibration.
	MinimumSimilarity *float64
	// RetrievalVersion selects the implementation under evaluation; empty is v1.
	RetrievalVersion string
	// Fusion is passed only to the retrieval pass; empty/raw are equivalent.
	Fusion string
	// RerankCandidateLimit bounds the v2 pre-budget reranker pool.
	RerankCandidateLimit int
	// LifecyclePath lists sources to forget before retrieval (v3 leakage).
	LifecyclePath string
	Reranker      contextbuild.Reranker
	Assessor      contextbuild.EvidenceAssessor
	// CandidateAssessor and AdmissionPolicy enable the explicit v3 gate.
	CandidateAssessor contextbuild.CandidateAssessor
	AdmissionPolicy   *contextbuild.AdmissionPolicy
	// AllowCalibrationPolicy lets the runner exercise a calibration policy.
	AllowCalibrationPolicy bool
	// EngineTiming measures the assessor engine's own wall time per query. It
	// is set only by the offline profile and never by a served surface.
	EngineTiming *EngineTiming
	// AdmissionStats receives the assessor's request accounting when the
	// profile sets it. Nil leaves the assessor silent.
	AdmissionStats *contextbuild.AdmissionRequestStats
}

// Report is the machine-readable evaluation report.
type Report struct {
	CorpusSegments     int              `json:"corpus_segments"`
	Conversations      int              `json:"conversations"`
	Questions          int              `json:"questions"`
	RetrievalQuestions int              `json:"retrieval_questions"`
	Links              []AppliedLink    `json:"links"`
	Metrics            Metrics          `json:"metrics"`
	PerQuestion        []QuestionResult `json:"per_question"`
}

// Metrics are the aggregate evaluation numbers.
type Metrics struct {
	// EvidenceRecallAt5 is the macro-average over questions of the fraction of
	// authored gold evidence turns that appear in the first five items.
	EvidenceRecallAt5 float64 `json:"evidence_recall_at_5"`
	// StaleLeakage is sum(stale items) / sum(items) across every classic
	// question. An item counts as stale when the builder marks it stale or when
	// any of its evidence turns come from a superseded transcript revision.
	StaleLeakage float64 `json:"stale_leakage"`
	// InvalidEvidenceRefs is the aggregate of invalid reference occurrences
	// reported by classic and retrieval evaluations. The category fields retain
	// the same counts by evaluation family (and retrieval mode).
	InvalidEvidenceRefs                 int `json:"invalid_evidence_refs"`
	ClassicInvalidEvidenceRefs          int `json:"classic_invalid_evidence_refs"`
	RetrievalInvalidEvidenceRefs        int `json:"retrieval_invalid_evidence_refs"`
	RetrievalLexicalInvalidEvidenceRefs int `json:"retrieval_lexical_invalid_evidence_refs"`
	RetrievalHybridInvalidEvidenceRefs  int `json:"retrieval_hybrid_invalid_evidence_refs"`
	// RelationAssisted counts gold evidence hits whose item is reachable only
	// through a confirmed topic link.
	RelationAssisted int `json:"relation_assisted"`
	// ContextCoverage is the macro-average topic coverage over questions that
	// author gold topics.
	ContextCoverage float64 `json:"context_coverage"`
	LatencyMSAvg    float64 `json:"latency_ms_avg"`
	LatencyMSMax    float64 `json:"latency_ms_max"`
	LatencyMSTotal  float64 `json:"latency_ms_total"`
	// Retrieval latency is tracked separately for each retrieval mode. Values
	// are fractional milliseconds so fast deterministic builds are not rounded
	// down to zero.
	RetrievalLexicalLatencyMSAvg          float64                           `json:"retrieval_lexical_latency_ms_avg"`
	RetrievalLexicalLatencyMSMax          float64                           `json:"retrieval_lexical_latency_ms_max"`
	RetrievalLexicalLatencyMSTotal        float64                           `json:"retrieval_lexical_latency_ms_total"`
	RetrievalHybridLatencyMSAvg           float64                           `json:"retrieval_hybrid_latency_ms_avg"`
	RetrievalHybridLatencyMSMax           float64                           `json:"retrieval_hybrid_latency_ms_max"`
	RetrievalHybridLatencyMSTotal         float64                           `json:"retrieval_hybrid_latency_ms_total"`
	RetrievalLexicalLatencyMSP50          float64                           `json:"retrieval_lexical_latency_ms_p50"`
	RetrievalLexicalLatencyMSP95          float64                           `json:"retrieval_lexical_latency_ms_p95"`
	RetrievalHybridLatencyMSP50           float64                           `json:"retrieval_hybrid_latency_ms_p50"`
	RetrievalHybridLatencyMSP95           float64                           `json:"retrieval_hybrid_latency_ms_p95"`
	RetrievalLexicalMRRAt10               float64                           `json:"retrieval_lexical_mrr_at_10"`
	RetrievalHybridMRRAt10                float64                           `json:"retrieval_hybrid_mrr_at_10"`
	RetrievalLexicalPrecisionAt5          float64                           `json:"retrieval_lexical_precision_at_5"`
	RetrievalHybridPrecisionAt5           float64                           `json:"retrieval_hybrid_precision_at_5"`
	RetrievalRequests                     int                               `json:"retrieval_requests"`
	SemanticQueryEmbedRequests            int                               `json:"semantic_query_embed_requests"`
	SemanticIndexEmbedRequests            int                               `json:"semantic_index_embed_requests"`
	SemanticIndexEmbeddedItems            int                               `json:"semantic_index_embedded_items"`
	SemanticIndexDurationMS               float64                           `json:"semantic_index_duration_ms"`
	SemanticProviderEmbedRequests         int                               `json:"semantic_provider_embed_requests"`
	SemanticProviderEmbedItems            int                               `json:"semantic_provider_embed_items"`
	SemanticProviderEmbedErrors           int                               `json:"semantic_provider_embed_errors"`
	RetrievalRerankFailures               int                               `json:"retrieval_rerank_failures"`
	AdmissionFailures                     int                               `json:"admission_failures"`
	EvidenceAssessmentFailures            int                               `json:"evidence_assessment_failures"`
	EvidenceAssessmentSufficient          int                               `json:"evidence_assessment_sufficient"`
	EvidenceAssessmentInsufficient        int                               `json:"evidence_assessment_insufficient"`
	EvidenceAssessmentUnknown             int                               `json:"evidence_assessment_unknown"`
	EvidenceAssessmentScored              int                               `json:"evidence_assessment_scored"`
	EvidenceAssessmentMatches             int                               `json:"evidence_assessment_matches"`
	EvidenceAssessmentFalseSufficient     int                               `json:"evidence_assessment_false_sufficient"`
	EvidenceAssessmentIncompletePackages  int                               `json:"evidence_assessment_incomplete_packages"`
	EvidenceAssessmentFalseSufficientRate *float64                          `json:"evidence_assessment_false_sufficient_rate,omitempty"`
	EvidenceAssessorConfigured            bool                              `json:"evidence_assessor_configured"`
	RerankCalls                           int                               `json:"rerank_calls"`
	EvidenceAssessmentCalls               int                               `json:"evidence_assessment_calls"`
	RetrievalBuckets                      map[string]RetrievalBucketMetrics `json:"retrieval_buckets,omitempty"`
	// ModelCalls counts actual reranker and assessor interface invocations.
	ModelCalls int `json:"model_calls"`
	// LexicalRecallAt5 is the macro-average recall@5 of the lexical-only pass
	// over the retrieval questions.
	LexicalRecallAt5 float64 `json:"lexical_recall_at_5"`
	// HybridRecallAt5 is the macro-average recall@5 of the hybrid pass over
	// the retrieval questions.
	HybridRecallAt5 float64 `json:"hybrid_recall_at_5"`
	// SemanticAssistedRecall is the macro-average of |gold found in hybrid but
	// not lexical| / |gold| over the retrieval questions.
	SemanticAssistedRecall float64 `json:"semantic_assisted_recall"`
	// UnanswerableQuestions counts distinct unanswerable fixture ids that ran.
	UnanswerableQuestions int `json:"unanswerable_questions"`
	// UnanswerableCleanRate is the fraction of unanswerable evaluations with no returned items.
	UnanswerableCleanRate float64 `json:"unanswerable_clean_rate"`
	// UnanswerableFalsePositiveItems counts returned items from unanswerable evaluations.
	UnanswerableFalsePositiveItems        int `json:"unanswerable_false_positive_items"`
	UnanswerableLexicalFalsePositiveItems int `json:"unanswerable_lexical_false_positive_items"`
	UnanswerableHybridFalsePositiveItems  int `json:"unanswerable_hybrid_false_positive_items"`
	// The per-mode rates count an unanswerable evaluation as a false positive
	// when that mode returns at least one item. Item counts above remain useful
	// for diagnosing how much extra context each mode returned.
	UnanswerableLexicalFalsePositiveRate float64 `json:"unanswerable_lexical_false_positive_rate"`
	UnanswerableHybridFalsePositiveRate  float64 `json:"unanswerable_hybrid_false_positive_rate"`
	// TurnTop1Accuracy checks the first turn item for retrieval questions with an authored top1.
	TurnTop1Accuracy float64 `json:"turn_top1_accuracy"`
	// AmbientLeakage is sum(ambient items/evidence) / sum(returned) across
	// every build of the run. It must stay 0.
	AmbientLeakage float64 `json:"ambient_leakage"`
	// ScopeEscapeCount counts returned items and evidence refs that violate
	// their question's explicit scope. It must stay 0.
	ScopeEscapeCount int `json:"scope_escape_count"`
	// ForgottenLeakage counts returned items or evidence refs that a lifecycle
	// forget removed. It must stay 0.
	ForgottenLeakage int `json:"forgotten_leakage"`
	// StageLatencies reports admission, rerank and assessor latency over the
	// questions that actually invoked each stage.
	StageLatencies StageLatencies `json:"stage_latencies"`
	// AdmissionRequests and AdmissionRequestBytes are the assessor's own
	// request accounting; they are collected only by the offline profile.
	AdmissionRequests          int `json:"admission_requests"`
	AdmissionRequestCandidates int `json:"admission_request_candidates"`
	AdmissionRequestBytes      int `json:"admission_request_bytes"`
	// AdmissionEngineCalls and AdmissionEngineLatencyMSP50/P95 measure the time
	// spent inside decision.Engine.Evaluate, per query, including admission and
	// the final evidence assessment. They are zero without EngineTiming.
	AdmissionEngineCalls        int     `json:"admission_engine_calls"`
	AdmissionEngineLatencyMSP50 float64 `json:"admission_engine_latency_ms_p50"`
	AdmissionEngineLatencyMSP95 float64 `json:"admission_engine_latency_ms_p95"`
	// Projection carries the projection-pass metrics.
	Projection ProjectionMetrics `json:"projection"`
}

// StageLatency is one latency distribution. N is the denominator.
type StageLatency struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	N   int     `json:"n"`
}

// StageLatencies reports the per-stage latency distributions of one run.
type StageLatencies struct {
	Admission StageLatency `json:"admission"`
	Rerank    StageLatency `json:"rerank"`
	Assessor  StageLatency `json:"assessor"`
}

// RetrievalBucketMetrics reports independently auditable per-split, per-mode,
// per-bucket denominators and quality/latency outcomes.
type RetrievalBucketMetrics struct {
	Questions            int     `json:"questions"`
	AnswerableQuestions  int     `json:"answerable_questions"`
	NoEvidenceQuestions  int     `json:"no_evidence_questions"`
	RecallAt5            float64 `json:"recall_at_5"`
	MRRAt10              float64 `json:"mrr_at_10"`
	PrecisionAt5         float64 `json:"precision_at_5"`
	FalsePositiveQueries int     `json:"false_positive_queries"`
	FalsePositiveRate    float64 `json:"false_positive_rate"`
	LatencyMSP50         float64 `json:"latency_ms_p50"`
	LatencyMSP95         float64 `json:"latency_ms_p95"`
	StaleItems           int     `json:"stale_items"`
	AmbientItems         int     `json:"ambient_items"`
	ScopeEscapes         int     `json:"scope_escapes"`
}

// ProjectionMetrics scores the projection pass. Ran reports whether the pass
// executed at all (a disabled pass leaves the other fields at their zero value
// rather than claiming the projection is nondeterministic). The honesty
// metrics are fractions in [0,1] where 1 means the projection behaved;
// Deterministic reports two identical builds.
type ProjectionMetrics struct {
	Ran                  bool    `json:"ran"`
	EvidenceValid        float64 `json:"evidence_valid"`
	StaleNotCurrent      float64 `json:"stale_not_current"`
	SupersededNotCurrent float64 `json:"superseded_not_current"`
	ConflictingHonest    float64 `json:"conflicting_honest"`
	Deterministic        bool    `json:"deterministic"`
	Objects              int     `json:"objects"`
	Conflicts            int     `json:"conflicts"`
	Unprojected          int     `json:"unprojected"`
}

// QuestionResult is one question's evaluation.
type QuestionResult struct {
	ID                     string   `json:"id"`
	GroupID                string   `json:"group_id,omitempty"`
	Split                  string   `json:"split,omitempty"`
	Bucket                 string   `json:"bucket,omitempty"`
	Purpose                string   `json:"purpose"`
	Query                  string   `json:"query"`
	Mode                   string   `json:"mode,omitempty"`
	Hits                   int      `json:"hits"`
	Unanswerable           bool     `json:"unanswerable"`
	ReturnedItems          int      `json:"returned_items"`
	TurnTop1Hit            *bool    `json:"turn_top1_hit,omitempty"`
	GoldEvidenceCount      int      `json:"gold_evidence_count"`
	GoldEvidenceFound      int      `json:"gold_evidence_found"`
	FinalGoldEvidenceFound int      `json:"final_gold_evidence_found"`
	RecallAt5              float64  `json:"recall_at_5"`
	StaleLeakage           float64  `json:"stale_leakage"`
	StaleItems             int      `json:"stale_items"`
	RelationAssisted       int      `json:"relation_assisted"`
	AmbientItems           int      `json:"ambient_items"`
	ScopeEscapes           int      `json:"scope_escapes"`
	ContextCoverage        *float64 `json:"context_coverage,omitempty"`
	LatencyMS              float64  `json:"latency_ms"`
	ReciprocalRank         float64  `json:"reciprocal_rank_at_10"`
	PrecisionAt5           float64  `json:"precision_at_5"`
	Rank                   int      `json:"rank_at_10,omitempty"`
	ExpectStaleExcluded    bool     `json:"expect_stale_excluded"`
	SufficiencyStatus      string   `json:"sufficiency_status,omitempty"`
	ExpectedSufficiency    string   `json:"expected_sufficiency,omitempty"`
	EvidenceCompleteness   string   `json:"evidence_completeness,omitempty"`
	RerankCalls            int      `json:"rerank_calls"`
	AssessorCalls          int      `json:"assessor_calls"`
	AssessmentFailed       bool     `json:"assessment_failed"`
	RerankFailed           bool     `json:"rerank_failed"`
	ModelCalls             int      `json:"model_calls"`
	// ForgottenLeakage counts returned items/refs removed by the lifecycle
	// forget. It must stay 0.
	ForgottenLeakage int `json:"forgotten_leakage"`
	// AdmissionFailed reports a v3 gate failure for this question.
	AdmissionFailed bool `json:"admission_failed,omitempty"`
	// ExpectForgottenExcluded marks a question whose authored gold refs may
	// point at lifecycle-forgotten turns.
	ExpectForgottenExcluded bool `json:"expect_forgotten_excluded,omitempty"`
	// RecallEligible reports whether at least one gold ref survives the
	// lifecycle forget, so recall/MRR denominators stay measurable.
	RecallEligible bool `json:"recall_eligible"`
	// DegradeReason and Gaps expose why a package degraded so calibration
	// failures are diagnosable from the report alone.
	DegradeReason string             `json:"degrade_reason,omitempty"`
	Gaps          []contextbuild.Gap `json:"gaps,omitempty"`
	// Stage latencies measured for this question; 0 when the stage did not run.
	AdmissionLatencyMS float64 `json:"admission_latency_ms,omitempty"`
	RerankLatencyMS    float64 `json:"rerank_latency_ms,omitempty"`
	AssessorLatencyMS  float64 `json:"assessor_latency_ms,omitempty"`
	// AdmissionEngineCalls and AdmissionEngineLatencyMS are the assessor
	// engine's own work for this query. Both are reported only by a profile run.
	AdmissionEngineCalls     int     `json:"admission_engine_calls,omitempty"`
	AdmissionEngineLatencyMS float64 `json:"admission_engine_latency_ms,omitempty"`
}

// Run ingests the corpus, drives the pipeline to completion, applies curated
// links, evaluates every question and returns the report.
func Run(ctx context.Context, opts Options) (Report, error) {
	if opts.DBPath == "" {
		return Report{}, errors.New("eval: db path is required")
	}
	corpus, err := LoadCorpus(opts.CorpusPath)
	if err != nil {
		return Report{}, err
	}
	if err := resetDatabase(opts.DBPath); err != nil {
		return Report{}, err
	}
	store, err := memory.Open(opts.DBPath)
	if err != nil {
		return Report{}, fmt.Errorf("open store: %w", err)
	}
	defer store.Close()
	db := store.DB()

	if err := ingestCorpus(ctx, store, corpus); err != nil {
		return Report{}, err
	}
	if err := drainPipeline(ctx, db, store); err != nil {
		return Report{}, err
	}
	linkFixtures, err := LoadLinks(opts.LinksPath)
	if err != nil {
		return Report{}, err
	}
	applied, err := applyLinks(ctx, db, linkFixtures, time.Now())
	if err != nil {
		return Report{}, err
	}
	forbidden := map[string]bool{}
	forgottenTurnRefs := map[string]string{}
	if opts.LifecyclePath != "" {
		lifecycle, err := loadLifecycle(opts.LifecyclePath)
		if err != nil {
			return Report{}, err
		}
		for _, ref := range lifecycle.Sources {
			turnID, err := resolveTurnRef(ctx, db, ref.TurnRef)
			if err != nil {
				return Report{}, fmt.Errorf("lifecycle source %s: %w", ref.TurnRef, err)
			}
			// CommitForget requires the state hash from a fresh preview; the
			// frozen lifecycle fixture cannot carry one because it is bound to
			// the temporary evaluation database.
			preview, err := store.PreviewForget(ctx, memory.ForgetRequest{Scope: "turn", TurnID: turnID})
			if err != nil {
				return Report{}, fmt.Errorf("lifecycle preview %s: %w", ref.TurnRef, err)
			}
			forgetReq := preview.Request
			forgetReq.ExpectedState = preview.ExpectedState
			if _, err := store.CommitForget(ctx, forgetReq); err != nil {
				return Report{}, fmt.Errorf("lifecycle forget %s: %w", ref.TurnRef, err)
			}
			forbidden[turnID] = true
			forgottenTurnRefs[turnRefKey(ref.TurnRef)] = turnID
		}
	}

	questions, err := LoadQuestions(ctx, db, opts.QuestionsPath)
	if err != nil {
		return Report{}, err
	}
	maxItems := opts.MaxItems
	if maxItems <= 0 {
		maxItems = 8
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 16000
	}
	report := Report{
		CorpusSegments: corpus.SegmentCount(),
		Conversations:  len(corpus.Conversations),
		Questions:      len(questions),
		Links:          applied,
	}
	report.Metrics.EvidenceAssessorConfigured = opts.Assessor != nil
	if report.Links == nil {
		report.Links = []AppliedLink{}
	}
	staleTurns, err := staleTurnSet(ctx, db)
	if err != nil {
		return Report{}, err
	}
	knownTurns, err := knownTurnSet(ctx, db)
	if err != nil {
		return Report{}, err
	}
	noteEvidence, err := loadNoteEvidence(ctx, db)
	if err != nil {
		return Report{}, err
	}

	// Semantic backend for the hybrid pass. The default is the offline hashing
	// embedder; LexicalOnly skips indexing and the hybrid pass entirely, so an
	// injected provider is ignored rather than half-wired.
	// The projection fixture is seeded first (through the real write paths) so
	// its notes are part of the same current state the retrieval passes see.
	projectionFixture, err := loadProjectionFixture(opts.ProjectionPath)
	if err != nil {
		return Report{}, err
	}
	if projectionFixture != nil {
		if err := seedProjectionFixture(ctx, db, store, projectionFixture); err != nil {
			return Report{}, err
		}
	}
	provider := opts.SemanticProvider
	if opts.LexicalOnly {
		provider = nil
	} else if provider == nil && !opts.SemanticProviderConfigured {
		provider = semantic.NewHashProvider(semantic.DefaultHashDims)
	}
	var providerAccounting *accountingProvider
	var retriever semantic.SemanticRetriever
	if provider != nil {
		providerAccounting = &accountingProvider{inner: provider}
		provider = providerAccounting
		indexer := &semantic.Indexer{DB: db, Provider: provider}
		indexStarted := time.Now()
		indexReport, err := indexer.IndexAll(ctx)
		report.Metrics.SemanticIndexDurationMS = float64(time.Since(indexStarted)) / float64(time.Millisecond)
		report.Metrics.SemanticIndexEmbedRequests = indexReport.EmbedRequests
		report.Metrics.SemanticIndexEmbeddedItems = indexReport.EmbeddedItems
		if err != nil {
			return Report{}, fmt.Errorf("semantic index: %w", err)
		}
		retriever = &semantic.SQLiteRetriever{DB: db, Provider: provider, MinimumSimilarity: opts.MinimumSimilarity}
	}
	retrievalQuestions, err := LoadRetrievalQuestions(ctx, db, opts.RetrievalPath, forgottenTurnRefs)
	if err != nil {
		return Report{}, err
	}
	report.RetrievalQuestions = len(retrievalQuestions)
	retrievalVersion := opts.RetrievalVersion
	if retrievalVersion == "" {
		retrievalVersion = "v1"
	}
	var reranker *countingReranker
	if configured := decisionRerankerForVersion(opts.Reranker, retrievalVersion); configured != nil {
		reranker = &countingReranker{inner: configured}
	}
	var assessor *countingAssessor
	if opts.Assessor != nil {
		assessor = &countingAssessor{inner: opts.Assessor}
	}

	ambientTurns, err := ambientTurnSet(ctx, db)
	if err != nil {
		return Report{}, err
	}
	ambientNotes, err := ambientNoteSet(ctx, db)
	if err != nil {
		return Report{}, err
	}
	trackAmbient := func(pkg contextbuild.Package) (ambient, total int) {
		for _, item := range pkg.Items {
			total++
			if isAmbientItem(item, noteEvidence, ambientTurns, ambientNotes) {
				ambient++
			}
			// A turn item IS its own evidence, so only notes contribute a
			// separate evidence set; counting turns twice would inflate the
			// denominator and understate the ratio.
			if item.Kind == "turn" {
				continue
			}
			for _, ev := range evidenceIDs(item, noteEvidence) {
				total++
				if ambientTurns[ev] {
					ambient++
				}
			}
		}
		for _, ref := range pkg.Evidence {
			total++
			if ambientTurns[ref.TurnID] {
				ambient++
			}
		}
		return ambient, total
	}

	report.PerQuestion = make([]QuestionResult, 0, len(questions))
	totalItems, totalStale := 0, 0
	recallSum, recallQuestions := 0.0, 0
	coverageSum, coverageQuestions := 0.0, 0
	ambientHitsTotal, ambientReturnedTotal := 0, 0
	var latencyTotal, latencyMax float64
	for _, q := range questions {
		started := time.Now()
		// The classic pass keeps the pre-hybrid behavior exactly: lexical mode,
		// raw evidence windows on. Hybrid retrieval is measured separately
		// over the retrieval questions.
		pkg, err := contextbuild.Build(ctx, contextbuild.Deps{Store: store, DB: db, Semantic: retriever}, contextbuild.Request{
			Purpose:            q.Purpose,
			Query:              q.Query,
			MaxItems:           maxItems,
			MaxBytes:           maxBytes,
			IncludeRawEvidence: true,
			Mode:               contextbuild.ModeLexical,
		})
		latency := float64(time.Since(started)) / float64(time.Millisecond)
		if err != nil {
			return Report{}, fmt.Errorf("question %q: build: %w", q.ID, err)
		}
		evaluated := evaluateQuestion(q, pkg, staleTurns, knownTurns, noteEvidence)
		ambient, returned := trackAmbient(pkg)
		ambientHitsTotal += ambient
		ambientReturnedTotal += returned
		res := QuestionResult{
			ID:                  q.ID,
			Purpose:             q.Purpose,
			Query:               q.Query,
			Mode:                contextbuild.ModeLexical,
			Hits:                evaluated.hits,
			Unanswerable:        q.Unanswerable,
			ReturnedItems:       evaluated.hits,
			GoldEvidenceCount:   len(q.GoldEvidenceTurnIDs),
			GoldEvidenceFound:   evaluated.goldFound,
			RecallAt5:           evaluated.recall,
			StaleLeakage:        evaluated.staleLeakage,
			RelationAssisted:    evaluated.relationAssisted,
			AmbientItems:        ambient,
			ContextCoverage:     evaluated.coverage,
			LatencyMS:           latency,
			ExpectStaleExcluded: q.ExpectStaleExcluded,
		}
		if !q.Unanswerable {
			recallSum += res.RecallAt5
			recallQuestions++
		}
		report.PerQuestion = append(report.PerQuestion, res)

		totalItems += res.Hits
		totalStale += evaluated.staleItems
		report.Metrics.InvalidEvidenceRefs += evaluated.invalidRefs
		report.Metrics.ClassicInvalidEvidenceRefs += evaluated.invalidRefs
		report.Metrics.RelationAssisted += res.RelationAssisted
		if res.ContextCoverage != nil {
			coverageSum += *res.ContextCoverage
			coverageQuestions++
		}
		latencyTotal += latency
		if latency > latencyMax {
			latencyMax = latency
		}
	}
	if recallQuestions > 0 {
		report.Metrics.EvidenceRecallAt5 = recallSum / float64(recallQuestions)
	}
	if totalItems > 0 {
		report.Metrics.StaleLeakage = float64(totalStale) / float64(totalItems)
	}
	if coverageQuestions > 0 {
		report.Metrics.ContextCoverage = coverageSum / float64(coverageQuestions)
	}
	report.Metrics.LatencyMSTotal = latencyTotal
	report.Metrics.LatencyMSMax = latencyMax
	if len(questions) > 0 {
		report.Metrics.LatencyMSAvg = float64(latencyTotal) / float64(len(questions))
	}

	// Retrieval pass: every retrieval question runs twice, once lexical-only
	// and once hybrid, so the semantic branch is measured against the same
	// deterministic lexical baseline.
	lexicalRecallSum, hybridRecallSum, assistedSum := 0.0, 0.0, 0.0
	lexicalRecallQuestions, hybridRecallQuestions, assistedQuestions := 0, 0, 0
	top1Hits, top1Questions := 0, 0
	var lexicalLatencyTotal, lexicalLatencyMax float64
	var hybridLatencyTotal, hybridLatencyMax float64
	var lexicalMrrTotal, hybridMrrTotal float64
	lexicalMrrCount, hybridMrrCount := 0, 0
	var lexicalPrecisionTotal, hybridPrecisionTotal float64
	lexicalPrecisionCount, hybridPrecisionCount := 0, 0
	var lexicalLatencies, hybridLatencies []float64
	lexicalLatencyQuestions, hybridLatencyQuestions := 0, 0
	startMemo := map[string]*time.Time{}
	for _, q := range retrievalQuestions {
		modes := []struct {
			mode     string
			semantic semantic.SemanticRetriever
		}{{contextbuild.ModeLexical, retriever}}
		if !opts.LexicalOnly {
			modes = append(modes, struct {
				mode     string
				semantic semantic.SemanticRetriever
			}{"hybrid", retriever})
		}
		asQuestion := Question{
			ID:                  q.ID,
			Query:               q.Query,
			Purpose:             q.Purpose,
			Notes:               q.Notes,
			GoldEvidenceTurnIDs: q.GoldEvidenceTurnIDs,
			GoldTopicIDs:        q.GoldTopicIDs,
			Unanswerable:        q.Unanswerable,
			GoldTop1TurnID:      q.GoldTop1TurnID,
			ExpectStaleExcluded: q.ExpectStaleExcluded,
		}
		var lexicalFound, hybridFound map[string]bool
		for _, m := range modes {
			report.Metrics.RetrievalRequests++
			beforeRerankCalls, beforeAssessorCalls := 0, 0
			rerankBeforeLatency, assessorBeforeLatency := time.Duration(0), time.Duration(0)
			if reranker != nil {
				beforeRerankCalls = reranker.calls
				rerankBeforeLatency = reranker.latency
			}
			if assessor != nil {
				beforeAssessorCalls = assessor.calls
				assessorBeforeLatency = assessor.latency
			}
			if opts.EngineTiming != nil {
				opts.EngineTiming.Reset()
			}
			started := time.Now()
			deps := contextbuild.Deps{Store: store, DB: db, Semantic: m.semantic}
			if reranker != nil {
				deps.Reranker = reranker
			}
			if (retrievalVersion == "v2" || retrievalVersion == "v3") && assessor != nil {
				deps.Assessor = assessor
			}
			if retrievalVersion == "v3" {
				deps.CandidateAssessor = opts.CandidateAssessor
				deps.AdmissionPolicy = opts.AdmissionPolicy
				deps.AllowCalibrationPolicy = opts.AllowCalibrationPolicy
			}
			pkg, err := contextbuild.Build(ctx, deps, contextbuild.Request{
				Purpose:              q.Purpose,
				Query:                q.Query,
				ConversationID:       q.ScopeConversationID,
				TopicIDs:             topicScope(q.ScopeTopicID),
				StartedAfter:         q.ScopeStartedAfter,
				StartedBefore:        q.ScopeStartedBefore,
				MaxItems:             maxItems,
				MaxBytes:             maxBytes,
				Mode:                 m.mode,
				Fusion:               opts.Fusion,
				RetrievalVersion:     retrievalVersion,
				RerankCandidateLimit: opts.RerankCandidateLimit,
			})
			latency := float64(time.Since(started)) / float64(time.Millisecond)
			engineCalls, engineTotal := 0, time.Duration(0)
			if opts.EngineTiming != nil {
				engineCalls, engineTotal = opts.EngineTiming.Snapshot()
			}
			if err != nil {
				return Report{}, fmt.Errorf("retrieval question %q (%s): build: %w", q.ID, m.mode, err)
			}
			if pkg.Sufficiency != nil {
				switch pkg.Sufficiency.Status {
				case "sufficient":
					report.Metrics.EvidenceAssessmentSufficient++
				case "insufficient":
					report.Metrics.EvidenceAssessmentInsufficient++
				case "unknown":
					report.Metrics.EvidenceAssessmentUnknown++
				}
				for _, gap := range pkg.Gaps {
					if gap.Kind == "evidence_assessment_failed" {
						report.Metrics.EvidenceAssessmentFailures++
					}
				}
			}
			assessmentStatus := ""
			if pkg.Sufficiency != nil {
				assessmentStatus = pkg.Sufficiency.Status
			}
			rerankFailed := hasGap(pkg.Gaps, "rerank_failed") || (retrievalVersion == "v1" && strings.Contains(pkg.DegradeReason, "decision rerank failed"))
			if rerankFailed {
				report.Metrics.RetrievalRerankFailures++
			}
			admissionFailed := retrievalVersion == "v3" && (hasGap(pkg.Gaps, "admission_failed") || hasGap(pkg.Gaps, "admission_unavailable"))
			if admissionFailed {
				report.Metrics.AdmissionFailures++
			}
			rerankCalls := 0
			assessorCalls := 0
			if reranker != nil {
				rerankCalls = reranker.calls - beforeRerankCalls
			}
			if assessor != nil {
				assessorCalls = assessor.calls - beforeAssessorCalls
			}
			report.Metrics.RerankCalls += rerankCalls
			report.Metrics.EvidenceAssessmentCalls += assessorCalls
			report.Metrics.ModelCalls += rerankCalls + assessorCalls
			evaluated := evaluateQuestion(asQuestion, pkg, staleTurns, knownTurns, noteEvidence)
			finalGoldEvidenceFound := finalGoldEvidenceFoundCount(asQuestion, pkg)
			expectedSufficiency := "insufficient"
			if !q.Unanswerable && finalGoldEvidenceFound == len(q.GoldEvidenceTurnIDs) {
				expectedSufficiency = "sufficient"
			}
			if q.ExpectedSufficiency != "" {
				expectedSufficiency = q.ExpectedSufficiency
			}
			// The package decides the sufficiency accounting, not the authored
			// label: an authored "sufficient" question that dropped a required
			// ref is judged by its final coverage. Explicit "insufficient"
			// labels are retained, and the v2 legacy "unknown" label is
			// retained but never counted as a match. The reported row label
			// stays the authored one so report/fixture agreement is checkable.
			assessedSufficiency := "insufficient"
			if !q.Unanswerable && len(q.GoldEvidenceTurnIDs) > 0 &&
				finalGoldEvidenceFound == len(q.GoldEvidenceTurnIDs) {
				assessedSufficiency = "sufficient"
			}
			if q.ExpectedSufficiency == "insufficient" || q.ExpectedSufficiency == "unknown" {
				assessedSufficiency = q.ExpectedSufficiency
			}
			forgottenLeak := 0
			for _, item := range pkg.Items {
				if forbidden[item.ID] {
					forgottenLeak++
				}
			}
			for _, ref := range pkg.Evidence {
				if forbidden[ref.TurnID] {
					forgottenLeak++
				}
			}
			report.Metrics.ForgottenLeakage += forgottenLeak
			admissionLatency := 0.0
			if pkg.Trace.Admission != nil {
				admissionLatency = pkg.Trace.Admission.LatencyMS
			}
			rerankLatency := 0.0
			if reranker != nil {
				rerankLatency = float64(reranker.latency-time.Duration(rerankBeforeLatency)) / float64(time.Millisecond)
			}
			assessorLatency := 0.0
			if assessor != nil {
				assessorLatency = float64(assessor.latency-time.Duration(assessorBeforeLatency)) / float64(time.Millisecond)
			}
			if pkg.Sufficiency != nil && assessorCalls > 0 {
				report.Metrics.EvidenceAssessmentScored++
				if assessedSufficiency == "insufficient" {
					report.Metrics.EvidenceAssessmentIncompletePackages++
				}
				if pkg.Sufficiency.Status == assessedSufficiency && assessedSufficiency != "unknown" {
					report.Metrics.EvidenceAssessmentMatches++
				}
				if pkg.Sufficiency.Status == "sufficient" && assessedSufficiency == "insufficient" {
					report.Metrics.EvidenceAssessmentFalseSufficient++
				}
			}
			rank := reciprocalRankAt10(q.GoldEvidenceTurnIDs, pkg, noteEvidence)
			report.Metrics.InvalidEvidenceRefs += evaluated.invalidRefs
			report.Metrics.RetrievalInvalidEvidenceRefs += evaluated.invalidRefs
			switch m.mode {
			case contextbuild.ModeLexical:
				report.Metrics.RetrievalLexicalInvalidEvidenceRefs += evaluated.invalidRefs
			default:
				report.Metrics.RetrievalHybridInvalidEvidenceRefs += evaluated.invalidRefs
			}
			ambient, returned := trackAmbient(pkg)
			ambientHitsTotal += ambient
			ambientReturnedTotal += returned
			escapes, err := countScopeEscapes(ctx, store, q, pkg, startMemo)
			if err != nil {
				return Report{}, err
			}
			report.Metrics.ScopeEscapeCount += escapes
			top1Hit := (*bool)(nil)
			if !q.Unanswerable {
				top1Hit = firstTurnTop1Hit(q.GoldTop1TurnID, pkg, noteEvidence)
			}
			report.PerQuestion = append(report.PerQuestion, QuestionResult{
				ID:                       q.ID,
				GroupID:                  q.GroupID,
				Split:                    q.Split,
				Bucket:                   q.Bucket,
				Purpose:                  q.Purpose,
				Query:                    q.Query,
				Mode:                     m.mode,
				Hits:                     evaluated.hits,
				Unanswerable:             q.Unanswerable,
				ReturnedItems:            evaluated.hits,
				TurnTop1Hit:              top1Hit,
				GoldEvidenceCount:        len(q.GoldEvidenceTurnIDs),
				GoldEvidenceFound:        evaluated.goldFound,
				FinalGoldEvidenceFound:   finalGoldEvidenceFound,
				RecallAt5:                evaluated.recall,
				StaleLeakage:             evaluated.staleLeakage,
				StaleItems:               evaluated.staleItems,
				RelationAssisted:         evaluated.relationAssisted,
				AmbientItems:             ambient,
				ScopeEscapes:             escapes,
				LatencyMS:                latency,
				ReciprocalRank:           rank.Value,
				PrecisionAt5:             evaluated.precisionAt5,
				Rank:                     rank.Rank,
				ExpectStaleExcluded:      q.ExpectStaleExcluded,
				SufficiencyStatus:        assessmentStatus,
				ExpectedSufficiency:      expectedSufficiency,
				EvidenceCompleteness:     q.EvidenceCompleteness,
				RerankCalls:              rerankCalls,
				AssessorCalls:            assessorCalls,
				AssessmentFailed:         hasGap(pkg.Gaps, "evidence_assessment_failed"),
				RerankFailed:             rerankFailed,
				ModelCalls:               rerankCalls + assessorCalls,
				ForgottenLeakage:         forgottenLeak,
				AdmissionFailed:          admissionFailed,
				ExpectForgottenExcluded:  q.ExpectForgottenExcluded,
				RecallEligible:           retrievalPositive(q, forbidden),
				DegradeReason:            pkg.DegradeReason,
				Gaps:                     pkg.Gaps,
				AdmissionLatencyMS:       admissionLatency,
				RerankLatencyMS:          rerankLatency,
				AssessorLatencyMS:        assessorLatency,
				AdmissionEngineCalls:     engineCalls,
				AdmissionEngineLatencyMS: float64(engineTotal) / float64(time.Millisecond),
			})
			found := foundGoldSet(asQuestion, pkg, noteEvidence)
			switch m.mode {
			case contextbuild.ModeLexical:
				if retrievalPositive(q, forbidden) {
					lexicalRecallSum += evaluated.recall
					lexicalRecallQuestions++
				}
				lexicalLatencyTotal += latency
				lexicalLatencies = append(lexicalLatencies, latency)
				if retrievalPositive(q, forbidden) {
					lexicalMrrTotal += rank.Value
					lexicalMrrCount++
					lexicalPrecisionTotal += evaluated.precisionAt5
					lexicalPrecisionCount++
				}
				lexicalLatencyQuestions++
				if latency > lexicalLatencyMax {
					lexicalLatencyMax = latency
				}
				lexicalFound = found
			default:
				if retrievalPositive(q, forbidden) {
					hybridRecallSum += evaluated.recall
					hybridRecallQuestions++
				}
				hybridLatencyTotal += latency
				hybridLatencies = append(hybridLatencies, latency)
				if retrievalPositive(q, forbidden) {
					hybridMrrTotal += rank.Value
					hybridMrrCount++
					hybridPrecisionTotal += evaluated.precisionAt5
					hybridPrecisionCount++
				}
				hybridLatencyQuestions++
				if latency > hybridLatencyMax {
					hybridLatencyMax = latency
				}
				hybridFound = found
			}
			if retrievalPositive(q, forbidden) && q.GoldTop1TurnID != "" && ((opts.LexicalOnly && m.mode == contextbuild.ModeLexical) || (!opts.LexicalOnly && (m.mode == contextbuild.ModeHybrid || m.mode == "hybrid"))) {
				top1Questions++
				if top1Hit != nil && *top1Hit {
					top1Hits++
				}
			}
		}
		if retrievalPositive(q, forbidden) {
			if n := len(q.GoldEvidenceTurnIDs); n > 0 && hybridFound != nil {
				assisted := 0
				for _, gold := range q.GoldEvidenceTurnIDs {
					if hybridFound[gold] && !lexicalFound[gold] {
						assisted++
					}
				}
				assistedSum += float64(assisted) / float64(n)
				assistedQuestions++
			}
		}
	}
	if lexicalRecallQuestions > 0 {
		report.Metrics.LexicalRecallAt5 = lexicalRecallSum / float64(lexicalRecallQuestions)
	}
	if hybridRecallQuestions > 0 {
		report.Metrics.HybridRecallAt5 = hybridRecallSum / float64(hybridRecallQuestions)
	}
	if assistedQuestions > 0 {
		report.Metrics.SemanticAssistedRecall = assistedSum / float64(assistedQuestions)
	}
	if top1Questions > 0 {
		report.Metrics.TurnTop1Accuracy = float64(top1Hits) / float64(top1Questions)
	}
	if lexicalLatencyQuestions > 0 {
		report.Metrics.RetrievalLexicalLatencyMSTotal = lexicalLatencyTotal
		report.Metrics.RetrievalLexicalLatencyMSMax = lexicalLatencyMax
		report.Metrics.RetrievalLexicalLatencyMSAvg = lexicalLatencyTotal / float64(lexicalLatencyQuestions)
		report.Metrics.RetrievalLexicalLatencyMSP50 = percentile(lexicalLatencies, .50)
		report.Metrics.RetrievalLexicalLatencyMSP95 = percentile(lexicalLatencies, .95)
	}
	if hybridLatencyQuestions > 0 {
		report.Metrics.RetrievalHybridLatencyMSTotal = hybridLatencyTotal
		report.Metrics.RetrievalHybridLatencyMSMax = hybridLatencyMax
		report.Metrics.RetrievalHybridLatencyMSAvg = hybridLatencyTotal / float64(hybridLatencyQuestions)
		report.Metrics.RetrievalHybridLatencyMSP50 = percentile(hybridLatencies, .50)
		report.Metrics.RetrievalHybridLatencyMSP95 = percentile(hybridLatencies, .95)
	}
	if lexicalMrrCount > 0 {
		report.Metrics.RetrievalLexicalMRRAt10 = lexicalMrrTotal / float64(lexicalMrrCount)
	}
	if hybridMrrCount > 0 {
		report.Metrics.RetrievalHybridMRRAt10 = hybridMrrTotal / float64(hybridMrrCount)
	}
	if lexicalPrecisionCount > 0 {
		report.Metrics.RetrievalLexicalPrecisionAt5 = lexicalPrecisionTotal / float64(lexicalPrecisionCount)
	}
	if hybridPrecisionCount > 0 {
		report.Metrics.RetrievalHybridPrecisionAt5 = hybridPrecisionTotal / float64(hybridPrecisionCount)
	}
	calcRetrievalBuckets(&report)
	report.Metrics.StageLatencies = stageLatencies(report.PerQuestion)
	// The admission engine p50/p95 is taken over every ModeHybrid row: a
	// question that never reached the assessor engine contributes a 0, so a
	// sparse engine load cannot hide behind a percentile over busy rows only.
	// The total engine call count is reported separately from the same rows.
	engineValues := []float64{}
	for _, row := range report.PerQuestion {
		if row.Mode == "hybrid" {
			engineValues = append(engineValues, row.AdmissionEngineLatencyMS)
		}
		report.Metrics.AdmissionEngineCalls += row.AdmissionEngineCalls
	}
	report.Metrics.AdmissionEngineLatencyMSP50 = percentile(engineValues, .50)
	report.Metrics.AdmissionEngineLatencyMSP95 = percentile(engineValues, .95)
	if opts.AdmissionStats != nil {
		report.Metrics.AdmissionRequests = opts.AdmissionStats.Requests
		report.Metrics.AdmissionRequestCandidates = opts.AdmissionStats.Candidates
		report.Metrics.AdmissionRequestBytes = opts.AdmissionStats.Bytes
	}
	if ambientReturnedTotal > 0 {
		report.Metrics.AmbientLeakage = float64(ambientHitsTotal) / float64(ambientReturnedTotal)
	}
	unanswerableIDs := map[string]struct{}{}
	unanswerableEvaluations, unanswerableClean := 0, 0
	lexicalUnanswerableEvaluations, lexicalUnanswerableFalsePositives := 0, 0
	hybridUnanswerableEvaluations, hybridUnanswerableFalsePositives := 0, 0
	for _, result := range report.PerQuestion {
		if !result.Unanswerable {
			continue
		}
		unanswerableIDs[result.ID] = struct{}{}
		unanswerableEvaluations++
		if result.ReturnedItems == 0 {
			unanswerableClean++
		}
		report.Metrics.UnanswerableFalsePositiveItems += result.ReturnedItems
		switch result.Mode {
		case contextbuild.ModeLexical:
			lexicalUnanswerableEvaluations++
			if result.ReturnedItems > 0 {
				lexicalUnanswerableFalsePositives++
			}
			report.Metrics.UnanswerableLexicalFalsePositiveItems += result.ReturnedItems
		case contextbuild.ModeHybrid, "hybrid":
			hybridUnanswerableEvaluations++
			if result.ReturnedItems > 0 {
				hybridUnanswerableFalsePositives++
			}
			report.Metrics.UnanswerableHybridFalsePositiveItems += result.ReturnedItems
		}
	}
	report.Metrics.UnanswerableQuestions = len(unanswerableIDs)
	if unanswerableEvaluations > 0 {
		report.Metrics.UnanswerableCleanRate = float64(unanswerableClean) / float64(unanswerableEvaluations)
	}
	if lexicalUnanswerableEvaluations > 0 {
		report.Metrics.UnanswerableLexicalFalsePositiveRate = float64(lexicalUnanswerableFalsePositives) / float64(lexicalUnanswerableEvaluations)
	}
	if hybridUnanswerableEvaluations > 0 {
		report.Metrics.UnanswerableHybridFalsePositiveRate = float64(hybridUnanswerableFalsePositives) / float64(hybridUnanswerableEvaluations)
	}
	if opts.Assessor != nil && report.Metrics.EvidenceAssessmentIncompletePackages > 0 {
		rate := float64(report.Metrics.EvidenceAssessmentFalseSufficient) / float64(report.Metrics.EvidenceAssessmentIncompletePackages)
		report.Metrics.EvidenceAssessmentFalseSufficientRate = &rate
	}

	// Projection pass: score the read-time projection against the fixture
	// expectations (notes were seeded before the retrieval passes).
	if projectionFixture != nil {
		metrics, err := runProjectionPass(ctx, db, store, projectionFixture)
		if err != nil {
			return Report{}, err
		}
		report.Metrics.Projection = metrics
	}
	if providerAccounting != nil {
		requests, items, embedErrors := providerAccounting.snapshot()
		report.Metrics.SemanticProviderEmbedRequests = requests
		report.Metrics.SemanticProviderEmbedItems = items
		report.Metrics.SemanticProviderEmbedErrors = embedErrors
		report.Metrics.SemanticQueryEmbedRequests = requests - report.Metrics.SemanticIndexEmbedRequests
	}
	return report, nil
}

type rankedHit struct {
	Rank  int
	Value float64
}

func reciprocalRankAt10(goldIDs []string, pkg contextbuild.Package, noteEvidence map[string][]string) rankedHit {
	if len(goldIDs) == 0 {
		return rankedHit{}
	}
	gold := make(map[string]bool, len(goldIDs))
	for _, id := range goldIDs {
		gold[id] = true
	}
	items := pkg.Items
	if len(items) > 10 {
		items = items[:10]
	}
	for i, item := range items {
		for _, id := range evidenceIDs(item, noteEvidence) {
			if gold[id] {
				return rankedHit{Rank: i + 1, Value: 1 / float64(i+1)}
			}
		}
	}
	return rankedHit{}
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	idx := int(float64(len(sorted))*p+.999999) - 1 // nearest-rank percentile
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func calcRetrievalBuckets(report *Report) {
	type aggregate struct {
		metric                   RetrievalBucketMetrics
		recall, mrr, precision   float64
		latency                  []float64
		falseQueries, negQueries int
	}
	aggs := map[string]*aggregate{}
	for _, result := range report.PerQuestion {
		if result.Mode == "" || result.Split == "" || result.Bucket == "" {
			continue
		}
		key := result.Split + "/" + result.Mode + "/" + result.Bucket
		a := aggs[key]
		if a == nil {
			a = &aggregate{}
			aggs[key] = a
		}
		a.metric.Questions++
		a.metric.StaleItems += result.StaleItems
		a.metric.AmbientItems += result.AmbientItems
		a.metric.ScopeEscapes += result.ScopeEscapes
		a.latency = append(a.latency, result.LatencyMS)
		if result.Unanswerable {
			a.metric.NoEvidenceQuestions++
			a.negQueries++
			if result.ReturnedItems > 0 {
				a.falseQueries++
			}
		} else {
			a.metric.AnswerableQuestions++
			a.recall += result.RecallAt5
			a.mrr += result.ReciprocalRank
			a.precision += result.PrecisionAt5
		}
	}
	report.Metrics.RetrievalBuckets = map[string]RetrievalBucketMetrics{}
	for key, a := range aggs {
		if a.metric.AnswerableQuestions > 0 {
			a.metric.RecallAt5 = a.recall / float64(a.metric.AnswerableQuestions)
			a.metric.MRRAt10 = a.mrr / float64(a.metric.AnswerableQuestions)
			a.metric.PrecisionAt5 = a.precision / float64(a.metric.AnswerableQuestions)
		}
		a.metric.FalsePositiveQueries = a.falseQueries
		if a.negQueries > 0 {
			a.metric.FalsePositiveRate = float64(a.falseQueries) / float64(a.negQueries)
		}
		a.metric.LatencyMSP50 = percentile(a.latency, .50)
		a.metric.LatencyMSP95 = percentile(a.latency, .95)
		report.Metrics.RetrievalBuckets[key] = a.metric
	}
}

// topicScope wraps an optional pinned topic id into the request shape.
func topicScope(topicID string) []string {
	if topicID == "" {
		return nil
	}
	return []string{topicID}
}

// foundGoldSet returns the gold evidence ids present in the first five items
// of the package.
func foundGoldSet(q Question, pkg contextbuild.Package, noteEvidence map[string][]string) map[string]bool {
	first := pkg.Items
	if len(first) > 5 {
		first = first[:5]
	}
	found := map[string]bool{}
	for _, item := range first {
		for _, id := range evidenceIDs(item, noteEvidence) {
			found[id] = true
		}
	}
	return found
}

// allGoldEvidencePresent checks whether the complete final item package carries
// every authored required evidence ref. Recall@5 intentionally remains limited
// to the first five items; sufficiency follows the full, budgeted package.
func allGoldEvidencePresent(q Question, pkg contextbuild.Package) bool {
	return len(q.GoldEvidenceTurnIDs) > 0 && finalGoldEvidenceFoundCount(q, pkg) == len(q.GoldEvidenceTurnIDs)
}

func finalGoldEvidenceFoundCount(q Question, pkg contextbuild.Package) int {
	found := map[string]bool{}
	for _, ref := range pkg.Evidence {
		if ref.TurnID != "" {
			found[ref.TurnID] = true
		}
	}
	for _, item := range pkg.Items {
		if item.Kind != "turn" || item.Content == "" {
			continue
		}
		id := item.ID
		if id == "" {
			id = item.TurnID
		}
		if id != "" {
			found[id] = true
		}
	}
	count := 0
	for _, id := range q.GoldEvidenceTurnIDs {
		if found[id] {
			count++
		}
	}
	return count
}

type countingReranker struct {
	inner   contextbuild.Reranker
	calls   int
	latency time.Duration
}

func (c *countingReranker) Rerank(ctx context.Context, query string, items []memory.Item) ([]memory.Item, error) {
	c.calls++
	started := time.Now()
	out, err := c.inner.Rerank(ctx, query, items)
	c.latency += time.Since(started)
	return out, err
}

type countingAssessor struct {
	inner   contextbuild.EvidenceAssessor
	calls   int
	latency time.Duration
}

func (c *countingAssessor) Assess(ctx context.Context, query string, evidence []contextbuild.EvidenceRef) (contextbuild.EvidenceAssessment, error) {
	c.calls++
	started := time.Now()
	out, err := c.inner.Assess(ctx, query, evidence)
	c.latency += time.Since(started)
	return out, err
}

// decisionRerankerForVersion preserves the V1 adapter's historical behavior
// while selecting V2's bounded-input and permutation validation before the
// counter wrapper hides the adapter's concrete type from contextbuild.Build.
func decisionRerankerForVersion(r contextbuild.Reranker, version string) contextbuild.Reranker {
	if version != "v2" && version != "v3" {
		return r
	}
	switch typed := r.(type) {
	case contextbuild.DecisionReranker:
		return contextbuild.DecisionRerankerV2{Engine: typed.Engine}
	case *contextbuild.DecisionReranker:
		if typed != nil {
			return contextbuild.DecisionRerankerV2{Engine: typed.Engine}
		}
	}
	return r
}

// stageLatencies summarises each stage over the questions that ran it.
func stageLatencies(rows []QuestionResult) StageLatencies {
	admissionValues, rerankValues, assessorValues := []float64{}, []float64{}, []float64{}
	for _, row := range rows {
		if row.AdmissionLatencyMS > 0 {
			admissionValues = append(admissionValues, row.AdmissionLatencyMS)
		}
		if row.RerankCalls > 0 {
			rerankValues = append(rerankValues, row.RerankLatencyMS)
		}
		if row.AssessorCalls > 0 {
			assessorValues = append(assessorValues, row.AssessorLatencyMS)
		}
	}
	summarize := func(values []float64) StageLatency {
		if len(values) == 0 {
			return StageLatency{}
		}
		return StageLatency{P50: percentile(values, .50), P95: percentile(values, .95), N: len(values)}
	}
	return StageLatencies{Admission: summarize(admissionValues), Rerank: summarize(rerankValues), Assessor: summarize(assessorValues)}
}

// lifecycleFile is the frozen v3 lifecycle fixture: sources that are
// permanently forgotten before retrieval.
type lifecycleFile struct {
	Schema  string `json:"schema"`
	Sources []struct {
		TurnRef
		Reason string `json:"reason,omitempty"`
	} `json:"sources"`
}

// loadLifecycle reads the lifecycle fixture.
func loadLifecycle(path string) (lifecycleFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return lifecycleFile{}, fmt.Errorf("read lifecycle fixture: %w", err)
	}
	var file lifecycleFile
	if err := json.Unmarshal(data, &file); err != nil {
		return lifecycleFile{}, fmt.Errorf("decode lifecycle fixture: %w", err)
	}
	if file.Schema != "" && file.Schema != "retrieval-lifecycle-v1" {
		return lifecycleFile{}, fmt.Errorf("lifecycle fixture schema must be retrieval-lifecycle-v1")
	}
	if len(file.Sources) == 0 {
		return lifecycleFile{}, errors.New("lifecycle fixture has no sources")
	}
	for i := range file.Sources {
		ref := file.Sources[i].TurnRef
		if ref.SegmentID == "" || ref.TranscriptRevision == "" || ref.TurnID == "" {
			return lifecycleFile{}, fmt.Errorf("lifecycle source %d is incomplete", i)
		}
	}
	return file, nil
}

// retrievalPositive reports whether a question contributes to recall/MRR
// denominators. A question whose every gold ref was removed by the lifecycle
// cannot be retrieved; it is still reported for leakage and sufficiency. The
// fixture flag alone is not enough: revocation questions keep the flag to
// suppress leakage while some of them point at live current turns.
func retrievalPositive(q RetrievalQuestion, forbidden map[string]bool) bool {
	if q.Unanswerable || len(q.GoldEvidenceTurnIDs) == 0 {
		return false
	}
	for _, id := range q.GoldEvidenceTurnIDs {
		if !forbidden[id] {
			return true
		}
	}
	return false
}

func hasGap(gaps []contextbuild.Gap, kind string) bool {
	for _, gap := range gaps {
		if gap.Kind == kind {
			return true
		}
	}
	return false
}

// countScopeEscapes counts returned items and raw evidence references that
// violate the question's explicit scope: the pinned conversation, the pinned
// topic or the time bounds (an unknown recording start fails any set bound).
func countScopeEscapes(ctx context.Context, store *memory.Store, q RetrievalQuestion, pkg contextbuild.Package, memo map[string]*time.Time) (int, error) {
	if q.ScopeConversationID == "" && q.ScopeTopicID == "" && q.ScopeStartedAfter == nil && q.ScopeStartedBefore == nil {
		return 0, nil
	}
	if memo == nil {
		memo = map[string]*time.Time{}
	}
	escapes := 0
	for _, item := range pkg.Items {
		if q.ScopeConversationID != "" && item.ConversationID != q.ScopeConversationID {
			escapes++
			continue
		}
		if q.ScopeTopicID != "" && !containsString(item.TopicIDs, q.ScopeTopicID) {
			escapes++
			continue
		}
		if q.ScopeStartedAfter != nil || q.ScopeStartedBefore != nil {
			started, ok := memo[item.ConversationID]
			if !ok {
				var err error
				started, err = store.ConversationStartedAt(ctx, item.ConversationID)
				if err != nil {
					return 0, fmt.Errorf("retrieval question %q: conversation start: %w", q.ID, err)
				}
				memo[item.ConversationID] = started
			}
			if !memory.WithinStartedRange(started, q.ScopeStartedAfter, q.ScopeStartedBefore) {
				escapes++
			}
		}
	}
	for _, ref := range pkg.Evidence {
		escaped, err := evidenceScopeEscape(ctx, store, q, ref.TurnID, memo)
		if err != nil {
			return 0, err
		}
		if escaped {
			escapes++
		}
	}
	return escapes, nil
}

// evidenceScopeEscape resolves a raw evidence turn back to its source
// conversation and topics before checking the same hard scope as an item.
// An unknown turn is not a scope escape: evaluateQuestion reports it as an
// invalid reference, and one bad id must not make the scope query fail.
func evidenceScopeEscape(ctx context.Context, store *memory.Store, q RetrievalQuestion, turnID string, memo map[string]*time.Time) (bool, error) {
	var conversationID string
	err := store.DB().QueryRowContext(ctx, `SELECT conversation_id FROM turns WHERE id=?`, turnID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("retrieval question %q: evidence %q: %w", q.ID, turnID, err)
	}
	if q.ScopeConversationID != "" && conversationID != q.ScopeConversationID {
		return true, nil
	}
	if q.ScopeTopicID != "" {
		var inTopic bool
		if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turn_topics WHERE turn_id=? AND topic_id=?)`, turnID, q.ScopeTopicID).Scan(&inTopic); err != nil {
			return false, fmt.Errorf("retrieval question %q: evidence %q topic: %w", q.ID, turnID, err)
		}
		if !inTopic {
			return true, nil
		}
	}
	if q.ScopeStartedAfter != nil || q.ScopeStartedBefore != nil {
		started, ok := memo[conversationID]
		if !ok {
			var err error
			started, err = store.ConversationStartedAt(ctx, conversationID)
			if err != nil {
				return false, fmt.Errorf("retrieval question %q: evidence %q conversation start: %w", q.ID, turnID, err)
			}
			memo[conversationID] = started
		}
		if !memory.WithinStartedRange(started, q.ScopeStartedAfter, q.ScopeStartedBefore) {
			return true, nil
		}
	}
	return false, nil
}

// isAmbientItem applies the store's ambient rule to one returned item: a turn
// classified ambient, or a note whose primary evidence turn is.
func isAmbientItem(item memory.Item, noteEvidence map[string][]string, ambientTurns, ambientNotes map[string]bool) bool {
	if item.Kind == "turn" {
		return ambientTurns[item.ID]
	}
	if item.Kind == "conversation" {
		return false
	}
	if ambientNotes[item.ID] {
		return true
	}
	// A note is ambient when its primary (ordinal 0) evidence turn is; the
	// ambientNoteSet captures that. Fallback for views without evidence rows.
	ev := evidenceIDs(item, noteEvidence)
	return len(ev) > 0 && ambientTurns[ev[0]]
}

// ambientTurnSet returns every turn id classified ambient.
func ambientTurnSet(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT turn_id FROM turn_classes WHERE class='ambient'`)
	if err != nil {
		return nil, fmt.Errorf("ambient turns: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ambientNoteSet returns every note whose primary (ordinal 0) evidence turn is
// classified ambient, matching the store's note-ambient rule.
func ambientNoteSet(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT ne.note_id FROM note_evidence ne
JOIN turn_classes tc ON tc.turn_id=ne.turn_id WHERE ne.ordinal=0 AND tc.class='ambient'`)
	if err != nil {
		return nil, fmt.Errorf("ambient notes: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// ingestCorpus replays every segment snapshot in corpus order.
func ingestCorpus(ctx context.Context, store *memory.Store, corpus Corpus) error {
	for _, conv := range corpus.Conversations {
		for _, seg := range conv.Segments {
			report, err := store.IngestTranscript(ctx, seg)
			if err != nil {
				return fmt.Errorf("ingest %s/%s/%s: %w",
					seg.Source.ConversationID, seg.Source.SegmentID, seg.Source.TranscriptRevision, err)
			}
			if report.ConversationID == "" {
				return fmt.Errorf("ingest %s/%s/%s returned no conversation id",
					seg.Source.ConversationID, seg.Source.SegmentID, seg.Source.TranscriptRevision)
			}
		}
	}
	return nil
}

// drainPipeline claims and executes extract and publish jobs until the queue is
// empty, completing each job so its lease is released. Extract may enqueue a
// publish job, so both stages are drained together.
func drainPipeline(ctx context.Context, db *sql.DB, store *memory.Store) error {
	extract := &pipeline.ExtractHandler{
		DB:               db,
		Engine:           decision.Synthetic{},
		Endpoint:         "synthetic://eval/extract",
		ProcessorVersion: jobproto.ExtractProcessorVersion,
		Generator:        generate.Synthetic{},
	}
	publish := &pipeline.PublishHandler{DB: db, Store: store}
	const maxJobs = 100000
	for range maxJobs {
		job, err := claimAny(ctx, db, jobproto.StageExtract, jobproto.StagePublish)
		if err != nil {
			return err
		}
		if job == nil {
			return nil
		}
		var ref string
		switch job.Stage {
		case jobproto.StageExtract:
			ref, err = extract.Execute(ctx, *job)
		case jobproto.StagePublish:
			ref, err = publish.Execute(ctx, *job)
		default:
			return fmt.Errorf("eval: unexpected stage %q", job.Stage)
		}
		if err != nil {
			return fmt.Errorf("eval: %s job %s: %w", job.Stage, job.ID, err)
		}
		if err := process.Complete(ctx, db, job.ID, job.LeaseToken, ref, time.Now()); err != nil {
			return fmt.Errorf("eval: complete %s job %s: %w", job.Stage, job.ID, err)
		}
	}
	return fmt.Errorf("eval: pipeline drain exceeded %d jobs", maxJobs)
}

// claimAny claims the oldest queued job of any requested stage, returning nil
// when the queue is empty.
func claimAny(ctx context.Context, db *sql.DB, stages ...string) (*process.Job, error) {
	job, err := process.Claim(ctx, db, process.ClaimOptions{
		WorkerID: "context-eval",
		Stages:   stages,
		Lease:    time.Minute,
		Now:      time.Now(),
	})
	if errors.Is(err, process.ErrNoJob) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eval: claim: %w", err)
	}
	return job, nil
}

// resetDatabase removes any previous database files so every run starts from a
// clean, deterministic snapshot.
func resetDatabase(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := removeIfExists(path + suffix); err != nil {
			return err
		}
	}
	return nil
}
