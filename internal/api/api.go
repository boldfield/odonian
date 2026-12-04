package api

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/pprof"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/boldfield/odonian/internal/policy"
	"github.com/boldfield/odonian/internal/store"
)

// taskToSummary converts a Task to a summary representation, omitting Spec and Result.
func taskToSummary(task store.Task) map[string]interface{} {
	return map[string]interface{}{
		"id":                task.ID,
		"project_id":        task.ProjectID,
		"document_id":       task.DocumentID,
		"title":             task.Title,
		"state":             task.State,
		"assignee":          task.Assignee,
		"lease_expires_at":  task.LeaseExpiresAt,
		"model":             task.Model,
		"kind":              task.Kind,
		"review_models":     task.ReviewModels,
		"review_round":      task.ReviewRound,
		"target_task_id":    task.TargetTaskID,
		"verdict":           task.Verdict,
		"agent_merge":       task.AgentMerge,
		"held":              task.Held,
		"escalate":          task.Escalate,
		"track":             task.Track,
		"branch":            task.Branch,
		"await_checks":      task.AwaitChecks,
		"checks_started_at": task.ChecksStartedAt,
		"priority":          task.Priority,
		"topic_anchor_id":   task.TopicAnchorID,
		"created_at":        task.CreatedAt,
		"updated_at":        task.UpdatedAt,
		"archived_at":       task.ArchivedAt,
		"superseded_by":     task.SupersededBy,
	}
}

// Server wraps the HTTP server with its dependencies: store, auth token, and lease TTL.
type Server struct {
	mux                          *http.ServeMux
	store                        store.Store
	authToken                    string
	leaseTTL                     time.Duration
	maxReviewRounds              int
	escalationThresholds         map[string]int
	researchEscalationThresholds map[string]int
	researchRoundBudget          int
	slowRequestThresholdMs       int
	logger                       *slog.Logger
}

// New creates a new API server with the given store, auth token, lease TTL, max review rounds,
// escalation thresholds, research escalation thresholds, research round budget, whether pprof
// debug endpoints should be registered, slow request threshold, and logger.
func New(s store.Store, authToken string, leaseTTL time.Duration, maxReviewRounds int, escalationThresholds map[string]int, researchEscalationThresholds map[string]int, researchRoundBudget int, pprofEnabled bool, slowRequestThresholdMs int, logger *slog.Logger) *Server {
	mux := http.NewServeMux()

	server := &Server{
		mux:                          mux,
		store:                        s,
		authToken:                    authToken,
		leaseTTL:                     leaseTTL,
		maxReviewRounds:              maxReviewRounds,
		escalationThresholds:         escalationThresholds,
		researchEscalationThresholds: researchEscalationThresholds,
		researchRoundBudget:          researchRoundBudget,
		slowRequestThresholdMs:       slowRequestThresholdMs,
		logger:                       logger,
	}

	// Helper to compose auth middleware and latency logging
	wrapProtected := func(pattern string, handler http.HandlerFunc) http.HandlerFunc {
		return server.latencyLoggingWrapper(pattern, server.authMiddleware(handler))
	}

	// Register handlers
	// GET /healthz is exempted from auth and latency logging
	mux.HandleFunc("GET /healthz", server.handleHealthz)

	// Project endpoints (protected)
	mux.HandleFunc("POST /projects", wrapProtected("POST /projects", server.handleCreateProject))
	mux.HandleFunc("GET /projects", wrapProtected("GET /projects", server.handleListProjects))
	mux.HandleFunc("GET /projects/{id}", wrapProtected("GET /projects/{id}", server.handleGetProject))

	// Document endpoints (protected)
	mux.HandleFunc("POST /projects/{id}/documents", wrapProtected("POST /projects/{id}/documents", server.handleCreateDocument))
	mux.HandleFunc("GET /projects/{id}/documents", wrapProtected("GET /projects/{id}/documents", server.handleListDocuments))

	// Research endpoints (protected)
	mux.HandleFunc("GET /projects/{id}/research/reviewers", wrapProtected("GET /projects/{id}/research/reviewers", server.handleGetResearchReviewerScorecards))
	mux.HandleFunc("GET /research/policy", wrapProtected("GET /research/policy", server.handleGetResearchPolicy))
	mux.HandleFunc("GET /research/status", wrapProtected("GET /research/status", server.handleGetResearchStatus))
	mux.HandleFunc("POST /research/permits/{permit_id}/renew", wrapProtected("POST /research/permits/{permit_id}/renew", server.handleRenewResearchPermit))
	mux.HandleFunc("POST /research/permits/{permit_id}/finalize", wrapProtected("POST /research/permits/{permit_id}/finalize", server.handleFinalizeResearchPermit))

	// Evaluation endpoints (protected): isolated reviewer-comparison lifecycle.
	// MCP grant endpoints (protected; REST listener only)
	mux.HandleFunc("GET /mcp/grants", wrapProtected("GET /mcp/grants", server.handleListMCPGrants))
	mux.HandleFunc("DELETE /mcp/grants/{id}", wrapProtected("DELETE /mcp/grants/{id}", server.handleRevokeMCPGrant))
	mux.HandleFunc("PUT /evaluation/pools/{id}", wrapProtected("PUT /evaluation/pools/{id}", server.handleConfigureEvaluationPool))
	mux.HandleFunc("GET /evaluation/pools/{id}", wrapProtected("GET /evaluation/pools/{id}", server.handleGetEvaluationPool))
	mux.HandleFunc("POST /evaluation/campaigns", wrapProtected("POST /evaluation/campaigns", server.handleCreateEvaluationCampaign))
	mux.HandleFunc("GET /evaluation/campaigns/{id}", wrapProtected("GET /evaluation/campaigns/{id}", server.handleGetEvaluationCampaign))
	mux.HandleFunc("GET /evaluation/campaigns/{id}/status", wrapProtected("GET /evaluation/campaigns/{id}/status", server.handleGetEvaluationCampaignStatus))
	mux.HandleFunc("POST /evaluation/campaigns/{id}/pause", wrapProtected("POST /evaluation/campaigns/{id}/pause", server.handlePauseEvaluationCampaign))
	mux.HandleFunc("POST /evaluation/campaigns/{id}/candidates", wrapProtected("POST /evaluation/campaigns/{id}/candidates", server.handleCreateEvaluationCandidate))
	mux.HandleFunc("GET /evaluation/campaigns/{id}/candidates", wrapProtected("GET /evaluation/campaigns/{id}/candidates", server.handleListEvaluationCandidates))
	mux.HandleFunc("POST /evaluation/campaigns/{id}/dispositions", wrapProtected("POST /evaluation/campaigns/{id}/dispositions", server.handleRecordEvaluationDisposition))
	mux.HandleFunc("GET /evaluation/campaigns/{id}/dispositions", wrapProtected("GET /evaluation/campaigns/{id}/dispositions", server.handleListEvaluationDispositions))
	mux.HandleFunc("GET /evaluation/campaigns/{id}/report", wrapProtected("GET /evaluation/campaigns/{id}/report", server.handleGetEvaluationReport))
	mux.HandleFunc("GET /evaluation/campaigns/{campaign_id}/samples/{sample_id}", wrapProtected("GET /evaluation/campaigns/{campaign_id}/samples/{sample_id}", server.handleGetEvaluationSample))
	mux.HandleFunc("POST /evaluation/jobs/claim", wrapProtected("POST /evaluation/jobs/claim", server.handleClaimEvaluationJob))
	mux.HandleFunc("POST /evaluation/jobs/{job_id}/attempts/{attempt_id}/renew", wrapProtected("POST /evaluation/jobs/{job_id}/attempts/{attempt_id}/renew", server.handleRenewEvaluationAttempt))
	mux.HandleFunc("POST /evaluation/jobs/{job_id}/attempts/{attempt_id}/finalize", wrapProtected("POST /evaluation/jobs/{job_id}/attempts/{attempt_id}/finalize", server.handleFinalizeEvaluationAttempt))

	// Task endpoints (protected)
	mux.HandleFunc("POST /projects/{id}/tasks", wrapProtected("POST /projects/{id}/tasks", server.handleCreateTasks))
	mux.HandleFunc("GET /projects/{id}/tasks", wrapProtected("GET /projects/{id}/tasks", server.handleListTasks))
	mux.HandleFunc("GET /tasks/{id}", wrapProtected("GET /tasks/{id}", server.handleGetTask))
	mux.HandleFunc("GET /tasks/{id}/events", wrapProtected("GET /tasks/{id}/events", server.handleGetTaskEvents))
	mux.HandleFunc("POST /tasks/{id}/claim", wrapProtected("POST /tasks/{id}/claim", server.handleClaimTask))
	mux.HandleFunc("POST /tasks/{id}/heartbeat", wrapProtected("POST /tasks/{id}/heartbeat", server.handleHeartbeat))
	mux.HandleFunc("POST /tasks/{id}/unclaim", wrapProtected("POST /tasks/{id}/unclaim", server.handleUnclaimTask))
	mux.HandleFunc("POST /tasks/{id}/promote", wrapProtected("POST /tasks/{id}/promote", server.handlePromoteTask))
	mux.HandleFunc("POST /tasks/{id}/submit", wrapProtected("POST /tasks/{id}/submit", server.handleSubmit))
	mux.HandleFunc("POST /tasks/{id}/review", wrapProtected("POST /tasks/{id}/review", server.handleReview))
	mux.HandleFunc("POST /tasks/{id}/transition", wrapProtected("POST /tasks/{id}/transition", server.handleTransition))
	mux.HandleFunc("POST /tasks/{id}/supersede", wrapProtected("POST /tasks/{id}/supersede", server.handleSupersede))
	mux.HandleFunc("PATCH /tasks/{id}", wrapProtected("PATCH /tasks/{id}", server.handleUpdateTask))
	mux.HandleFunc("PATCH /tasks/{id}/escalation", wrapProtected("PATCH /tasks/{id}/escalation", server.handleUpdateEscalation))
	mux.HandleFunc("POST /tasks/{id}/hold", wrapProtected("POST /tasks/{id}/hold", server.handleHold))
	mux.HandleFunc("POST /tasks/{id}/landing", wrapProtected("POST /tasks/{id}/landing", server.handleBeginLanding))
	mux.HandleFunc("DELETE /tasks/{id}/landing", wrapProtected("DELETE /tasks/{id}/landing", server.handleCancelLanding))
	mux.HandleFunc("POST /tasks/{id}/landing/complete", wrapProtected("POST /tasks/{id}/landing/complete", server.handleCompleteLanding))
	mux.HandleFunc("POST /tasks/{id}/release", wrapProtected("POST /tasks/{id}/release", server.handleRelease))
	mux.HandleFunc("POST /tasks/{id}/priority/set", wrapProtected("POST /tasks/{id}/priority/set", server.handleSetPriority))
	mux.HandleFunc("POST /tasks/{id}/priority/front", wrapProtected("POST /tasks/{id}/priority/front", server.handleMoveToFront))
	mux.HandleFunc("POST /tasks/{id}/archive", wrapProtected("POST /tasks/{id}/archive", server.handleArchiveTask))
	mux.HandleFunc("POST /tasks/{id}/unarchive", wrapProtected("POST /tasks/{id}/unarchive", server.handleUnarchiveTask))
	mux.HandleFunc("POST /projects/{id}/archive", wrapProtected("POST /projects/{id}/archive", server.handleArchiveProject))
	mux.HandleFunc("POST /projects/{id}/unarchive", wrapProtected("POST /projects/{id}/unarchive", server.handleUnarchiveProject))

	// Pprof endpoints (protected), registered only when ODONIAN_PPROF=true.
	if pprofEnabled {
		mux.HandleFunc("GET /debug/pprof/", wrapProtected("GET /debug/pprof/", pprof.Index))
		mux.HandleFunc("GET /debug/pprof/cmdline", wrapProtected("GET /debug/pprof/cmdline", pprof.Cmdline))
		mux.HandleFunc("GET /debug/pprof/profile", wrapProtected("GET /debug/pprof/profile", pprof.Profile))
		mux.HandleFunc("GET /debug/pprof/symbol", wrapProtected("GET /debug/pprof/symbol", pprof.Symbol))
		mux.HandleFunc("POST /debug/pprof/symbol", wrapProtected("POST /debug/pprof/symbol", pprof.Symbol))
		mux.HandleFunc("GET /debug/pprof/trace", wrapProtected("GET /debug/pprof/trace", pprof.Trace))
		mux.HandleFunc("GET /debug/pprof/{profile}", wrapProtected("GET /debug/pprof/{profile}", func(w http.ResponseWriter, r *http.Request) {
			pprof.Handler(r.PathValue("profile")).ServeHTTP(w, r)
		}))
	}

	return server
}

