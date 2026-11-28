package web

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"recordingmcp/internal/app"
	"recordingmcp/internal/consolidate"
	"recordingmcp/internal/contextbrief"
)

func (s *Server) registerConsolidationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/consolidations", s.handleConsolidationList)
	mux.HandleFunc("POST /api/consolidations", s.handleConsolidationCreate)
	mux.HandleFunc("GET /api/consolidations/{id}", s.handleConsolidationGet)
	mux.HandleFunc("PATCH /api/consolidations/{id}", s.handleConsolidationUpdate)
	mux.HandleFunc("POST /api/consolidations/{id}/refresh", s.handleConsolidationRefresh)
	mux.HandleFunc("DELETE /api/consolidations/{id}", s.handleConsolidationDelete)
}

// consolidations returns the optional cross-session consolidation service. A
// nil service disables the whole surface with an explicit 503 instead of
// silently answering an empty list.
func (s *Server) consolidations() *consolidate.Service {
	return s.svc.Consolidations
}

func writeConsolidationDisabled(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, errorBody{Error: errorDetail{
		Code: "consolidation_disabled", Message: "跨会话归纳服务未在本地服务上启用",
	}})
}

func writeConsentRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, errorBody{Error: errorDetail{
		Code: "consent_required", Message: "该操作需要当次明确勾选同意",
	}})
}

// writeConsolidationError maps consolidation sentinels onto the shared error
// envelope; anything else falls through to the generic mapper.
func (s *Server) writeConsolidationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, consolidate.ErrVersionConflict):
		writeJSON(w, http.StatusConflict, errorBody{Error: errorDetail{
			Code: "version_conflict", Message: "注册已更新，请刷新后重试",
			Details: map[string]any{"action": "重新获取注册后再提交"},
		}})
	case errors.Is(err, consolidate.ErrRequestConflict):
		writeJSON(w, http.StatusConflict, errorBody{Error: errorDetail{
			Code: "request_conflict", Message: "同一请求编号已用于不同内容",
			Details: map[string]any{"action": "使用新的 request_id 重试"},
		}})
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusNotFound, errorBody{Error: errorDetail{Code: app.CodeNotFound, Message: "consolidation not found"}})
	default:
		s.writeError(w, r, err, nil)
	}
}

func (s *Server) handleConsolidationList(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeBadRequest(w, "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	views, err := svc.List(r.Context(), limit)
	if err != nil {
		s.writeError(w, r, err, nil)
		return
	}
	// List intentionally returns registration summaries only: no result body
	// and no stale recomputation. Body reads go through the single-item path.
	writeJSON(w, http.StatusOK, map[string]any{"consolidations": views})
}

type consolidationCreateBody struct {
	Request      contextbrief.Request `json:"request"`
	AutoMaintain bool                 `json:"auto_maintain"`
	Consent      bool                 `json:"consent"`
}

func (s *Server) handleConsolidationCreate(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	var body consolidationCreateBody
	if !decodeHighlightBody(w, r, &body) {
		return
	}
	if body.AutoMaintain && !body.Consent {
		writeConsentRequired(w)
		return
	}
	// NormalizeRequest is applied again inside Create; running it here first
	// turns scope mistakes into a 400 instead of an internal error.
	if _, err := contextbrief.NormalizeRequest(body.Request); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	view, err := svc.Create(r.Context(), body.Request, body.AutoMaintain)
	if err != nil {
		s.writeConsolidationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleConsolidationGet(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	view, err := svc.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeConsolidationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type consolidationUpdateBody struct {
	AutoMaintain    bool  `json:"auto_maintain"`
	Consent         bool  `json:"consent"`
	ExpectedVersion int64 `json:"expected_version"`
}

func (s *Server) handleConsolidationUpdate(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	var body consolidationUpdateBody
	if !decodeHighlightBody(w, r, &body) {
		return
	}
	if body.AutoMaintain && !body.Consent {
		writeConsentRequired(w)
		return
	}
	if body.ExpectedVersion < 1 {
		writeBadRequest(w, "expected_version required")
		return
	}
	view, err := svc.UpdateAutoMaintain(r.Context(), r.PathValue("id"), body.AutoMaintain, body.ExpectedVersion)
	if err != nil {
		s.writeConsolidationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type consolidationRefreshBody struct {
	RequestID string `json:"request_id"`
	Consent   bool   `json:"consent"`
}

// validConsolidationRequestID mirrors the queue's own request-id rule so bad
// ids fail fast as a validation error instead of an enqueue failure.
func validConsolidationRequestID(id string) bool {
	if len(id) < 1 || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}

func (s *Server) handleConsolidationRefresh(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	var body consolidationRefreshBody
	if !decodeHighlightBody(w, r, &body) {
		return
	}
	if !body.Consent {
		writeConsentRequired(w)
		return
	}
	requestID := strings.TrimSpace(body.RequestID)
	if !validConsolidationRequestID(requestID) {
		writeBadRequest(w, "request_id must be 1–128 printable ASCII characters")
		return
	}
	jobID, status, err := svc.Enqueue(r.Context(), r.PathValue("id"), requestID)
	if err != nil {
		s.writeConsolidationError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"job_id": jobID, "status": status})
}

func (s *Server) handleConsolidationDelete(w http.ResponseWriter, r *http.Request) {
	svc := s.consolidations()
	if svc == nil {
		writeConsolidationDisabled(w)
		return
	}
	version, err := strconv.ParseInt(r.URL.Query().Get("expected_version"), 10, 64)
	if err != nil || version < 1 {
		writeBadRequest(w, "expected_version required")
		return
	}
	if err = svc.Delete(r.Context(), r.PathValue("id"), version); err != nil {
		s.writeConsolidationError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