// Handler returns the HTTP handler for the API server.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// ListenAndServe starts the HTTP server on the given address.
func (s *Server) ListenAndServe(addr string) error {
	return http.ListenAndServe(addr, s.mux)
}

// handleHealthz handles GET /healthz (no auth required).
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// authMiddleware checks the Authorization header and returns a handler that requires auth.
func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHeader := r.Header.Get("Authorization")
		if authHeader == "" {
			s.errorResponse(w, http.StatusUnauthorized, "MISSING_AUTH", "Missing Authorization header")
			return
		}

		// Extract bearer token
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || parts[0] != "Bearer" {
			s.errorResponse(w, http.StatusUnauthorized, "INVALID_AUTH_FORMAT", "Authorization header must be 'Bearer <token>'")
			return
		}

		token := parts[1]
		// Constant-time compare to avoid leaking the token via timing.
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.authToken)) != 1 {
			s.errorResponse(w, http.StatusUnauthorized, "INVALID_TOKEN", "Invalid authentication token")
			return
		}

		next(w, r)
	}
}

// latencyLoggingWrapper wraps an HTTP handler to log per-request latency.
// Logs method, pattern, query param names (not values), status, response size, and duration.
// Requests at or above the slow threshold log at INFO; below log at DEBUG.
// Only logs when a logger is configured.
func (s *Server) latencyLoggingWrapper(pattern string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// If no logger, just call the handler
		if s.logger == nil {
			next(w, r)
			return
		}

		start := time.Now()

		// Wrap response writer to capture status and size
		wrapped := &responseWriter{ResponseWriter: w, statusCode: http.StatusOK}

		// Call the handler
		next(wrapped, r)

		// Log the request
		duration := time.Since(start)
		durationMs := int(duration.Milliseconds())
		queryParams := extractQueryParamNames(r.URL.Query())

		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("pattern", pattern),
			slog.String("query_params", queryParams),
			slog.Int("status", wrapped.statusCode),
			slog.Int("bytes", wrapped.size),
			slog.Int("duration_ms", durationMs),
		}

		level := slog.LevelDebug
		if durationMs >= s.slowRequestThresholdMs {
			level = slog.LevelInfo
		}

		s.logger.LogAttrs(r.Context(), level, "http_request", attrs...)
	}
}

// responseWriter wraps http.ResponseWriter to capture status and size.
type responseWriter struct {
	http.ResponseWriter
	statusCode int
	size       int
}

func (w *responseWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.size += n
	return n, err
}

// extractQueryParamNames extracts query parameter names (not values) from a URL query.
// Returns a comma-separated string of unique parameter names, sorted.
func extractQueryParamNames(q url.Values) string {
	if len(q) == 0 {
		return ""
	}

	names := make([]string, 0, len(q))
	for name := range q {
		names = append(names, name)
	}

	sort.Strings(names)
	return strings.Join(names, ",")
}

// decodeJSON decodes a JSON body and handles errors with appropriate responses.
func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, v interface{}) error {
	if r.Body == nil {
		return errors.New("empty body")
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return err
	}

	if err := json.Unmarshal(body, v); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Invalid JSON in request body")
		return err
	}

	return nil
}

// decodeJSONStrict decodes a JSON body with strict checking (no unknown fields, no trailing data).
func (s *Server) decodeJSONStrict(w http.ResponseWriter, r *http.Request, v interface{}) error {
	if r.Body == nil {
		return errors.New("empty body")
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return err
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Invalid JSON in request body")
		return err
	}

	// Reject trailing data after the JSON object with a second decode.
	// A well-formed body yields io.EOF on the second decode; anything else is trailing data.
	if err := decoder.Decode(new(interface{})); err != io.EOF {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Trailing data after JSON object")
		return errors.New("trailing data in request body")
	}

	return nil
}

// encodeJSON encodes a value as JSON with the given status code.
func (s *Server) encodeJSON(w http.ResponseWriter, statusCode int, v interface{}) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	enc := json.NewEncoder(w)
	// Stored manifest bytes are digested without HTML escaping; escaping here would change them.
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// errorResponse writes a consistent error response.
func (s *Server) errorResponse(w http.ResponseWriter, statusCode int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	resp := map[string]interface{}{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	}
	json.NewEncoder(w).Encode(resp)
}

// errorResponseWithCandidates writes a conflict error whose payload also
// lists candidate ids, e.g. AMBIGUOUS_ID from an unresolved task-id prefix.
func (s *Server) errorResponseWithCandidates(w http.ResponseWriter, statusCode int, code, message string, candidates []string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	resp := map[string]interface{}{
		"error": map[string]interface{}{
			"code":       code,
			"message":    message,
			"candidates": candidates,
		},
	}
	json.NewEncoder(w).Encode(resp)
}

// resolveTaskID reads the {id} path value and resolves any unique task-id
// prefix (8-35 chars) to the full stored id so every /tasks/{id}/... route
// accepts a table-truncated id, not just GET /tasks/{id}. It writes the
// appropriate error response and returns ok=false on failure: 404 for a
// no-match or too-short prefix, and 409 AMBIGUOUS_ID (with candidate ids) when
// the prefix matches several tasks. A full 36-char id is returned unchanged.
func (s *Server) resolveTaskID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	resolved, err := s.store.ResolveTaskID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return "", false
	}
	var conflictErr *store.ConflictError
	if errors.As(err, &conflictErr) {
		s.errorResponseWithCandidates(w, http.StatusConflict, conflictErr.Code, conflictErr.Message, conflictErr.Candidates)
		return "", false
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "GET_ERROR", "Failed to resolve task id")
		return "", false
	}
	return resolved, true
}

// Mux returns the underlying http.ServeMux for testing or direct access.
func (s *Server) Mux() *http.ServeMux {
	return s.mux
}

// handleCreateProject handles POST /projects to create a new project.
func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Name string `json:"name"`
		Repo string `json:"repo"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate name is non-empty
	if payload.Name == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_NAME", "Project name cannot be empty")
		return
	}

	// Create the project (repo may be empty string)
	project, err := s.store.CreateProject(r.Context(), payload.Name, payload.Repo)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "CREATE_ERROR", "Failed to create project")
		return
	}

	s.encodeJSON(w, http.StatusCreated, project)
}

// handleGetProject handles GET /projects/{id} to retrieve a project.
func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	project, err := s.store.GetProject(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Project not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "GET_ERROR", "Failed to get project")
		return
	}

	s.encodeJSON(w, http.StatusOK, project)
}

// maxListLimit is the largest accepted value of the optional limit query parameter.
const maxListLimit = 1000

// parseLimit reads the optional limit query parameter: absent returns 0 (no limit);
// anything but an integer in 1..maxListLimit writes a 400 and returns ok=false.
func (s *Server) parseLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	q := r.URL.Query()
	if !q.Has("limit") {
		return 0, true
	}
	n, err := strconv.Atoi(q.Get("limit"))
	if err != nil || n < 1 || n > maxListLimit {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_LIMIT", "limit must be an integer from 1 to 1000")
		return 0, false
	}
	return n, true
}

// handleListProjects handles GET /projects to list projects with optional filters.
func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	filter := store.ProjectListFilter{}

	if claimable := r.URL.Query().Get("claimable"); claimable == "true" {
		filter.Claimable = true
	}

	if model := r.URL.Query().Get("model"); model != "" {
		filter.Model = &model
	}

	if kind := r.URL.Query().Get("kind"); kind != "" {
		if kind != "implement" && kind != "review" && kind != "merge" {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_KIND", "kind must be 'implement', 'review', or 'merge'")
			return
		}
		filter.Kind = &kind
	}

	if includeArchived := r.URL.Query().Get("include_archived"); includeArchived == "true" {
		filter.IncludeArchived = true
	}

	if includeSuperseded := r.URL.Query().Get("include_superseded"); includeSuperseded == "true" {
		filter.IncludeSuperseded = true
	}

	limit, ok := s.parseLimit(w, r)
	if !ok {
		return
	}
	filter.Limit = limit

	projects, err := s.store.ListProjects(r.Context(), filter)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "LIST_ERROR", "Failed to list projects")
		return
	}

	// Ensure we return an empty array, not null
	if projects == nil {
		projects = make([]store.Project, 0)
	}

	s.encodeJSON(w, http.StatusOK, projects)
}

// handleCreateDocument handles POST /projects/{id}/documents to register a document.
func (s *Server) handleCreateDocument(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	var payload struct {
		Kind   string  `json:"kind"`
		Title  string  `json:"title"`
		Ref    string  `json:"ref"`
		Commit *string `json:"commit"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate kind is one of the allowed values
	if payload.Kind != "design" && payload.Kind != "feature_spec" {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_KIND", "kind must be 'design' or 'feature_spec'")
		return
	}

	// Create the document
	doc, err := s.store.CreateDocument(r.Context(), id, payload.Kind, payload.Title, payload.Ref, payload.Commit)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Project not found")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		s.errorResponse(w, http.StatusConflict, "CONFLICT", "A design document already exists for this project")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "CREATE_ERROR", "Failed to create document")
		return
	}

	s.encodeJSON(w, http.StatusCreated, doc)
}

// handleListDocuments handles GET /projects/{id}/documents to list documents.
func (s *Server) handleListDocuments(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Parse optional kind query parameter
	var kind *string
	if kindQuery := r.URL.Query().Get("kind"); kindQuery != "" {
		kind = &kindQuery
	}

	limit, ok := s.parseLimit(w, r)
	if !ok {
		return
	}

	// List documents
	docs, err := s.store.ListDocumentsLimit(r.Context(), id, kind, limit)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "LIST_ERROR", "Failed to list documents")
		return
	}

	// Ensure we return an empty array, not null
	if docs == nil {
		docs = make([]store.Document, 0)
	}

	s.encodeJSON(w, http.StatusOK, docs)
}

// handleGetResearchReviewerScorecards handles GET /projects/{id}/research/reviewers to retrieve reviewer scorecards.
func (s *Server) handleGetResearchReviewerScorecards(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")

	scorecards, err := s.store.GetResearchReviewerScorecards(r.Context(), projectID)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "GET_ERROR", "Failed to get reviewer scorecards")
		return
	}

	s.encodeJSON(w, http.StatusOK, scorecards)
}

// handleCreateTasks handles POST /projects/{id}/tasks to bulk-create tasks.
func (s *Server) handleCreateTasks(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")

	var payload []store.TaskInput
	if err := s.decodeJSON(w, r, &payload); err != nil {
		return
	}

	tasks, err := s.store.CreateTasks(r.Context(), projectID, payload)
	if err != nil {
		// Client-input errors map to 400 with their specific code; everything else is 500.
		var ve *store.ValidationError
		if errors.As(err, &ve) {
			s.errorResponse(w, http.StatusBadRequest, ve.Code, ve.Error())
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "CREATE_ERROR", "Failed to create tasks")
		return
	}

	s.encodeJSON(w, http.StatusCreated, tasks)
}

// handleGetTask handles GET /tasks/{id} to retrieve a task with dependencies and links.
func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	task, err := s.store.GetTask(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	var conflictErr *store.ConflictError
	if errors.As(err, &conflictErr) {
		s.errorResponseWithCandidates(w, http.StatusConflict, conflictErr.Code, conflictErr.Message, conflictErr.Candidates)
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "GET_ERROR", "Failed to get task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleGetTaskEvents handles GET /tasks/{id}/events to retrieve the task's event log.
func (s *Server) handleGetTaskEvents(w http.ResponseWriter, r *http.Request) {
	id, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	limit, ok := s.parseLimit(w, r)
	if !ok {
		return
	}
	var newestFirst bool
	switch r.URL.Query().Get("order") {
	case "", "asc":
	case "desc":
		newestFirst = true
	default:
		s.errorResponse(w, http.StatusBadRequest, "INVALID_ORDER", "order must be 'asc' or 'desc'")
		return
	}
	events, err := s.store.ListEventsLimit(r.Context(), id, newestFirst, limit)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "GET_ERROR", "Failed to get task events")
		return
	}

	// Ensure we return an empty array, not null
	if events == nil {
		events = make([]store.Event, 0)
	}

	s.encodeJSON(w, http.StatusOK, events)
}

// handleListTasks handles GET /projects/{id}/tasks with optional filters.
func (s *Server) handleListTasks(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")

	filter := store.TaskListFilter{}

	if state := r.URL.Query().Get("state"); state != "" {
		filter.State = &state
	}

	if assignee := r.URL.Query().Get("assignee"); assignee != "" {
		filter.Assignee = &assignee
	}

	if model := r.URL.Query().Get("model"); model != "" {
		filter.Model = &model
	}

	if kind := r.URL.Query().Get("kind"); kind != "" {
		if kind != "implement" && kind != "review" && kind != "merge" {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_KIND", "kind must be 'implement', 'review', or 'merge'")
			return
		}
		filter.Kind = &kind
	}

	if claimable := r.URL.Query().Get("claimable"); claimable == "true" {
		filter.Claimable = true
	}

	if includeArchived := r.URL.Query().Get("include_archived"); includeArchived == "true" {
		filter.IncludeArchived = true
	}

	if includeSuperseded := r.URL.Query().Get("include_superseded"); includeSuperseded == "true" {
		filter.IncludeSuperseded = true
	}

	limit, ok := s.parseLimit(w, r)
	if !ok {
		return
	}
	filter.Limit = limit

	fieldsSummary := r.URL.Query().Get("fields") == "summary"
	filter.OmitBodies = fieldsSummary

	tasks, err := s.store.ListTasks(r.Context(), projectID, filter)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "LIST_ERROR", "Failed to list tasks")
		return
	}

	// Ensure we return an empty array, not null
	if tasks == nil {
		tasks = make([]store.Task, 0)
	}

	if fieldsSummary {
		summaries := make([]map[string]interface{}, len(tasks))
		for i, task := range tasks {
			summaries[i] = taskToSummary(task)
		}
		s.encodeJSON(w, http.StatusOK, summaries)
		return
	}

	s.encodeJSON(w, http.StatusOK, tasks)
}

// claimResponse is the claim body. A claim with no research admission is the
// bare task; an admitted research claim adds research_admission, whose
// attempt_id the worker passes back on heartbeat and submit.
type claimResponse struct {
	store.Task
	ResearchAdmission *researchAdmissionBody `json:"research_admission,omitempty"`
}

type researchAdmissionBody struct {
	PermitID  string                `json:"permit_id,omitempty"`
	AttemptID string                `json:"attempt_id,omitempty"`
	RequestID string                `json:"request_id,omitempty"`
	AccountID string                `json:"account_id,omitempty"`
	ExpiresAt string                `json:"expires_at,omitempty"`
	Replayed  bool                  `json:"replayed,omitempty"`
	Observed  *admissionOutcomeBody `json:"observed_denial,omitempty"`
}

type admissionOutcomeBody struct {
	Outcome           string  `json:"outcome"`
	Reason            string  `json:"reason,omitempty"`
	NotBefore         *string `json:"not_before,omitempty"`
	RetryAfterSeconds *int    `json:"retry_after_seconds,omitempty"`
}

func admissionOutcome(d *store.AdmissionDeniedError) *admissionOutcomeBody {
	out := &admissionOutcomeBody{Outcome: string(d.Outcome), Reason: string(d.Reason)}
	if !d.NotBefore.IsZero() {
		nb := d.NotBefore.UTC().Format(time.RFC3339Nano)
		out.NotBefore = &nb
	}
	if d.RetryAfter > 0 {
		secs := int(math.Ceil(d.RetryAfter.Seconds()))
		out.RetryAfterSeconds = &secs
	}
	return out
}

// handleClaimTask handles POST /tasks/{id}/claim to claim a task as in_progress.
// Research tasks are admitted against the research pacing policy whichever
// fields the client sends; request_id (a stable key, so a transport retry
// recovers the original admission), account_id and work_class are optional
// assertions, and a legacy client that omits them is still paced. A denial is 429
// with the outcome (defer or retry), reason and not_before / retry_after_seconds,
// and leaves the task untouched.
func (s *Server) handleClaimTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		AgentID   string `json:"agent_id"`
		Model     string `json:"model"`
		RequestID string `json:"request_id"`
		AccountID string `json:"account_id"`
		WorkClass string `json:"work_class"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate agent_id is non-empty
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_AGENT_ID", "agent_id cannot be empty")
		return
	}

	// Validate model is non-empty
	if payload.Model == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_MODEL", "model cannot be empty")
		return
	}

	class := policy.WorkClass(payload.WorkClass)
	if class != "" && !class.Paced() {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_WORK_CLASS", "work_class must be a research class: research_write, research_review, research_rework or research_adjudication")
		return
	}

	// Claim the task
	res, err := s.store.ClaimResearchTask(r.Context(), store.ResearchClaim{
		RequestID: payload.RequestID, TaskID: taskID, AgentID: payload.AgentID, Model: payload.Model,
		AccountID: payload.AccountID, Class: class, LeaseTTL: s.leaseTTL,
	})
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}

	var denied *store.AdmissionDeniedError
	if errors.As(err, &denied) {
		s.writeAdmissionDenied(w, denied)
		return
	}

	// Check for ConflictError with specific code
	var conflictErr *store.ConflictError
	if errors.As(err, &conflictErr) {
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
		return
	}

	switch {
	case errors.Is(err, store.ErrInvalidResearchInput):
		s.errorResponse(w, http.StatusBadRequest, "INVALID_RESEARCH_CLAIM", err.Error())
		return
	case errors.Is(err, store.ErrBindingMismatch):
		s.errorResponse(w, http.StatusConflict, "REQUEST_ID_CONFLICT", "request_id was already used for a different task, agent, model or pool")
		return
	case errors.Is(err, store.ErrTaskBusy):
		s.errorResponse(w, http.StatusConflict, "TASK_BUSY", "Task still has a live research attempt")
		return
	case errors.Is(err, store.ErrConflict):
		s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task is not claimable")
		return
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "CLAIM_ERROR", "Failed to claim task")
		return
	}

	if res.Grant == nil && res.Observed == nil {
		s.encodeJSON(w, http.StatusOK, res.Task)
		return
	}
	body := claimResponse{Task: res.Task, ResearchAdmission: &researchAdmissionBody{}}
	if g := res.Grant; g != nil {
		body.ResearchAdmission = &researchAdmissionBody{
			PermitID: g.Permit.ID, AttemptID: g.Attempt.ID, RequestID: g.Permit.RequestID,
			AccountID: g.Permit.AccountID, ExpiresAt: g.Attempt.ExpiresAt, Replayed: g.Replayed,
		}
	}
	if res.Observed != nil {
		body.ResearchAdmission.Observed = admissionOutcome(res.Observed)
	}
	s.encodeJSON(w, http.StatusOK, body)
}

// writeAdmissionDenied answers a research start the pool refused: 429, with
// Retry-After when an active dispatch (not time) is what must finish first.
func (s *Server) writeAdmissionDenied(w http.ResponseWriter, d *store.AdmissionDeniedError) {
	out := admissionOutcome(d)
	if out.RetryAfterSeconds != nil {
		w.Header().Set("Retry-After", strconv.Itoa(*out.RetryAfterSeconds))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]interface{}{
			"code":                "ADMISSION_DENIED",
			"message":             d.Error(),
			"outcome":             out.Outcome,
			"reason":              out.Reason,
			"not_before":          out.NotBefore,
			"retry_after_seconds": out.RetryAfterSeconds,
		},
	})
}

// attemptConflict writes a 409 for an attempt-fence ConflictError.
func (s *Server) attemptConflict(w http.ResponseWriter, err error) bool {
	var conflictErr *store.ConflictError
	if errors.As(err, &conflictErr) {
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
		return true
	}
	return false
}

// handleHeartbeat handles POST /tasks/{id}/heartbeat to extend a task's lease.
func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		AgentID string `json:"agent_id"`
		// AttemptID is the research attempt from the claim response; a heartbeat
		// from a superseded attempt is rejected with 409 ATTEMPT_FENCED.
		AttemptID string `json:"attempt_id"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate agent_id is non-empty
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_AGENT_ID", "agent_id cannot be empty")
		return
	}

	// Heartbeat the task
	task, err := s.store.HeartbeatTask(store.WithResearchAttempt(r.Context(), payload.AttemptID), taskID, payload.AgentID, s.leaseTTL)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if s.attemptConflict(w, err) {
		return
	}
	if errors.Is(err, store.ErrConflict) {
		s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task is not in_progress or not assigned to this agent")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "HEARTBEAT_ERROR", "Failed to heartbeat task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleUnclaimTask handles POST /tasks/{id}/unclaim to hand a claimed task back
// to ready. Only the current owner (agent, and attempt for research) may do so;
// anything else is a 409 that changes nothing, and a repeat is a 409 too.
func (s *Server) handleUnclaimTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		AgentID   string `json:"agent_id"`
		AttemptID string `json:"attempt_id"`
		Reason    string `json:"reason"`
	}
	if err := s.decodeJSON(w, r, &payload); err != nil {
		return
	}
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_AGENT_ID", "agent_id cannot be empty")
		return
	}
	if strings.TrimSpace(payload.Reason) == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_REASON", "reason cannot be empty")
		return
	}

	task, err := s.store.UnclaimTask(store.WithResearchAttempt(r.Context(), payload.AttemptID), taskID, payload.AgentID, payload.Reason)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	var conflictErr *store.ConflictError
	if errors.As(err, &conflictErr) || errors.Is(err, store.ErrConflict) {
		code, msg := "CONFLICT", "Task is not in_progress or not assigned to this agent"
		if conflictErr != nil {
			code, msg = conflictErr.Code, conflictErr.Message
		}
		// Report where the task stands now so the caller can tell "already handed back"
		// from "someone else owns it" from "in review".
		resp := map[string]any{"code": code, "message": msg}
		if cur, gerr := s.store.GetTask(r.Context(), taskID); gerr == nil {
			resp["state"] = cur.State
			resp["assignee"] = cur.Assignee
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{"error": resp})
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "UNCLAIM_ERROR", "Failed to unclaim task")
		return
	}
	s.encodeJSON(w, http.StatusOK, task)
}

// handlePromoteTask handles POST /tasks/{id}/promote to promote a task from backlog to ready.
func (s *Server) handlePromoteTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	// The body is optional: no body, or no actor, behaves as before.
	var payload struct {
		Actor *string `json:"actor"`
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &payload); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Invalid JSON in request body")
			return
		}
	}
	actor := ""
	if payload.Actor != nil {
		actor = *payload.Actor
	}

	// Promote the task
	task, err := s.store.PromoteTaskWithActor(r.Context(), taskID, actor)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if errors.Is(err, store.ErrConflict) {
		s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task is not in backlog")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "PROMOTE_ERROR", "Failed to promote task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleSubmit handles POST /tasks/{id}/submit to transition a task from in_progress to review.
func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		AgentID  string            `json:"agent_id"`
		Result   string            `json:"result"`
		Verdict  *string           `json:"verdict"`
		Links    []store.LinkInput `json:"links"`
		Findings json.RawMessage   `json:"findings"`
		Disputes json.RawMessage   `json:"disputes"`
		Manifest json.RawMessage   `json:"manifest"`
		// AttemptID is the research attempt from the claim response; a
		// submission from a superseded attempt is rejected with 409 ATTEMPT_FENCED.
		AttemptID string `json:"attempt_id"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate agent_id is non-empty
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_AGENT_ID", "agent_id cannot be empty")
		return
	}

	// Submit the task
	task, err := s.store.SubmitTaskWithManifest(store.WithResearchAttempt(r.Context(), payload.AttemptID), taskID, payload.AgentID, payload.Result, payload.Verdict, payload.Links, s.maxReviewRounds, s.escalationThresholds, s.researchEscalationThresholds, s.researchRoundBudget, payload.Findings, payload.Disputes, payload.Manifest)
	if err != nil {
		// Check if it's a ValidationError (invalid link kind)
		var validationErr *store.ValidationError
		if errors.As(err, &validationErr) {
			s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		if s.attemptConflict(w, err) {
			return
		}
		if errors.Is(err, store.ErrConflict) {
			s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task is not in_progress or not assigned to this agent")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "SUBMIT_ERROR", "Failed to submit task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleReview handles POST /tasks/{id}/review to record a review verdict event.
func (s *Server) handleReview(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		Actor   string  `json:"actor"`
		Verdict string  `json:"verdict"`
		Note    *string `json:"note"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Validate actor is non-empty
	if payload.Actor == "" {
		s.errorResponse(w, http.StatusBadRequest, "EMPTY_ACTOR", "actor cannot be empty")
		return
	}

	// Add the review
	event, err := s.store.AddReview(r.Context(), taskID, payload.Actor, payload.Verdict, payload.Note)
	if err != nil {
		// Check if it's a ValidationError
		var validationErr *store.ValidationError
		if errors.As(err, &validationErr) {
			s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		if errors.Is(err, store.ErrConflict) {
			s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task is not in review state")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "REVIEW_ERROR", "Failed to add review")
		return
	}

	s.encodeJSON(w, http.StatusCreated, event)
}

// handleTransition handles POST /tasks/{id}/transition to move a task to a new state.
func (s *Server) handleTransition(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		To    string  `json:"to"`
		Note  *string `json:"note"`
		Actor *string `json:"actor"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// Transition the task
	actor := ""
	if payload.Actor != nil {
		actor = *payload.Actor
	}
	task, err := s.store.TransitionTaskWithActor(r.Context(), taskID, payload.To, actor, payload.Note)
	if err != nil {
		// Check if it's a ValidationError
		var validationErr *store.ValidationError
		if errors.As(err, &validationErr) {
			s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		var conflictErr *store.ConflictError
		if errors.As(err, &conflictErr) {
			s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
			return
		}
		if errors.Is(err, store.ErrConflict) {
			s.errorResponse(w, http.StatusConflict, "CONFLICT", "Transition is not allowed from the current state")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "TRANSITION_ERROR", "Failed to transition task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleSupersede handles POST /tasks/{id}/supersede to create a new task with the same spec.
func (s *Server) handleSupersede(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		Model        *string         `json:"model"`
		ReviewModels json.RawMessage `json:"review_models"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}

	// review_models is optional; when present it replaces the copied list and must be a non-empty array.
	var reviewModels []string
	if len(payload.ReviewModels) > 0 {
		if err := json.Unmarshal(payload.ReviewModels, &reviewModels); err != nil || len(reviewModels) == 0 {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_REVIEW_MODELS", "review_models must be a non-empty array of models")
			return
		}
	}

	// Supersede the task
	task, err := s.store.SupersedeTask(r.Context(), taskID, payload.Model, reviewModels)
	if err != nil {
		// Check if it's a ValidationError
		var validationErr *store.ValidationError
		if errors.As(err, &validationErr) {
			s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		var conflictErr *store.ConflictError
		if errors.As(err, &conflictErr) {
			s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
			return
		}
		if errors.Is(err, store.ErrConflict) {
			s.errorResponse(w, http.StatusConflict, "CONFLICT", "Task cannot be superseded")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "SUPERSEDE_ERROR", "Failed to supersede task")
		return
	}

	s.encodeJSON(w, http.StatusCreated, task)
}

// handleUpdateTask handles PATCH /tasks/{id} as a partial update. Present fields are applied,
// absent fields are left unchanged, and any field this endpoint cannot change is rejected with a
// 400 naming it (nothing is applied), so a 200 always means every sent field took effect.
// To make another field patchable, add it to patchableTaskFields and apply it below only when present.
func (s *Server) handleUpdateTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return
	}
	// Decode into raw values so absent, null and [] stay distinguishable.
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&fields); err != nil || fields == nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Request body must be a JSON object")
		return
	}
	if dec.Decode(new(interface{})) != io.EOF {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Trailing data after JSON object")
		return
	}

	var unsupported []string
	for name := range fields {
		if !patchableTaskFields[name] {
			unsupported = append(unsupported, name)
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		s.errorResponse(w, http.StatusBadRequest, "FIELD_NOT_UPDATABLE",
			"Field(s) cannot be changed through PATCH /tasks/{id}: "+strings.Join(unsupported, ", ")+
				" (only depends_on, review_models, await_checks, and agent_merge are updatable; task specs are immutable and state changes use /transition)")
		return
	}

	// Parse every present field before writing anything, then apply them in one store
	// transaction, so a refusal of any field leaves the task unchanged.
	var deps []string
	_, hasDeps := fields["depends_on"]
	if hasDeps {
		raw := fields["depends_on"]
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_DEPENDS_ON", "depends_on must be an array; null does not clear dependencies (send [])")
			return
		}
		if err := json.Unmarshal(raw, &deps); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_DEPENDS_ON", "depends_on must be an array of task ids")
			return
		}
		if deps == nil {
			deps = []string{}
		}
	}
	var models []string
	rawModels, hasModels := fields["review_models"]
	if hasModels {
		if err := json.Unmarshal(rawModels, &models); err != nil || len(models) == 0 {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_REVIEW_MODELS", "review_models must be a non-empty array of models (null and [] do not reset to the defaults)")
			return
		}
	}
	var actor string
	if rawActor, ok := fields["actor"]; ok {
		if err := json.Unmarshal(rawActor, &actor); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_ACTOR", "actor must be a string")
			return
		}
	}
	var awaitChecks *bool
	if rawAwaitChecks, ok := fields["await_checks"]; ok {
		if bytes.Equal(bytes.TrimSpace(rawAwaitChecks), []byte("null")) {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_AWAIT_CHECKS", "await_checks must be a boolean; null is not allowed")
			return
		}
		var val bool
		if err := json.Unmarshal(rawAwaitChecks, &val); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_AWAIT_CHECKS", "await_checks must be a boolean")
			return
		}
		awaitChecks = &val
	}
	var agentMerge *bool
	if rawAgentMerge, ok := fields["agent_merge"]; ok {
		if bytes.Equal(bytes.TrimSpace(rawAgentMerge), []byte("null")) {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_AGENT_MERGE", "agent_merge must be a boolean; null is not allowed")
			return
		}
		var val bool
		if err := json.Unmarshal(rawAgentMerge, &val); err != nil {
			s.errorResponse(w, http.StatusBadRequest, "INVALID_AGENT_MERGE", "agent_merge must be a boolean")
			return
		}
		agentMerge = &val
	}

	if hasModels || hasDeps || awaitChecks != nil || agentMerge != nil {
		var err error
		if hasModels {
			_, err = s.store.UpdateTaskReviewModelsAndDeps(r.Context(), taskID, models, deps, actor, s.maxReviewRounds, s.escalationThresholds, s.researchEscalationThresholds, s.researchRoundBudget, awaitChecks, agentMerge)
		} else if hasDeps {
			_, err = s.store.UpdateTaskDependsOn(r.Context(), taskID, deps, awaitChecks, agentMerge, actor)
		} else if agentMerge != nil {
			_, err = s.store.UpdateTaskAgentMerge(r.Context(), taskID, *agentMerge, awaitChecks, actor)
		} else if awaitChecks != nil {
			_, err = s.store.UpdateTaskAwaitChecks(r.Context(), taskID, *awaitChecks, actor)
		}
		if err != nil {
			var validationErr *store.ValidationError
			if errors.As(err, &validationErr) {
				s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
				return
			}
			var conflictErr *store.ConflictError
			if errors.As(err, &conflictErr) {
				s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
				return
			}
			if errors.Is(err, store.ErrNotFound) {
				s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
				return
			}
			if errors.Is(err, store.ErrConflict) {
				s.errorResponse(w, http.StatusConflict, "CONFLICT", "Failed to update dependencies")
				return
			}
			s.errorResponse(w, http.StatusInternalServerError, "UPDATE_ERROR", "Failed to update task")
			return
		}
	}

	// Respond with the task as stored (including depends_on) so callers can confirm the write.
	task, err := s.store.GetTask(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "UPDATE_ERROR", "Failed to load updated task")
		return
	}
	s.encodeJSON(w, http.StatusOK, task)
}

// patchableTaskFields is the set of body fields PATCH /tasks/{id} accepts.
var patchableTaskFields = map[string]bool{"depends_on": true, "review_models": true, "actor": true, "await_checks": true, "agent_merge": true}

// handleUpdateEscalation handles PATCH /tasks/{id}/escalation to update a task's escalation policy.
func (s *Server) handleUpdateEscalation(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	// Decode the JSON payload with strict validation
	if r.Body == nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return
	}

	// Parse as a map to check for unknown fields and validate structure
	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Invalid JSON in request body")
		return
	}

	// Check for unknown fields
	for key := range payload {
		if key != "escalate" {
			s.errorResponse(w, http.StatusBadRequest, "UNKNOWN_FIELD", "Unknown field: "+key)
			return
		}
	}

	// Check that escalate field exists
	escalateValue, ok := payload["escalate"]
	if !ok {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_FIELD", "Required field 'escalate' is missing")
		return
	}

	// Check that escalate is not null
	if escalateValue == nil {
		s.errorResponse(w, http.StatusBadRequest, "NULL_FIELD", "Field 'escalate' cannot be null")
		return
	}

	// Check that escalate is a boolean
	escalate, ok := escalateValue.(bool)
	if !ok {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_FIELD_TYPE", "Field 'escalate' must be a boolean")
		return
	}

	// Update the task's escalation policy
	task, err := s.store.UpdateTaskEscalate(r.Context(), taskID, escalate)
	if err != nil {
		// Check if it's a ValidationError
		var validationErr *store.ValidationError
		if errors.As(err, &validationErr) {
			s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
			return
		}
		// Check for ConflictError with specific code
		var conflictErr *store.ConflictError
		if errors.As(err, &conflictErr) {
			s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
			return
		}
		if errors.Is(err, store.ErrConflict) {
			s.errorResponse(w, http.StatusConflict, "CONFLICT", "Failed to update escalation")
			return
		}
		s.errorResponse(w, http.StatusInternalServerError, "UPDATE_ERROR", "Failed to update task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleArchiveTask handles POST /tasks/{id}/archive to soft-archive a task.
func (s *Server) handleArchiveTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	task, err := s.store.ArchiveTask(r.Context(), taskID)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "ARCHIVE_ERROR", "Failed to archive task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleUnarchiveTask handles POST /tasks/{id}/unarchive to restore an archived task.
func (s *Server) handleUnarchiveTask(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	task, err := s.store.UnarchiveTask(r.Context(), taskID)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "UNARCHIVE_ERROR", "Failed to unarchive task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleArchiveProject handles POST /projects/{id}/archive to soft-archive a project.
func (s *Server) handleArchiveProject(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")

	project, err := s.store.ArchiveProject(r.Context(), projectID)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Project not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "ARCHIVE_ERROR", "Failed to archive project")
		return
	}

	s.encodeJSON(w, http.StatusOK, project)
}

// handleUnarchiveProject handles POST /projects/{id}/unarchive to restore an archived project.
func (s *Server) handleUnarchiveProject(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")

	project, err := s.store.UnarchiveProject(r.Context(), projectID)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Project not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "UNARCHIVE_ERROR", "Failed to unarchive project")
		return
	}

	s.encodeJSON(w, http.StatusOK, project)
}

// decodeOptionalActor reads the optional {"actor": "..."} body of hold and release. An empty
// body or {} yields "", which the store records as "system". It writes the error response
// and returns false when the body is not a JSON object with a string actor.
func (s *Server) decodeOptionalActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "READ_ERROR", "Failed to read request body")
		return "", false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return "", true
	}
	var payload struct {
		Actor string `json:"actor"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "Request body must be a JSON object with an optional string actor")
		return "", false
	}
	return payload.Actor, true
}

// handleHold handles POST /tasks/{id}/hold to pin a task out of automated flow. The body is
// optional: {"actor": "..."}.
func (s *Server) handleHold(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	actor, ok := s.decodeOptionalActor(w, r)
	if !ok {
		return
	}

	task, err := s.store.HoldTask(r.Context(), taskID, actor)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "HOLD_ERROR", "Failed to hold task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleBeginLanding handles POST /tasks/{id}/landing: `odonian approve` reserves an approved
// local_commit task to land the work reviewed in a given round. Body:
// {"review_round": N, "commit": "<sha>", "attempt": "<approve attempt token>"}.
func (s *Server) handleBeginLanding(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		ReviewRound int    `json:"review_round"`
		Commit      string `json:"commit"`
		Attempt     string `json:"attempt"`
	}
	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}
	if payload.ReviewRound < 1 || strings.TrimSpace(payload.Commit) == "" || strings.TrimSpace(payload.Attempt) == "" {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_LANDING", "review_round (>= 1), commit, and attempt are required")
		return
	}

	err := s.store.BeginLanding(r.Context(), taskID, payload.ReviewRound, payload.Commit, payload.Attempt)
	var conflictErr *store.ConflictError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
	case errors.As(err, &conflictErr):
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "LANDING_ERROR", "Failed to reserve task for landing")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleCompleteLanding handles POST /tasks/{id}/landing/complete: the approve attempt holding a
// task's landing reservation marks it done once the reviewed work is on its branch. Body:
// {"attempt": "<token>", "note": "..."}.
func (s *Server) handleCompleteLanding(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		Attempt string  `json:"attempt"`
		Note    *string `json:"note"`
	}
	if err := s.decodeJSON(w, r, &payload); err != nil {
		return // decodeJSON already wrote error response
	}
	if strings.TrimSpace(payload.Attempt) == "" {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_LANDING", "attempt is required")
		return
	}

	task, err := s.store.CompleteLanding(r.Context(), taskID, payload.Attempt, payload.Note)
	var conflictErr *store.ConflictError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
	case errors.As(err, &conflictErr):
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
	case errors.Is(err, store.ErrConflict):
		s.errorResponse(w, http.StatusConflict, "CONFLICT", "Transition is not allowed from the current state")
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "LANDING_ERROR", "Failed to complete landing")
	default:
		s.encodeJSON(w, http.StatusOK, task)
	}
}

// handleCancelLanding handles DELETE /tasks/{id}/landing?attempt=<token>: drop a landing
// reservation whose work never reached the branch, if that attempt still owns it.
func (s *Server) handleCancelLanding(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}
	attempt := strings.TrimSpace(r.URL.Query().Get("attempt"))
	if attempt == "" {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_LANDING", "the attempt query parameter is required")
		return
	}

	err := s.store.CancelLanding(r.Context(), taskID, attempt)
	var conflictErr *store.ConflictError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
	case errors.As(err, &conflictErr):
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "LANDING_ERROR", "Failed to cancel landing")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleRelease handles POST /tasks/{id}/release to restore normal automated flow. The body is optional: {"actor": "..."}.
func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	actor, ok := s.decodeOptionalActor(w, r)
	if !ok {
		return
	}

	task, err := s.store.ReleaseTask(r.Context(), taskID, actor, s.maxReviewRounds, s.escalationThresholds, s.researchEscalationThresholds, s.researchRoundBudget)
	if errors.Is(err, store.ErrNotFound) {
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "RELEASE_ERROR", "Failed to release task")
		return
	}

	s.encodeJSON(w, http.StatusOK, task)
}

// handleSetPriority handles POST /tasks/{id}/priority/set to set manual priority (1..1000).
// Body: {"action_key": "...", "priority": N, "actor": "...", "reason": "..."}.
func (s *Server) handleSetPriority(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		ActionKey string `json:"action_key"`
		Priority  *int64 `json:"priority"`
		Actor     string `json:"actor"`
		Reason    string `json:"reason"`
	}
	if err := s.decodeJSONStrict(w, r, &payload); err != nil {
		return
	}
	if payload.Priority == nil {
		s.errorResponse(w, http.StatusBadRequest, "JSON_DECODE_ERROR", "priority is required")
		return
	}

	change, err := s.store.SetTaskPriority(r.Context(), store.SetPriorityRequest{
		ActionKey: payload.ActionKey,
		TaskID:    taskID,
		Priority:  *payload.Priority,
		Actor:     payload.Actor,
		Reason:    payload.Reason,
	})
	var conflictErr *store.ConflictError
	var validationErr *store.ValidationError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
	case errors.As(err, &conflictErr):
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
	case errors.As(err, &validationErr):
		s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "PRIORITY_ERROR", "Failed to set priority")
	default:
		s.encodeJSON(w, http.StatusOK, change)
	}
}

// handleMoveToFront handles POST /tasks/{id}/priority/front to move a topic to front.
// Body: {"action_key": "...", "actor": "...", "reason": "..."}.
func (s *Server) handleMoveToFront(w http.ResponseWriter, r *http.Request) {
	taskID, ok := s.resolveTaskID(w, r)
	if !ok {
		return
	}

	var payload struct {
		ActionKey string `json:"action_key"`
		Actor     string `json:"actor"`
		Reason    string `json:"reason"`
	}
	if err := s.decodeJSONStrict(w, r, &payload); err != nil {
		return
	}

	change, err := s.store.MoveTaskToFront(r.Context(), store.FrontPriorityRequest{
		ActionKey: payload.ActionKey,
		TaskID:    taskID,
		Actor:     payload.Actor,
		Reason:    payload.Reason,
	})
	var conflictErr *store.ConflictError
	var validationErr *store.ValidationError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.errorResponse(w, http.StatusNotFound, "NOT_FOUND", "Task not found")
	case errors.As(err, &conflictErr):
		s.errorResponse(w, http.StatusConflict, conflictErr.Code, conflictErr.Message)
	case errors.As(err, &validationErr):
		s.errorResponse(w, http.StatusBadRequest, validationErr.Code, validationErr.Message)
	case err != nil:
		s.errorResponse(w, http.StatusInternalServerError, "PRIORITY_ERROR", "Failed to move to front")
	default:
		s.encodeJSON(w, http.StatusOK, change)
	}
}

// handleGetResearchPolicy handles GET /research/policy to read safe policy configuration.
func (s *Server) handleGetResearchPolicy(w http.ResponseWriter, r *http.Request) {
	pools, err := s.store.ListResearchPools(r.Context())
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "POLICY_ERROR", "Failed to read policy")
		return
	}

	poolConfigs := make([]map[string]interface{}, 0, len(pools))
	for _, p := range pools {
		poolConfigs = append(poolConfigs, map[string]interface{}{
			"account_id":          p.AccountID,
			"start_rate":          p.StartRate,
			"burst_capacity":      p.BurstCapacity,
			"concurrent_limit":    p.ConcurrentLimit,
			"completion_reserved": p.CompletionReserved,
		})
	}

	mode, err := s.store.GetResearchPolicyMode(r.Context())
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "POLICY_ERROR", "Failed to read policy mode")
		return
	}

	s.encodeJSON(w, http.StatusOK, map[string]interface{}{
		"mode":  string(mode),
		"pools": poolConfigs,
	})
}

// handleGetResearchStatus handles GET /research/status to read pool status without credentials.
func (s *Server) handleGetResearchStatus(w http.ResponseWriter, r *http.Request) {
	now := s.store.Now()
	pools, err := s.store.ListResearchPoolStates(r.Context(), now)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "STATUS_ERROR", "Failed to read status")
		return
	}

	poolStates := make([]map[string]interface{}, 0, len(pools))
	for _, p := range pools {
		poolStates = append(poolStates, map[string]interface{}{
			"account_id":        p.AccountID,
			"active":            p.Active,
			"active_completion": p.ActiveCompletion,
			"deferred":          p.Deferred,
			"tokens":            p.Tokens,
			"settled_at":        p.SettledAt,
		})
	}

	mode, err := s.store.GetResearchPolicyMode(r.Context())
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "STATUS_ERROR", "Failed to read policy mode")
		return
	}

	s.encodeJSON(w, http.StatusOK, map[string]interface{}{
		"mode":  string(mode),
		"pools": poolStates,
	})
}

// handleRenewResearchPermit handles POST /research/permits/{permit_id}/renew to extend a research attempt's lease.
func (s *Server) handleRenewResearchPermit(w http.ResponseWriter, r *http.Request) {
	permitID := r.PathValue("permit_id")
	if permitID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_PERMIT_ID", "permit_id path parameter is required")
		return
	}

	var payload struct {
		TaskID    string `json:"task_id"`
		Model     string `json:"model"`
		AgentID   string `json:"agent_id"`
		RequestID string `json:"request_id"`
		AttemptID string `json:"attempt_id"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return
	}

	// Validate required fields
	if payload.TaskID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_TASK_ID", "task_id is required")
		return
	}
	if payload.Model == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_MODEL", "model is required")
		return
	}
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_AGENT_ID", "agent_id is required")
		return
	}
	if payload.RequestID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_REQUEST_ID", "request_id is required")
		return
	}
	if payload.AttemptID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_ATTEMPT_ID", "attempt_id is required")
		return
	}

	now := s.store.Now()

	// Load permit to validate identities
	permit, _, err := s.store.GetResearchPermit(r.Context(), permitID)
	if errors.Is(err, store.ErrPermitNotFound) {
		s.errorResponse(w, http.StatusNotFound, "PERMIT_NOT_FOUND", "Research permit not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "RENEW_ERROR", "Failed to load research permit")
		return
	}

	// Validate identities
	if permit.TaskID != payload.TaskID || permit.Model != payload.Model || permit.AgentID != payload.AgentID || permit.RequestID != payload.RequestID {
		s.errorResponse(w, http.StatusConflict, "PERMIT_IDENTITY_MISMATCH", "Permit identity does not match the provided task, model, agent, or request")
		return
	}

	attempt, err := s.store.RenewResearchAttempt(r.Context(), now, permitID, payload.AttemptID, s.leaseTTL)
	if errors.Is(err, store.ErrPermitNotFound) {
		s.errorResponse(w, http.StatusNotFound, "PERMIT_NOT_FOUND", "Research permit not found")
		return
	}
	if errors.Is(err, store.ErrFenceMismatch) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_FENCED", "Attempt ID does not match the permit's current attempt")
		return
	}
	if errors.Is(err, store.ErrPermitExpired) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_EXPIRED", "Research attempt lease has expired")
		return
	}
	if errors.Is(err, store.ErrPermitFinalized) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_FINALIZED", "Research attempt is already finalized")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "RENEW_ERROR", "Failed to renew research attempt")
		return
	}

	s.encodeJSON(w, http.StatusOK, map[string]interface{}{
		"attempt": map[string]interface{}{
			"id":         attempt.ID,
			"permit_id":  attempt.PermitID,
			"task_id":    attempt.TaskID,
			"expires_at": attempt.ExpiresAt,
			"state":      attempt.State,
		},
	})
}

// handleFinalizeResearchPermit handles POST /research/permits/{permit_id}/finalize to end a research attempt.
func (s *Server) handleFinalizeResearchPermit(w http.ResponseWriter, r *http.Request) {
	permitID := r.PathValue("permit_id")
	if permitID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_PERMIT_ID", "permit_id path parameter is required")
		return
	}

	var payload struct {
		TaskID      string `json:"task_id"`
		Model       string `json:"model"`
		AgentID     string `json:"agent_id"`
		RequestID   string `json:"request_id"`
		AttemptID   string `json:"attempt_id"`
		ExitClass   string `json:"exit_class"`
		UsageTokens *int64 `json:"usage_tokens"`
	}

	if err := s.decodeJSON(w, r, &payload); err != nil {
		return
	}

	// Validate required fields
	if payload.TaskID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_TASK_ID", "task_id is required")
		return
	}
	if payload.Model == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_MODEL", "model is required")
		return
	}
	if payload.AgentID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_AGENT_ID", "agent_id is required")
		return
	}
	if payload.RequestID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_REQUEST_ID", "request_id is required")
		return
	}
	if payload.AttemptID == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_ATTEMPT_ID", "attempt_id is required")
		return
	}
	if payload.ExitClass == "" {
		s.errorResponse(w, http.StatusBadRequest, "MISSING_EXIT_CLASS", "exit_class is required")
		return
	}

	// Validate exit_class
	switch payload.ExitClass {
	case store.ExitCompleted, store.ExitFailed, store.ExitCancelled, store.ExitUnknown:
		// valid
	default:
		s.errorResponse(w, http.StatusBadRequest, "INVALID_EXIT_CLASS", "exit_class must be one of: completed, failed, cancelled, unknown")
		return
	}

	// Validate usage_tokens if provided
	if payload.UsageTokens != nil && *payload.UsageTokens < 0 {
		s.errorResponse(w, http.StatusBadRequest, "INVALID_USAGE_TOKENS", "usage_tokens must be non-negative")
		return
	}

	now := s.store.Now()

	// Load permit to validate identities
	permit, _, err := s.store.GetResearchPermit(r.Context(), permitID)
	if errors.Is(err, store.ErrPermitNotFound) {
		s.errorResponse(w, http.StatusNotFound, "PERMIT_NOT_FOUND", "Research permit not found")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "FINALIZE_ERROR", "Failed to load research permit")
		return
	}

	// Validate identities
	if permit.TaskID != payload.TaskID || permit.Model != payload.Model || permit.AgentID != payload.AgentID || permit.RequestID != payload.RequestID {
		s.errorResponse(w, http.StatusConflict, "PERMIT_IDENTITY_MISMATCH", "Permit identity does not match the provided task, model, agent, or request")
		return
	}

	attempt, err := s.store.FinalizeResearchAttempt(r.Context(), now, permitID, payload.AttemptID, payload.ExitClass, payload.UsageTokens)
	if errors.Is(err, store.ErrPermitNotFound) {
		s.errorResponse(w, http.StatusNotFound, "PERMIT_NOT_FOUND", "Research permit not found")
		return
	}
	if errors.Is(err, store.ErrFenceMismatch) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_FENCED", "Attempt ID does not match the permit's current attempt")
		return
	}
	if errors.Is(err, store.ErrPermitExpired) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_EXPIRED", "Research attempt lease has expired")
		return
	}
	if errors.Is(err, store.ErrPermitFinalized) {
		s.errorResponse(w, http.StatusConflict, "ATTEMPT_FINALIZED", "Research attempt is already finalized")
		return
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "FINALIZE_ERROR", "Failed to finalize research attempt")
		return
	}

	s.encodeJSON(w, http.StatusOK, map[string]interface{}{
		"attempt": map[string]interface{}{
			"id":         attempt.ID,
			"permit_id":  attempt.PermitID,
			"task_id":    attempt.TaskID,
			"state":      attempt.State,
			"exit_class": attempt.ExitClass,
		},
	})
}

// MCPHandlers returns the REST handlers the MCP tool adapter may call, keyed by route pattern.
// Each is wrapped by the latency logger but not by the static-token middleware: the MCP listener
// has already verified the caller. It is a fixed set; nothing else on the server is reachable.
func (s *Server) MCPHandlers() map[string]http.HandlerFunc {
	routes := map[string]http.HandlerFunc{
		"POST /projects/{id}/documents":   s.handleCreateDocument,
		"POST /projects/{id}/tasks":       s.handleCreateTasks,
		"GET /projects":                   s.handleListProjects,
		"GET /projects/{id}/documents":    s.handleListDocuments,
		"GET /projects/{id}/tasks":        s.handleListTasks,
		"GET /tasks/{id}":                 s.handleGetTask,
		"GET /tasks/{id}/events":          s.handleGetTaskEvents,
		"PATCH /tasks/{id}":               s.handleUpdateTask,
		"POST /tasks/{id}/promote":        s.handlePromoteTask,
		"POST /tasks/{id}/transition":     s.handleTransition,
		"POST /tasks/{id}/hold":           s.handleHold,
		"POST /tasks/{id}/release":        s.handleRelease,
		"POST /tasks/{id}/priority/set":   s.handleSetPriority,
		"POST /tasks/{id}/priority/front": s.handleMoveToFront,
	}
	for pattern, h := range routes {
		routes[pattern] = s.latencyLoggingWrapper(pattern, h)
	}
	return routes
}
