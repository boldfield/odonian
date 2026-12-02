package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boldfield/odonian/internal/policy"
	"github.com/boldfield/odonian/internal/store"
)

func defaultTestAllowedModels() []string {
	return []string{"haiku", "sonnet", "opus"}
}

func setupTestServer(t *testing.T, authToken string) *Server {
	// Use in-memory database for testing
	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	return New(s, authToken, 5*time.Minute, 5, nil, nil, 999999, false, 500, nil)
}

func setupTestServerWithThresholds(t *testing.T, authToken string, thresholds map[string]int) *Server {
	// Use in-memory database for testing
	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	return New(s, authToken, 5*time.Minute, 5, thresholds, nil, 999999, false, 500, nil)
}

func setupTestServerWithPprof(t *testing.T, authToken string, pprofEnabled bool) *Server {
	// Use in-memory database for testing
	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	return New(s, authToken, 5*time.Minute, 5, nil, nil, 999999, pprofEnabled, 500, nil)
}

// TestHealthzWithoutAuth verifies GET /healthz returns 200 without auth.
func TestHealthzWithoutAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	req := httptest.NewRequest("GET", "/healthz", nil)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]string
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if resp["status"] != "ok" {
		t.Errorf("expected status 'ok', got %q", resp["status"])
	}
}

// TestProtectedRouteWithoutAuth verifies a protected route returns 401 without auth.
func TestProtectedRouteWithoutAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	// Register a test protected handler
	server.mux.HandleFunc("GET /test-protected", server.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
	}))

	req := httptest.NewRequest("GET", "/test-protected", nil)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	code, ok := errObj["code"].(string)
	if !ok || code == "" {
		t.Errorf("error response missing 'code' field")
	}

	message, ok := errObj["message"].(string)
	if !ok || message == "" {
		t.Errorf("error response missing 'message' field")
	}
}

// TestProtectedRouteWithWrongToken verifies a protected route returns 401 with wrong token.
func TestProtectedRouteWithWrongToken(t *testing.T) {
	server := setupTestServer(t, "correct-token")

	// Register a test protected handler
	server.mux.HandleFunc("GET /test-protected", server.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
	}))

	req := httptest.NewRequest("GET", "/test-protected", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "INVALID_TOKEN" {
		t.Errorf("expected error code 'INVALID_TOKEN', got %q", code)
	}
}

// TestProtectedRouteWithCorrectToken verifies a protected route proceeds with correct token.
func TestProtectedRouteWithCorrectToken(t *testing.T) {
	server := setupTestServer(t, "correct-token")

	// Register a test protected handler
	server.mux.HandleFunc("GET /test-protected", server.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
	}))

	req := httptest.NewRequest("GET", "/test-protected", nil)
	req.Header.Set("Authorization", "Bearer correct-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]string
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if resp["result"] != "ok" {
		t.Errorf("expected result 'ok', got %q", resp["result"])
	}
}

// TestMalformedJSONResponse verifies that a malformed JSON body returns 400 with error envelope.
func TestMalformedJSONResponse(t *testing.T) {
	server := setupTestServer(t, "test-token")

	// Register a test protected handler that tries to decode JSON
	server.mux.HandleFunc("POST /test-json", server.authMiddleware(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]string
		if err := server.decodeJSON(w, r, &payload); err != nil {
			return // decodeJSON already wrote error response
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"result": "ok"})
	}))

	// Send malformed JSON
	body := []byte(`{"invalid json}`)
	req := httptest.NewRequest("POST", "/test-json", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", w.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "JSON_DECODE_ERROR" {
		t.Errorf("expected error code 'JSON_DECODE_ERROR', got %q", code)
	}
}

// TestCreateAndGetProjectRoundTrip verifies that creating and retrieving a project round-trips all fields.
func TestCreateAndGetProjectRoundTrip(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project
	createPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	createBody, _ := json.Marshal(createPayload)
	createReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(createBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", createW.Code)
	}

	var createResp store.Project
	if err := json.NewDecoder(createW.Body).Decode(&createResp); err != nil {
		t.Fatalf("failed to decode create response: %v", err)
	}

	// Verify created project fields
	if createResp.ID == "" {
		t.Error("created project missing id")
	}
	if createResp.Name != "test-project" {
		t.Errorf("expected name 'test-project', got %q", createResp.Name)
	}
	if createResp.Repo != "https://github.com/example/test-repo" {
		t.Errorf("expected repo 'https://github.com/example/test-repo', got %q", createResp.Repo)
	}
	if createResp.CreatedAt == "" {
		t.Error("created project missing created_at")
	}

	// Get the project
	getReq := httptest.NewRequest("GET", "/projects/"+createResp.ID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	if getW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", getW.Code)
	}

	var getResp store.Project
	if err := json.NewDecoder(getW.Body).Decode(&getResp); err != nil {
		t.Fatalf("failed to decode get response: %v", err)
	}

	// Verify retrieved project matches created project
	if getResp.ID != createResp.ID {
		t.Errorf("expected id %q, got %q", createResp.ID, getResp.ID)
	}
	if getResp.Name != createResp.Name {
		t.Errorf("expected name %q, got %q", createResp.Name, getResp.Name)
	}
	if getResp.Repo != createResp.Repo {
		t.Errorf("expected repo %q, got %q", createResp.Repo, getResp.Repo)
	}
	if getResp.CreatedAt != createResp.CreatedAt {
		t.Errorf("expected created_at %q, got %q", createResp.CreatedAt, getResp.CreatedAt)
	}
}

// TestGetProjectNotFound verifies that getting an unknown project returns 404.
func TestGetProjectNotFound(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	getReq := httptest.NewRequest("GET", "/projects/nonexistent-id", nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	if getW.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", getW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(getW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "NOT_FOUND" {
		t.Errorf("expected error code 'NOT_FOUND', got %q", code)
	}
}

// TestCreateProjectEmptyName verifies that creating a project with empty name returns 400.
func TestCreateProjectEmptyName(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	createPayload := map[string]string{
		"name": "",
		"repo": "https://github.com/example/test-repo",
	}
	createBody, _ := json.Marshal(createPayload)
	createReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(createBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", createW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(createW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "EMPTY_NAME" {
		t.Errorf("expected error code 'EMPTY_NAME', got %q", code)
	}
}

// TestCreateDocumentFeatureSpec verifies that registering a feature_spec and listing returns it.
func TestCreateDocumentFeatureSpec(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project first
	projectPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	projectBody, _ := json.Marshal(projectPayload)
	projectReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projectBody))
	projectReq.Header.Set("Authorization", authHeader)
	projectReq.Header.Set("Content-Type", "application/json")
	projectW := httptest.NewRecorder()
	server.mux.ServeHTTP(projectW, projectReq)

	var project store.Project
	json.NewDecoder(projectW.Body).Decode(&project)

	// Create a feature_spec document
	docPayload := map[string]interface{}{
		"kind":   "feature_spec",
		"title":  "Test Feature",
		"ref":    "docs/features/test.md",
		"commit": "abc123",
	}
	docBody, _ := json.Marshal(docPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(docBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", createW.Code)
	}

	var createdDoc store.Document
	if err := json.NewDecoder(createW.Body).Decode(&createdDoc); err != nil {
		t.Fatalf("failed to decode created document: %v", err)
	}

	if createdDoc.ID == "" {
		t.Error("created document missing id")
	}
	if createdDoc.Kind != "feature_spec" {
		t.Errorf("expected kind 'feature_spec', got %q", createdDoc.Kind)
	}
	if createdDoc.Title != "Test Feature" {
		t.Errorf("expected title 'Test Feature', got %q", createdDoc.Title)
	}

	// List documents
	listReq := httptest.NewRequest("GET", "/projects/"+project.ID+"/documents", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var docs []store.Document
	if err := json.NewDecoder(listW.Body).Decode(&docs); err != nil {
		t.Fatalf("failed to decode documents list: %v", err)
	}

	if len(docs) != 1 {
		t.Errorf("expected 1 document, got %d", len(docs))
	}
	if docs[0].ID != createdDoc.ID {
		t.Errorf("expected document id %q, got %q", createdDoc.ID, docs[0].ID)
	}
}

// TestSecondDesignConflict verifies that a second design for the same project returns 409.
func TestSecondDesignConflict(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project
	projectPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	projectBody, _ := json.Marshal(projectPayload)
	projectReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projectBody))
	projectReq.Header.Set("Authorization", authHeader)
	projectReq.Header.Set("Content-Type", "application/json")
	projectW := httptest.NewRecorder()
	server.mux.ServeHTTP(projectW, projectReq)

	var project store.Project
	json.NewDecoder(projectW.Body).Decode(&project)

	// Create first design document
	firstDocPayload := map[string]interface{}{
		"kind":  "design",
		"title": "Design Doc 1",
		"ref":   "DESIGN.md",
	}
	firstDocBody, _ := json.Marshal(firstDocPayload)
	firstReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(firstDocBody))
	firstReq.Header.Set("Authorization", authHeader)
	firstReq.Header.Set("Content-Type", "application/json")
	firstW := httptest.NewRecorder()
	server.mux.ServeHTTP(firstW, firstReq)

	if firstW.Code != http.StatusCreated {
		t.Errorf("expected first design to succeed with 201, got %d", firstW.Code)
	}

	// Try to create second design document
	secondDocPayload := map[string]interface{}{
		"kind":  "design",
		"title": "Design Doc 2",
		"ref":   "DESIGN2.md",
	}
	secondDocBody, _ := json.Marshal(secondDocPayload)
	secondReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(secondDocBody))
	secondReq.Header.Set("Authorization", authHeader)
	secondReq.Header.Set("Content-Type", "application/json")
	secondW := httptest.NewRecorder()
	server.mux.ServeHTTP(secondW, secondReq)

	if secondW.Code != http.StatusConflict {
		t.Errorf("expected second design to return 409, got %d", secondW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(secondW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "CONFLICT" {
		t.Errorf("expected error code 'CONFLICT', got %q", code)
	}
}

// TestInvalidDocumentKind verifies that an invalid kind returns 400.
func TestInvalidDocumentKind(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project
	projectPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	projectBody, _ := json.Marshal(projectPayload)
	projectReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projectBody))
	projectReq.Header.Set("Authorization", authHeader)
	projectReq.Header.Set("Content-Type", "application/json")
	projectW := httptest.NewRecorder()
	server.mux.ServeHTTP(projectW, projectReq)

	var project store.Project
	json.NewDecoder(projectW.Body).Decode(&project)

	// Try to create document with invalid kind
	docPayload := map[string]interface{}{
		"kind":  "invalid_kind",
		"title": "Test",
		"ref":   "test.md",
	}
	docBody, _ := json.Marshal(docPayload)
	docReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(docBody))
	docReq.Header.Set("Authorization", authHeader)
	docReq.Header.Set("Content-Type", "application/json")
	docW := httptest.NewRecorder()
	server.mux.ServeHTTP(docW, docReq)

	if docW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", docW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(docW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "INVALID_KIND" {
		t.Errorf("expected error code 'INVALID_KIND', got %q", code)
	}
}

// TestListDocumentsWithKindFilter verifies that the kind filter works.
func TestListDocumentsWithKindFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project
	projectPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	projectBody, _ := json.Marshal(projectPayload)
	projectReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projectBody))
	projectReq.Header.Set("Authorization", authHeader)
	projectReq.Header.Set("Content-Type", "application/json")
	projectW := httptest.NewRecorder()
	server.mux.ServeHTTP(projectW, projectReq)

	var project store.Project
	json.NewDecoder(projectW.Body).Decode(&project)

	// Create a design document
	designPayload := map[string]interface{}{
		"kind":  "design",
		"title": "Design",
		"ref":   "DESIGN.md",
	}
	designBody, _ := json.Marshal(designPayload)
	designReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(designBody))
	designReq.Header.Set("Authorization", authHeader)
	designReq.Header.Set("Content-Type", "application/json")
	designW := httptest.NewRecorder()
	server.mux.ServeHTTP(designW, designReq)

	// Create feature_spec documents
	for i := 1; i <= 2; i++ {
		featurePayload := map[string]interface{}{
			"kind":  "feature_spec",
			"title": "Feature " + string(rune(48+i)),
			"ref":   "docs/features/f" + string(rune(48+i)) + ".md",
		}
		featureBody, _ := json.Marshal(featurePayload)
		featureReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(featureBody))
		featureReq.Header.Set("Authorization", authHeader)
		featureReq.Header.Set("Content-Type", "application/json")
		featureW := httptest.NewRecorder()
		server.mux.ServeHTTP(featureW, featureReq)
	}

	// List all documents
	allReq := httptest.NewRequest("GET", "/projects/"+project.ID+"/documents", nil)
	allReq.Header.Set("Authorization", authHeader)
	allW := httptest.NewRecorder()
	server.mux.ServeHTTP(allW, allReq)

	var allDocs []store.Document
	json.NewDecoder(allW.Body).Decode(&allDocs)
	if len(allDocs) != 3 {
		t.Errorf("expected 3 total documents, got %d", len(allDocs))
	}

	// List only feature_spec documents
	filterReq := httptest.NewRequest("GET", "/projects/"+project.ID+"/documents?kind=feature_spec", nil)
	filterReq.Header.Set("Authorization", authHeader)
	filterW := httptest.NewRecorder()
	server.mux.ServeHTTP(filterW, filterReq)

	var filteredDocs []store.Document
	json.NewDecoder(filterW.Body).Decode(&filteredDocs)
	if len(filteredDocs) != 2 {
		t.Errorf("expected 2 feature_spec documents, got %d", len(filteredDocs))
	}
	for _, doc := range filteredDocs {
		if doc.Kind != "feature_spec" {
			t.Errorf("expected kind 'feature_spec', got %q", doc.Kind)
		}
	}

	// List only design documents
	designFilterReq := httptest.NewRequest("GET", "/projects/"+project.ID+"/documents?kind=design", nil)
	designFilterReq.Header.Set("Authorization", authHeader)
	designFilterW := httptest.NewRecorder()
	server.mux.ServeHTTP(designFilterW, designFilterReq)

	var designDocs []store.Document
	json.NewDecoder(designFilterW.Body).Decode(&designDocs)
	if len(designDocs) != 1 {
		t.Errorf("expected 1 design document, got %d", len(designDocs))
	}
}

// Helper to create project and document for task tests
func setupProjectAndDocument(t *testing.T, server *Server, authHeader string) (string, string) {
	// Create a project
	projectPayload := map[string]string{
		"name": "test-project",
		"repo": "https://github.com/example/test-repo",
	}
	projectBody, _ := json.Marshal(projectPayload)
	projectReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projectBody))
	projectReq.Header.Set("Authorization", authHeader)
	projectReq.Header.Set("Content-Type", "application/json")
	projectW := httptest.NewRecorder()
	server.mux.ServeHTTP(projectW, projectReq)

	var project store.Project
	json.NewDecoder(projectW.Body).Decode(&project)

	// Create a document
	docPayload := map[string]interface{}{
		"kind":  "design",
		"title": "Design",
		"ref":   "DESIGN.md",
	}
	docBody, _ := json.Marshal(docPayload)
	docReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/documents", bytes.NewReader(docBody))
	docReq.Header.Set("Authorization", authHeader)
	docReq.Header.Set("Content-Type", "application/json")
	docW := httptest.NewRecorder()
	server.mux.ServeHTTP(docW, docReq)

	var doc store.Document
	json.NewDecoder(docW.Body).Decode(&doc)

	return project.ID, doc.ID
}

// TestGetTaskPrefixResolution verifies that GET /tasks/{id} accepts a unique
// 8-to-35-character id prefix (returning the resolved task), 404s when the
// prefix matches nothing or is shorter than 8 characters, and returns 409
// AMBIGUOUS_ID with the candidate ids in the response body when the prefix
// matches several tasks.
func TestGetTaskPrefixResolution(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	now := time.Now().UTC().Format(time.RFC3339)
	insertTask := func(id, title string) {
		if _, err := server.store.Conn().Exec(`
			INSERT INTO task (id, project_id, document_id, title, spec, state, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, id, projectID, docID, title, "spec", "backlog", now, now); err != nil {
			t.Fatalf("failed to insert task %s: %v", id, err)
		}
	}

	const (
		uniqueTaskID = "uniq-task-full-id-000001"
		ambiguousID1 = "ambig0001-task-full-a"
		ambiguousID2 = "ambig0001-task-full-b"
		uniquePfx    = "uniq-tas" // uniqueTaskID[:8]
		ambiguousPfx = "ambig0001"
	)

	insertTask(uniqueTaskID, "Unique Prefix Task")
	insertTask(ambiguousID1, "Ambiguous Task 1")
	insertTask(ambiguousID2, "Ambiguous Task 2")

	t.Run("unique prefix resolves", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/tasks/"+uniquePfx, nil)
		req.Header.Set("Authorization", authHeader)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var task store.TaskWithDepsAndLinks
		if err := json.NewDecoder(w.Body).Decode(&task); err != nil {
			t.Fatalf("failed to decode task: %v", err)
		}
		if task.ID != uniqueTaskID {
			t.Errorf("expected resolved id %s, got %s", uniqueTaskID, task.ID)
		}
	})

	t.Run("no match returns 404", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/tasks/zzzzzzzz", nil)
		req.Header.Set("Authorization", authHeader)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", w.Code)
		}
	})

	t.Run("short prefix returns 404", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/tasks/ambig", nil)
		req.Header.Set("Authorization", authHeader)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", w.Code)
		}
	})

	t.Run("ambiguous prefix returns 409 with candidates", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/tasks/"+ambiguousPfx, nil)
		req.Header.Set("Authorization", authHeader)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d: %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}
		errObj, ok := resp["error"].(map[string]interface{})
		if !ok {
			t.Fatalf("response missing 'error' field: %v", resp)
		}
		if code, _ := errObj["code"].(string); code != "AMBIGUOUS_ID" {
			t.Errorf("expected code AMBIGUOUS_ID, got %v", errObj["code"])
		}
		candidatesRaw, ok := errObj["candidates"].([]interface{})
		if !ok {
			t.Fatalf("expected candidates array in error response, got %v", errObj["candidates"])
		}
		candidates := make([]string, 0, len(candidatesRaw))
		for _, c := range candidatesRaw {
			s, _ := c.(string)
			candidates = append(candidates, s)
		}
		sort.Strings(candidates)
		want := []string{ambiguousID1, ambiguousID2}
		if len(candidates) != 2 || candidates[0] != want[0] || candidates[1] != want[1] {
			t.Errorf("expected candidates %v, got %v", want, candidates)
		}
	})
}

// TestTaskRoutePrefixResolution verifies that prefix resolution is wired through
// the operational /tasks/{id}/... routes, not just GET /tasks/{id}. It drives
// POST /tasks/{id}/claim — an exact-id store operation — with a unique prefix
// (must resolve and claim), an ambiguous prefix (must return 409 AMBIGUOUS_ID
// with candidates), and a no-match prefix (must return 404).
func TestTaskRoutePrefixResolution(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	now := time.Now().UTC().Format(time.RFC3339)
	insertReadyTask := func(id, title string) {
		if _, err := server.store.Conn().Exec(`
			INSERT INTO task (id, project_id, document_id, title, spec, state, model, held, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'ready', 'haiku', 0, ?, ?)
		`, id, projectID, docID, title, "spec", now, now); err != nil {
			t.Fatalf("failed to insert task %s: %v", id, err)
		}
	}

	const (
		uniqueTaskID = "clmuniq0-task-full-id-01"
		ambiguousID1 = "clmambg0-task-full-a"
		ambiguousID2 = "clmambg0-task-full-b"
		uniquePfx    = "clmuniq0" // uniqueTaskID[:8]
		ambiguousPfx = "clmambg0"
	)

	insertReadyTask(uniqueTaskID, "Claim Unique Prefix Task")
	insertReadyTask(ambiguousID1, "Claim Ambiguous Task 1")
	insertReadyTask(ambiguousID2, "Claim Ambiguous Task 2")

	claim := func(idOrPrefix string) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]string{"agent_id": "test-agent", "model": "haiku"})
		req := httptest.NewRequest("POST", "/tasks/"+idOrPrefix+"/claim", bytes.NewReader(payload))
		req.Header.Set("Authorization", authHeader)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)
		return w
	}

	t.Run("unique prefix resolves and claims", func(t *testing.T) {
		w := claim(uniquePfx)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 claiming by unique prefix, got %d: %s", w.Code, w.Body.String())
		}
		var claimed store.Task
		if err := json.NewDecoder(w.Body).Decode(&claimed); err != nil {
			t.Fatalf("failed to decode claimed task: %v", err)
		}
		if claimed.ID != uniqueTaskID {
			t.Errorf("expected resolved id %s, got %s", uniqueTaskID, claimed.ID)
		}
		if claimed.State != "in_progress" {
			t.Errorf("expected state in_progress after claim, got %s", claimed.State)
		}
	})

	t.Run("no match returns 404", func(t *testing.T) {
		w := claim("zzzzzzzz")
		if w.Code != http.StatusNotFound {
			t.Errorf("expected 404 claiming by non-matching prefix, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("ambiguous prefix returns 409 with candidates", func(t *testing.T) {
		w := claim(ambiguousPfx)
		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409 claiming by ambiguous prefix, got %d: %s", w.Code, w.Body.String())
		}
		var resp map[string]interface{}
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}
		errObj, ok := resp["error"].(map[string]interface{})
		if !ok {
			t.Fatalf("response missing 'error' field: %v", resp)
		}
		if code, _ := errObj["code"].(string); code != "AMBIGUOUS_ID" {
			t.Errorf("expected code AMBIGUOUS_ID, got %v", errObj["code"])
		}
		candidatesRaw, ok := errObj["candidates"].([]interface{})
		if !ok {
			t.Fatalf("expected candidates array in error response, got %v", errObj["candidates"])
		}
		candidates := make([]string, 0, len(candidatesRaw))
		for _, c := range candidatesRaw {
			s, _ := c.(string)
			candidates = append(candidates, s)
		}
		sort.Strings(candidates)
		want := []string{ambiguousID1, ambiguousID2}
		if len(candidates) != 2 || candidates[0] != want[0] || candidates[1] != want[1] {
			t.Errorf("expected candidates %v, got %v", want, candidates)
		}
	})
}

// TestBulkCreateTasksWithIntraBatchDependency verifies bulk create persists tasks and edges.
func TestBulkCreateTasksWithIntraBatchDependency(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Bulk create two tasks where B depends on A (via A's batch key)
	taskPayload := []store.TaskInput{
		{
			Key:        "task-a",
			Title:      "Task A",
			Spec:       "Spec A",
			DocumentID: docID,
			DependsOn:  []string{},
		},
		{
			Key:        "task-b",
			Title:      "Task B",
			Spec:       "Spec B",
			DocumentID: docID,
			DependsOn:  []string{"task-a"},
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", w.Code)
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode created tasks: %v", err)
	}

	if len(createdTasks) != 2 {
		t.Errorf("expected 2 created tasks, got %d", len(createdTasks))
	}

	if createdTasks[0].Title != "Task A" || createdTasks[1].Title != "Task B" {
		t.Error("task titles do not match")
	}

	taskAID := createdTasks[0].ID
	taskBID := createdTasks[1].ID

	// Get Task B and verify its dependency on Task A
	getReq := httptest.NewRequest("GET", "/tasks/"+taskBID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	if getW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", getW.Code)
	}

	var taskB store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&taskB); err != nil {
		t.Fatalf("failed to decode task B: %v", err)
	}

	if len(taskB.DependsOn) != 1 || taskB.DependsOn[0] != taskAID {
		t.Errorf("expected task B to depend on %q, got %v", taskAID, taskB.DependsOn)
	}

	// Verify both tasks are in backlog state
	if createdTasks[0].State != "backlog" || createdTasks[1].State != "backlog" {
		t.Error("tasks not in backlog state")
	}
}

// TestListTasksWithStateFilter verifies state filter works.
func TestListTasksWithStateFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create two tasks
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "Spec 1",
			DocumentID: docID,
		},
		{
			Title:      "Task 2",
			Spec:       "Spec 2",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	// List with state=backlog filter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?state=backlog", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 2 {
		t.Errorf("expected 2 backlog tasks, got %d", len(tasks))
	}

	for _, task := range tasks {
		if task.State != "backlog" {
			t.Errorf("expected task state 'backlog', got %q", task.State)
		}
	}
}

// TestClaimableFilterExcludesUnfinishedDeps verifies a task with unfinished dependencies is excluded.
func TestClaimableFilterExcludesUnfinishedDeps(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create two tasks where B depends on A
	taskPayload := []store.TaskInput{
		{
			Key:        "task-a",
			Title:      "Task A",
			Spec:       "Spec A",
			DocumentID: docID,
		},
		{
			Key:        "task-b",
			Title:      "Task B",
			Spec:       "Spec B",
			DocumentID: docID,
			DependsOn:  []string{"task-a"},
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskAID := createdTasks[0].ID
	taskBID := createdTasks[1].ID

	// Update both to state=ready (directly in store for test setup)
	conn := server.store.Conn()
	_, err := conn.ExecContext(context.Background(), "UPDATE task SET state = 'ready' WHERE id IN (?, ?)", taskAID, taskBID)
	if err != nil {
		t.Fatalf("failed to promote tasks: %v", err)
	}

	// Query with claimable=true — A should be claimable (no deps, ready), B should NOT be (A not done)
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?claimable=true", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var claimableTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&claimableTasks)

	// Only A should be claimable (no deps, in ready state)
	if len(claimableTasks) != 1 {
		t.Errorf("expected 1 claimable task (A), got %d", len(claimableTasks))
	}
	if claimableTasks[0].ID != taskAID {
		t.Errorf("expected task A to be claimable, got %q", claimableTasks[0].ID)
	}

	// Now mark A as done
	_, err = conn.ExecContext(context.Background(), "UPDATE task SET state = 'done' WHERE id = ?", taskAID)
	if err != nil {
		t.Fatalf("failed to mark task A as done: %v", err)
	}

	// Query again — B should now be claimable (A is done, B is ready)
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?claimable=true", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	var claimableTasks2 []store.Task
	json.NewDecoder(listW2.Body).Decode(&claimableTasks2)

	if len(claimableTasks2) != 1 {
		t.Errorf("expected 1 claimable task (B with A done), got %d", len(claimableTasks2))
	}
	if claimableTasks2[0].ID != taskBID {
		t.Errorf("expected task B to be claimable, got %q", claimableTasks2[0].ID)
	}
}

// TestListTasksWithModelFilter verifies model filter works.
func TestListTasksWithModelFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks with different models
	taskPayload := []store.TaskInput{
		{
			Title:      "Haiku Task",
			Spec:       "Spec 1",
			DocumentID: docID,
			Model:      "haiku",
		},
		{
			Title:      "Sonnet Task",
			Spec:       "Spec 2",
			DocumentID: docID,
			Model:      "sonnet",
		},
		{
			Title:      "Opus Task",
			Spec:       "Spec 3",
			DocumentID: docID,
			Model:      "opus",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	// List with model=haiku filter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?model=haiku", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 haiku task, got %d", len(tasks))
	}

	if tasks[0].Model != "haiku" {
		t.Errorf("expected model 'haiku', got %q", tasks[0].Model)
	}

	// List with model=sonnet filter
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?model=sonnet", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	var tasks2 []store.Task
	if err := json.NewDecoder(listW2.Body).Decode(&tasks2); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks2) != 1 {
		t.Errorf("expected 1 sonnet task, got %d", len(tasks2))
	}

	if tasks2[0].Model != "sonnet" {
		t.Errorf("expected model 'sonnet', got %q", tasks2[0].Model)
	}
}

// TestListTasksWithModelAndClaimableFilters verifies model and claimable filters compose.
func TestListTasksWithModelAndClaimableFilters(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks with different models
	taskPayload := []store.TaskInput{
		{
			Title:      "Haiku Task 1",
			Spec:       "Spec 1",
			DocumentID: docID,
			Model:      "haiku",
		},
		{
			Title:      "Haiku Task 2",
			Spec:       "Spec 2",
			DocumentID: docID,
			Model:      "haiku",
		},
		{
			Title:      "Sonnet Task",
			Spec:       "Spec 3",
			DocumentID: docID,
			Model:      "sonnet",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)

	// Promote all tasks to ready state
	conn := server.store.Conn()
	for _, task := range createdTasks {
		_, err := conn.ExecContext(context.Background(), "UPDATE task SET state = 'ready' WHERE id = ?", task.ID)
		if err != nil {
			t.Fatalf("failed to promote task: %v", err)
		}
	}

	// List with model=haiku and claimable=true
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?model=haiku&claimable=true", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	// Should get 2 claimable haiku tasks and 0 sonnet tasks
	if len(tasks) != 2 {
		t.Errorf("expected 2 claimable haiku tasks, got %d", len(tasks))
	}

	for _, task := range tasks {
		if task.Model != "haiku" {
			t.Errorf("expected model 'haiku', got %q", task.Model)
		}
		if task.State != "ready" {
			t.Errorf("expected state 'ready', got %q", task.State)
		}
	}
}

// TestListTasksWithKindFilter verifies that the kind filter works.
func TestListTasksWithKindFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks (all default to implement kind)
	taskPayload := []store.TaskInput{
		{
			Title:      "Implement Task 1",
			Spec:       "Spec 1",
			DocumentID: docID,
		},
		{
			Title:      "Implement Task 2",
			Spec:       "Spec 2",
			DocumentID: docID,
		},
		{
			Title:      "Task to be Review",
			Spec:       "Spec 3",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", createW.Code)
	}

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)

	// Manually convert one task to review kind
	conn := server.store.Conn()
	reviewTaskID := createdTasks[2].ID
	_, err := conn.ExecContext(context.Background(), "UPDATE task SET kind = 'review' WHERE id = ?", reviewTaskID)
	if err != nil {
		t.Fatalf("failed to set task to review kind: %v", err)
	}

	// List with kind=implement filter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=implement", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 2 {
		t.Errorf("expected 2 implement tasks, got %d", len(tasks))
	}

	for _, task := range tasks {
		if task.Kind != "implement" {
			t.Errorf("expected kind 'implement', got %q", task.Kind)
		}
	}

	// List with kind=review filter
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	var reviewTasks []store.Task
	if err := json.NewDecoder(listW2.Body).Decode(&reviewTasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(reviewTasks) != 1 {
		t.Errorf("expected 1 review task, got %d", len(reviewTasks))
	}

	if reviewTasks[0].Kind != "review" {
		t.Errorf("expected kind 'review', got %q", reviewTasks[0].Kind)
	}
}

// TestListTasksWithKindAndModelFilters verifies that kind and model filters compose (AND).
func TestListTasksWithKindAndModelFilters(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks with different models
	taskPayload := []store.TaskInput{
		{
			Title:      "Opus Implement Task",
			Spec:       "Spec 1",
			DocumentID: docID,
			Model:      "opus",
		},
		{
			Title:      "Opus Task to be Review",
			Spec:       "Spec 2",
			DocumentID: docID,
			Model:      "opus",
		},
		{
			Title:      "Haiku Implement Task",
			Spec:       "Spec 3",
			DocumentID: docID,
			Model:      "haiku",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", createW.Code)
	}

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)

	// Manually convert one opus task to review kind
	conn := server.store.Conn()
	reviewTaskID := createdTasks[1].ID
	_, err := conn.ExecContext(context.Background(), "UPDATE task SET kind = 'review' WHERE id = ?", reviewTaskID)
	if err != nil {
		t.Fatalf("failed to set task to review kind: %v", err)
	}

	// List with model=opus and kind=review (should return only 1 task)
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?model=opus&kind=review", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 task (opus review), got %d", len(tasks))
	}

	if tasks[0].Model != "opus" || tasks[0].Kind != "review" {
		t.Errorf("expected model='opus' and kind='review', got model=%q, kind=%q", tasks[0].Model, tasks[0].Kind)
	}

	// List with model=opus (no kind filter) - should return 2 opus tasks of any kind
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?model=opus", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	var opusTasks []store.Task
	if err := json.NewDecoder(listW2.Body).Decode(&opusTasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(opusTasks) != 2 {
		t.Errorf("expected 2 opus tasks (no kind filter), got %d", len(opusTasks))
	}
}

// TestListTasksNoKindFilter verifies that omitting kind returns all kinds (unchanged behavior).
func TestListTasksNoKindFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks (all default to implement kind)
	taskPayload := []store.TaskInput{
		{
			Title:      "Implement Task",
			Spec:       "Spec 1",
			DocumentID: docID,
		},
		{
			Title:      "Task to be Review",
			Spec:       "Spec 2",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", createW.Code)
	}

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)

	// Manually convert one task to review kind
	conn := server.store.Conn()
	reviewTaskID := createdTasks[1].ID
	_, err := conn.ExecContext(context.Background(), "UPDATE task SET kind = 'review' WHERE id = ?", reviewTaskID)
	if err != nil {
		t.Fatalf("failed to set task to review kind: %v", err)
	}

	// List without kind filter - should return both tasks
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 2 {
		t.Errorf("expected 2 tasks (no kind filter), got %d", len(tasks))
	}

	// Verify we got both kinds
	foundImplement := false
	foundReview := false
	for _, task := range tasks {
		if task.Kind == "implement" {
			foundImplement = true
		}
		if task.Kind == "review" {
			foundReview = true
		}
	}
	if !foundImplement {
		t.Error("expected to find an 'implement' task in results")
	}
	if !foundReview {
		t.Error("expected to find a 'review' task in results")
	}
}

// TestListTasksWithInvalidKind verifies that an invalid kind returns 400.
func TestListTasksWithInvalidKind(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, _ := setupProjectAndDocument(t, server, authHeader)

	// List with invalid kind filter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=invalid_kind", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", listW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(listW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "INVALID_KIND" {
		t.Errorf("expected error code 'INVALID_KIND', got %q", code)
	}
}

// TestCreateTasksUnknownDependency returns 400.
func TestCreateTasksUnknownDependency(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Try to create task with unknown dependency
	taskPayload := []store.TaskInput{
		{
			Title:      "Task A",
			Spec:       "Spec A",
			DocumentID: docID,
			DependsOn:  []string{"nonexistent-id"},
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", w.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	code, ok := errObj["code"].(string)
	if !ok || code != "UNKNOWN_DEPENDENCY" {
		t.Errorf("expected error code 'UNKNOWN_DEPENDENCY', got %q", code)
	}
}

// TestCreateTasksMissingDocumentID returns 400.
func TestCreateTasksMissingDocumentID(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, _ := setupProjectAndDocument(t, server, authHeader)

	// Try to create task without document_id
	taskPayload := []store.TaskInput{
		{
			Title: "Task A",
			Spec:  "Spec A",
			// Missing DocumentID
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", w.Code)
	}
}

// TestCreateTasksAcceptsBuildTrack verifies CreateTasks accepts build track.
func TestCreateTasksAcceptsBuildTrack(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Build Track Task",
			Spec:       "Spec",
			DocumentID: docID,
			Track:      "build",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", w.Code)
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(createdTasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(createdTasks))
	}

	if createdTasks[0].Track != "build" {
		t.Errorf("expected track 'build', got %q", createdTasks[0].Track)
	}
}

// TestCreateTasksAcceptsDesignTrack verifies CreateTasks accepts design track.
func TestCreateTasksAcceptsDesignTrack(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Design Track Task",
			Spec:       "Spec",
			DocumentID: docID,
			Track:      "design",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", w.Code)
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(createdTasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(createdTasks))
	}

	if createdTasks[0].Track != "design" {
		t.Errorf("expected track 'design', got %q", createdTasks[0].Track)
	}
}

// TestCreateTasksAcceptsResearchTrack verifies CreateTasks accepts research track.
func TestCreateTasksAcceptsResearchTrack(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Research Track Task",
			Spec:       "Spec",
			DocumentID: docID,
			Track:      "research",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", w.Code)
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(createdTasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(createdTasks))
	}

	if createdTasks[0].Track != "research" {
		t.Errorf("expected track 'research', got %q", createdTasks[0].Track)
	}

	// Verify research track persists when retrieved via GET
	taskID := createdTasks[0].ID
	req = httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	req.Header.Set("Authorization", authHeader)
	w = httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var retrievedTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(w.Body).Decode(&retrievedTask); err != nil {
		t.Fatalf("failed to decode retrieved task: %v", err)
	}

	if retrievedTask.Track != "research" {
		t.Errorf("expected track 'research' after retrieval, got %q", retrievedTask.Track)
	}
}

// TestCreateTasksDefaultsTrackToBuild verifies CreateTasks defaults track to build when empty.
func TestCreateTasksDefaultsTrackToBuild(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Default Track Task",
			Spec:       "Spec",
			DocumentID: docID,
			// Track not specified - should default to build
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", w.Code)
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(w.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if len(createdTasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(createdTasks))
	}

	if createdTasks[0].Track != "build" {
		t.Errorf("expected track to default to 'build', got %q", createdTasks[0].Track)
	}
}

// TestCreateTasksRejectsUnknownTrack verifies CreateTasks rejects unknown track with UNKNOWN_TRACK error.
func TestCreateTasksRejectsUnknownTrack(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Unknown Track Task",
			Spec:       "Spec",
			DocumentID: docID,
			Track:      "testing",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", w.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	code, ok := errObj["code"].(string)
	if !ok || code != "UNKNOWN_TRACK" {
		t.Errorf("expected error code 'UNKNOWN_TRACK', got %q", code)
	}
}

// TestPromoteTaskBacklogToReady verifies promoting a backlog task to ready succeeds.
func TestPromoteTaskBacklogToReady(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a backlog task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task to Promote",
			Spec:       "Promote this task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Verify task is in backlog state
	if createdTasks[0].State != "backlog" {
		t.Errorf("expected initial state 'backlog', got %q", createdTasks[0].State)
	}

	// Promote the task
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	if promoteW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", promoteW.Code)
	}

	var promotedTask store.Task
	if err := json.NewDecoder(promoteW.Body).Decode(&promotedTask); err != nil {
		t.Fatalf("failed to decode promoted task: %v", err)
	}

	// Verify state changed to ready
	if promotedTask.State != "ready" {
		t.Errorf("expected state 'ready', got %q", promotedTask.State)
	}
	if promotedTask.ID != taskID {
		t.Errorf("expected task id %q, got %q", taskID, promotedTask.ID)
	}
}

// TestPromoteTaskNotInBacklog verifies promoting a non-backlog task returns 409.
func TestPromoteTaskNotInBacklog(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a backlog task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task",
			Spec:       "Spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// First promotion: backlog -> ready
	promoteReq1 := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq1.Header.Set("Authorization", authHeader)
	promoteW1 := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW1, promoteReq1)

	if promoteW1.Code != http.StatusOK {
		t.Errorf("expected first promotion to succeed with 200, got %d", promoteW1.Code)
	}

	// Second promotion: already in ready, should fail
	promoteReq2 := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq2.Header.Set("Authorization", authHeader)
	promoteW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW2, promoteReq2)

	if promoteW2.Code != http.StatusConflict {
		t.Errorf("expected second promotion to return 409, got %d", promoteW2.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(promoteW2.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "CONFLICT" {
		t.Errorf("expected error code 'CONFLICT', got %q", code)
	}
}

// TestPromoteTaskUnknownID verifies promoting an unknown task returns 404.
func TestPromoteTaskUnknownID(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	promoteReq := httptest.NewRequest("POST", "/tasks/nonexistent-id/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	if promoteW.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", promoteW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(promoteW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "NOT_FOUND" {
		t.Errorf("expected error code 'NOT_FOUND', got %q", code)
	}
}

// TestPromoteTaskAppendsTransitionEvent verifies that promoting a task creates a transition event.
func TestPromoteTaskAppendsTransitionEvent(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a backlog task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task for Event",
			Spec:       "Check events",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote the task
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	if promoteW.Code != http.StatusOK {
		t.Errorf("expected promotion to succeed with 200, got %d", promoteW.Code)
	}

	// Get the task with events
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var taskWithDeps store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&taskWithDeps); err != nil {
		t.Fatalf("failed to decode task: %v", err)
	}

	// Fetch events directly from the store
	events, err := server.store.ListEvents(context.Background(), taskID)
	if err != nil {
		t.Fatalf("failed to list events: %v", err)
	}

	if len(events) == 0 {
		t.Errorf("expected at least 1 event (transition), got %d", len(events))
	}

	// Verify the transition event
	transitionFound := false
	for _, event := range events {
		if event.Kind == "transition" && event.Actor == "system" {
			transitionFound = true
			if event.Note == nil || *event.Note != "backlog->ready" {
				t.Errorf("expected transition note 'backlog->ready', got %v", event.Note)
			}
		}
	}

	if !transitionFound {
		t.Error("transition event not found")
	}
}

// TestPromoteTaskRequiresAuth verifies promote endpoint requires auth.
func TestPromoteTaskRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	promoteReq := httptest.NewRequest("POST", "/tasks/some-id/promote", nil)
	// No Authorization header
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	if promoteW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", promoteW.Code)
	}
}

// Helper to set up a project, document, and an in_progress task with a lease
func setupClaimedTask(t *testing.T, server *Server, authHeader string) (string, *string) {
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task to Claim",
			Spec:       "Test task for claiming",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote the task to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Claim the task
	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim task: got status %d", claimW.Code)
	}

	var claimedTask store.Task
	json.NewDecoder(claimW.Body).Decode(&claimedTask)

	return taskID, claimedTask.LeaseExpiresAt
}

// setupClaimedReviewTask creates and submits an implement task (spawning a review
// task), then claims that review task. It returns the claimed review task's id and
// the parent implement task's id.
func setupClaimedReviewTask(t *testing.T, server *Server, authHeader string) (string, string) {
	t.Helper()

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:        "Implement feature",
			Spec:         "Do the thing",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus"},
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "agent-1", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)
	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim implement task: got status %d", claimW.Code)
	}

	submitPayload := map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Implemented",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)
	if submitW.Code != http.StatusOK {
		t.Fatalf("failed to submit implement task: got status %d; body: %s", submitW.Code, submitW.Body.String())
	}

	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var allTasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&allTasks); err != nil {
		t.Fatalf("failed to decode task list: %v", err)
	}

	var reviewTaskID string
	for _, task := range allTasks {
		if task.Kind == "review" && task.TargetTaskID != nil && *task.TargetTaskID == taskID {
			reviewTaskID = task.ID
			break
		}
	}
	if reviewTaskID == "" {
		t.Fatalf("review task not found")
	}

	reviewClaimPayload := map[string]string{"agent_id": "opus-reviewer", "model": "opus"}
	reviewClaimBody, _ := json.Marshal(reviewClaimPayload)
	reviewClaimReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/claim", bytes.NewReader(reviewClaimBody))
	reviewClaimReq.Header.Set("Authorization", authHeader)
	reviewClaimReq.Header.Set("Content-Type", "application/json")
	reviewClaimW := httptest.NewRecorder()
	server.mux.ServeHTTP(reviewClaimW, reviewClaimReq)
	if reviewClaimW.Code != http.StatusOK {
		t.Fatalf("failed to claim review task: got status %d", reviewClaimW.Code)
	}

	return reviewTaskID, taskID
}

// TestHeartbeatExtendsLease verifies that heartbeat by the assignee extends the lease.
func TestHeartbeatExtendsLease(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID, oldLeaseExpiry := setupClaimedTask(t, server, authHeader)

	// Small sleep to ensure time passes and new timestamp will be > old
	time.Sleep(10 * time.Millisecond)

	// Heartbeat the task with the same agent
	heartbeatPayload := map[string]string{"agent_id": "test-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", heartbeatW.Code)
	}

	var heartbeatTask store.Task
	if err := json.NewDecoder(heartbeatW.Body).Decode(&heartbeatTask); err != nil {
		t.Fatalf("failed to decode heartbeat response: %v", err)
	}

	// Verify lease was extended
	if heartbeatTask.LeaseExpiresAt == nil {
		t.Fatal("lease_expires_at is nil after heartbeat")
	}
	if oldLeaseExpiry == nil {
		t.Fatal("old lease_expires_at is nil")
	}
	if *heartbeatTask.LeaseExpiresAt <= *oldLeaseExpiry {
		t.Errorf("new lease expiry (%q) not greater than old (%q)", *heartbeatTask.LeaseExpiresAt, *oldLeaseExpiry)
	}
}

// TestHeartbeatByDifferentAgentReturns409 verifies that heartbeat by a non-assignee returns 409.
func TestHeartbeatByDifferentAgentReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Heartbeat with a different agent ID
	heartbeatPayload := map[string]string{"agent_id": "different-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", heartbeatW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(heartbeatW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "CONFLICT" {
		t.Errorf("expected error code 'CONFLICT', got %q", code)
	}
}

// TestHeartbeatOnNotInProgressReturns409 verifies that heartbeat on non-in_progress task returns 409.
func TestHeartbeatOnNotInProgressReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task but keep it in backlog (don't promote/claim)
	taskPayload := []store.TaskInput{
		{
			Title:      "Backlog Task",
			Spec:       "This stays in backlog",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to heartbeat a backlog task
	heartbeatPayload := map[string]string{"agent_id": "test-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", heartbeatW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(heartbeatW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "CONFLICT" {
		t.Errorf("expected error code 'CONFLICT', got %q", code)
	}
}

// TestHeartbeatUnknownTaskReturns404 verifies that heartbeat on unknown task returns 404.
func TestHeartbeatUnknownTaskReturns404(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	heartbeatPayload := map[string]string{"agent_id": "test-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/nonexistent-id/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", heartbeatW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(heartbeatW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "NOT_FOUND" {
		t.Errorf("expected error code 'NOT_FOUND', got %q", code)
	}
}

// TestHeartbeatEmptyAgentIDReturns400 verifies that empty agent_id returns 400.
func TestHeartbeatEmptyAgentIDReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Heartbeat with empty agent_id
	heartbeatPayload := map[string]string{"agent_id": ""}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", heartbeatW.Code)
	}

	var errResp map[string]interface{}
	if err := json.NewDecoder(heartbeatW.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}

	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field")
	}

	if code, ok := errObj["code"].(string); !ok || code != "EMPTY_AGENT_ID" {
		t.Errorf("expected error code 'EMPTY_AGENT_ID', got %q", code)
	}
}

// TestHeartbeatDoesNotAppendEvent verifies that a heartbeat does NOT append an event.
func TestHeartbeatDoesNotAppendEvent(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Get events before heartbeat
	eventsBefore, err := server.store.ListEvents(context.Background(), taskID)
	if err != nil {
		t.Fatalf("failed to list events before heartbeat: %v", err)
	}

	// Heartbeat the task
	heartbeatPayload := map[string]string{"agent_id": "test-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/heartbeat", bytes.NewReader(heartbeatBody))
	heartbeatReq.Header.Set("Authorization", authHeader)
	heartbeatReq.Header.Set("Content-Type", "application/json")
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", heartbeatW.Code)
	}

	// Get events after heartbeat
	eventsAfter, err := server.store.ListEvents(context.Background(), taskID)
	if err != nil {
		t.Fatalf("failed to list events after heartbeat: %v", err)
	}

	// Verify no new event was appended for heartbeat
	if len(eventsAfter) != len(eventsBefore) {
		t.Errorf("expected same number of events after heartbeat, got %d before and %d after", len(eventsBefore), len(eventsAfter))
	}

	// Verify no heartbeat event exists
	for _, event := range eventsAfter {
		if event.Kind == "heartbeat" {
			t.Error("unexpected heartbeat event found in events")
		}
	}
}

// TestHeartbeatRequiresAuth verifies that heartbeat endpoint requires auth.
func TestHeartbeatRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	heartbeatPayload := map[string]string{"agent_id": "test-agent"}
	heartbeatBody, _ := json.Marshal(heartbeatPayload)
	heartbeatReq := httptest.NewRequest("POST", "/tasks/some-id/heartbeat", bytes.NewReader(heartbeatBody))
	// No Authorization header
	heartbeatW := httptest.NewRecorder()
	server.mux.ServeHTTP(heartbeatW, heartbeatReq)

	if heartbeatW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", heartbeatW.Code)
	}
}

// TestSubmitTaskMovesToReviewAndPersistsLinks verifies that submit moves a task to review,
// stores the result, persists links, and clears the lease.
func TestSubmitTaskMovesToReviewAndPersistsLinks(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Setup: project, document, and claimed task
	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Submit with a result and two links (pr and commit)
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed successfully",
		"links": []map[string]string{
			{"kind": "pr", "value": "https://github.com/repo/pull/123"},
			{"kind": "commit", "value": "abc123def456"},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", submitW.Code, submitW.Body.String())
	}

	var submittedTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(submitW.Body).Decode(&submittedTask); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify task state is review
	if submittedTask.State != "review" {
		t.Errorf("expected state 'review', got %q", submittedTask.State)
	}

	// Verify result is stored
	if submittedTask.Result == nil || *submittedTask.Result != "Work completed successfully" {
		t.Errorf("expected result 'Work completed successfully', got %v", submittedTask.Result)
	}

	// Verify lease is cleared (NULL)
	if submittedTask.LeaseExpiresAt != nil {
		t.Errorf("expected lease_expires_at to be NULL, got %v", submittedTask.LeaseExpiresAt)
	}

	// Verify links are persisted and returned
	if len(submittedTask.Links) != 2 {
		t.Fatalf("expected 2 links, got %d", len(submittedTask.Links))
	}

	// Check the first link (pr)
	found := false
	for _, link := range submittedTask.Links {
		if link.Kind == "pr" && link.Value == "https://github.com/repo/pull/123" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected link (pr, https://github.com/repo/pull/123) not found in response")
	}

	// Check the second link (commit)
	found = false
	for _, link := range submittedTask.Links {
		if link.Kind == "commit" && link.Value == "abc123def456" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected link (commit, abc123def456) not found in response")
	}

	// Verify links are retrievable via GET /tasks/{id}
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	if getW.Code != http.StatusOK {
		t.Fatalf("GET /tasks/{id} failed with status %d", getW.Code)
	}

	var retrievedTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&retrievedTask); err != nil {
		t.Fatalf("failed to decode GET response: %v", err)
	}

	if len(retrievedTask.Links) != 2 {
		t.Errorf("expected 2 links via GET, got %d", len(retrievedTask.Links))
	}

	// Verify links are queryable by (kind, value) via the store's Conn
	// For this test, we just verify they exist in the retrieved task
	linkFound := false
	for _, link := range retrievedTask.Links {
		if link.Kind == "pr" && link.Value == "https://github.com/repo/pull/123" {
			linkFound = true
			break
		}
	}
	if !linkFound {
		t.Errorf("link (pr, ...) not retrievable via GET")
	}
}

// TestSubmitByDifferentAgentReturns409 verifies that submit by a different agent returns 409.
func TestSubmitByDifferentAgentReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Setup: project, document, and claimed task
	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Try to submit with a different agent_id
	submitPayload := map[string]interface{}{
		"agent_id": "different-agent",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", submitW.Code)
	}
}

// TestSubmitFromNonInProgressReturns409 verifies that submit from a non-in_progress task returns 409.
func TestSubmitFromNonInProgressReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task (it starts in backlog)
	taskPayload := []store.TaskInput{
		{
			Title:      "Task in backlog",
			Spec:       "Test task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to submit without claiming (task is still in backlog, not in_progress)
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", submitW.Code)
	}
}

// TestSubmitUnknownTaskReturns404 verifies that submit on an unknown task returns 404.
func TestSubmitUnknownTaskReturns404(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/unknown-task-id/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", submitW.Code)
	}
}

// TestSubmitWithInvalidLinkKindReturns400 verifies that submit with an invalid link kind returns 400
// and nothing changes (task still in_progress, no links).
func TestSubmitWithInvalidLinkKindReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Setup: project, document, and claimed task
	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Try to submit with an invalid link kind
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed",
		"links": []map[string]string{
			{"kind": "invalid_kind", "value": "some-value"},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d; body: %s", submitW.Code, submitW.Body.String())
	}

	// Verify the error code is INVALID_LINK_KIND
	var errResp map[string]interface{}
	json.NewDecoder(submitW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "INVALID_LINK_KIND" {
		t.Errorf("expected error code 'INVALID_LINK_KIND', got %v", errObj["code"])
	}

	// Verify task is still in_progress and unchanged
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var task store.TaskWithDepsAndLinks
	json.NewDecoder(getW.Body).Decode(&task)

	if task.State != "in_progress" {
		t.Errorf("expected task to still be in_progress, got %q", task.State)
	}

	if len(task.Links) != 0 {
		t.Errorf("expected no links, but task has %d links", len(task.Links))
	}
}

// TestSubmitEmptyAgentIDReturns400 verifies that submit with empty agent_id returns 400.
func TestSubmitEmptyAgentIDReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task",
			Spec:       "Test task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Claim the task
	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Try to submit with empty agent_id
	submitPayload := map[string]interface{}{
		"agent_id": "",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", submitW.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(submitW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "EMPTY_AGENT_ID" {
		t.Errorf("expected error code 'EMPTY_AGENT_ID', got %v", errObj["code"])
	}
}

// TestSubmitReviewFindingsRoundTripThroughEvents verifies that a valid findings
// array submitted on a review task is stored on the parent's review event and is
// retrievable via GET /tasks/{id}/events.
func TestSubmitReviewFindingsRoundTripThroughEvents(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	reviewTaskID, parentTaskID := setupClaimedReviewTask(t, server, authHeader)

	submitPayload := map[string]interface{}{
		"agent_id": "opus-reviewer",
		"result":   "Mostly good, a couple of issues",
		"verdict":  "approve",
		"findings": []map[string]interface{}{
			{
				"id": "f1", "severity": "P2", "file": "src/main.go", "line": 42,
				"summary": "Issue one", "in_changed_text": true, "status": "new",
			},
			{
				"id": "f2", "severity": "P1", "file": "src/other.go", "line": 7,
				"summary": "Issue two", "in_changed_text": false, "status": "still_open", "prior_id": "old-1",
			},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", submitW.Code, submitW.Body.String())
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+parentTaskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	if eventsW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", eventsW.Code)
	}

	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode events: %v", err)
	}

	var reviewEvent *store.Event
	for i := range events {
		if events[i].Kind == "review" {
			reviewEvent = &events[i]
		}
	}
	if reviewEvent == nil {
		t.Fatalf("review event not found")
	}
	if reviewEvent.Findings == nil {
		t.Fatalf("expected findings on review event, got none")
	}

	var storedFindings []store.Finding
	if err := json.Unmarshal(*reviewEvent.Findings, &storedFindings); err != nil {
		t.Fatalf("failed to unmarshal stored findings: %v", err)
	}
	if len(storedFindings) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(storedFindings))
	}
	if storedFindings[0].ID != "f1" || storedFindings[0].Line != 42 || !storedFindings[0].InChangedText {
		t.Errorf("finding 0 round-tripped incorrectly: %+v", storedFindings[0])
	}
	if storedFindings[1].ID != "f2" || storedFindings[1].PriorID == nil || *storedFindings[1].PriorID != "old-1" {
		t.Errorf("finding 1 round-tripped incorrectly: %+v", storedFindings[1])
	}
}

// TestSubmitWithoutFindingsUnchanged verifies that a submission with no findings
// field behaves exactly as before: 200 OK and no findings stored on the event.
func TestSubmitWithoutFindingsUnchanged(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	reviewTaskID, parentTaskID := setupClaimedReviewTask(t, server, authHeader)

	submitPayload := map[string]interface{}{
		"agent_id": "opus-reviewer",
		"result":   "Looks good",
		"verdict":  "approve",
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", submitW.Code, submitW.Body.String())
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+parentTaskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode events: %v", err)
	}
	for _, e := range events {
		if e.Kind == "review" && e.Findings != nil {
			t.Errorf("expected no findings on review event, got %s", string(*e.Findings))
		}
	}
}

// TestSubmitFindingsTypeMismatchReturnsInvalidFindings verifies that findings with
// the wrong JSON type for a field return 400 INVALID_FINDINGS naming the field,
// instead of falling through to a generic JSON_DECODE_ERROR.
func TestSubmitFindingsTypeMismatchReturnsInvalidFindings(t *testing.T) {
	validFinding := map[string]interface{}{
		"id": "f1", "severity": "P2", "file": "src/main.go", "line": 42,
		"summary": "Issue one", "in_changed_text": true, "status": "new",
	}

	cases := []struct {
		name     string
		mutate   func(f map[string]interface{})
		wantCode string
	}{
		{"fractional line", func(f map[string]interface{}) { f["line"] = 1.5 }, "INVALID_FINDINGS"},
		{"huge line", func(f map[string]interface{}) { f["line"] = 1e30 }, "INVALID_FINDINGS"},
		{"non-string id", func(f map[string]interface{}) { f["id"] = 5 }, "INVALID_FINDINGS"},
		{"non-string severity", func(f map[string]interface{}) { f["severity"] = 2 }, "INVALID_FINDINGS"},
		{"missing in_changed_text", func(f map[string]interface{}) { delete(f, "in_changed_text") }, "INVALID_FINDINGS"},
		{"null in_changed_text", func(f map[string]interface{}) { f["in_changed_text"] = nil }, "INVALID_FINDINGS"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			authHeader := "Bearer test-token"
			reviewTaskID, _ := setupClaimedReviewTask(t, server, authHeader)

			finding := map[string]interface{}{}
			for k, v := range validFinding {
				finding[k] = v
			}
			tc.mutate(finding)

			submitPayload := map[string]interface{}{
				"agent_id": "opus-reviewer",
				"result":   "review",
				"verdict":  "approve",
				"findings": []map[string]interface{}{finding},
			}
			submitBody, _ := json.Marshal(submitPayload)
			submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
			submitReq.Header.Set("Authorization", authHeader)
			submitReq.Header.Set("Content-Type", "application/json")
			submitW := httptest.NewRecorder()
			server.mux.ServeHTTP(submitW, submitReq)

			if submitW.Code != http.StatusBadRequest {
				t.Fatalf("expected status 400, got %d; body: %s", submitW.Code, submitW.Body.String())
			}
			var errResp map[string]interface{}
			json.NewDecoder(submitW.Body).Decode(&errResp)
			errObj := errResp["error"].(map[string]interface{})
			if errObj["code"] != tc.wantCode {
				t.Errorf("expected error code %q, got %v (message: %v)", tc.wantCode, errObj["code"], errObj["message"])
			}
		})
	}
}

// TestSubmitFindingsOrderingNamesFirstInvalidField verifies that when findings[0]
// has a semantic error and findings[1] has a type error, the response names
// findings[0], not findings[1] — each finding is validated completely before
// validation moves to the next one.
func TestSubmitFindingsOrderingNamesFirstInvalidField(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	reviewTaskID, _ := setupClaimedReviewTask(t, server, authHeader)

	submitPayload := map[string]interface{}{
		"agent_id": "opus-reviewer",
		"result":   "review",
		"verdict":  "approve",
		"findings": []map[string]interface{}{
			{
				"id": "", "severity": "P2", "file": "src/main.go", "line": 1,
				"summary": "s", "in_changed_text": true, "status": "new",
			},
			{
				"id": "f2", "severity": "P2", "file": "src/main.go", "line": 1.5,
				"summary": "s", "in_changed_text": true, "status": "new",
			},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", submitW.Code, submitW.Body.String())
	}
	var errResp map[string]interface{}
	json.NewDecoder(submitW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "INVALID_FINDINGS" {
		t.Fatalf("expected error code INVALID_FINDINGS, got %v", errObj["code"])
	}
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "findings[0]") {
		t.Errorf("expected message to name findings[0], got %q", msg)
	}
}

// TestSubmitFindingsOnNonReviewTaskReturnsFindingsNotAllowed verifies that findings
// on a non-review task always return FINDINGS_NOT_ALLOWED, even when the findings
// payload is itself malformed — the kind gate takes precedence over format checks.
func TestSubmitFindingsOnNonReviewTaskReturnsFindingsNotAllowed(t *testing.T) {
	cases := []struct {
		name     string
		findings interface{}
	}{
		{"well-formed findings", []map[string]interface{}{
			{
				"id": "f1", "severity": "P2", "file": "src/main.go", "line": 1,
				"summary": "s", "in_changed_text": true, "status": "new",
			},
		}},
		{"malformed findings", []map[string]interface{}{{"id": ""}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			authHeader := "Bearer test-token"
			taskID, _ := setupClaimedTask(t, server, authHeader)

			submitPayload := map[string]interface{}{
				"agent_id": "test-agent",
				"result":   "Implemented",
				"findings": tc.findings,
			}
			submitBody, _ := json.Marshal(submitPayload)
			submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
			submitReq.Header.Set("Authorization", authHeader)
			submitReq.Header.Set("Content-Type", "application/json")
			submitW := httptest.NewRecorder()
			server.mux.ServeHTTP(submitW, submitReq)

			if submitW.Code != http.StatusBadRequest {
				t.Fatalf("expected status 400, got %d; body: %s", submitW.Code, submitW.Body.String())
			}
			var errResp map[string]interface{}
			json.NewDecoder(submitW.Body).Decode(&errResp)
			errObj := errResp["error"].(map[string]interface{})
			if errObj["code"] != "FINDINGS_NOT_ALLOWED" {
				t.Errorf("expected error code FINDINGS_NOT_ALLOWED, got %v (message: %v)", errObj["code"], errObj["message"])
			}
		})
	}
}

// TestSubmitFindingsPriorIdNullOnNewStatusReturnsInvalid verifies that an explicit
// prior_id:null is rejected the same as a present prior_id when status is "new" —
// the spec requires prior_id to be absent, not merely falsy, for new findings.
func TestSubmitFindingsPriorIdNullOnNewStatusReturnsInvalid(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	reviewTaskID, _ := setupClaimedReviewTask(t, server, authHeader)

	submitPayload := map[string]interface{}{
		"agent_id": "opus-reviewer",
		"result":   "review",
		"verdict":  "approve",
		"findings": []map[string]interface{}{
			{
				"id": "f1", "severity": "P2", "file": "src/main.go", "line": 42,
				"summary": "Issue", "in_changed_text": true, "status": "new", "prior_id": nil,
			},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", submitW.Code, submitW.Body.String())
	}
	var errResp map[string]interface{}
	json.NewDecoder(submitW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "INVALID_FINDINGS" {
		t.Errorf("expected error code INVALID_FINDINGS, got %v (message: %v)", errObj["code"], errObj["message"])
	}
}

// TestSubmitRequiresAuth verifies that submit endpoint requires auth.
func TestSubmitRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/some-id/submit", bytes.NewReader(submitBody))
	// No Authorization header
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", submitW.Code)
	}
}

// Helper to set up a task in review state (for review and transition tests).
func setupTaskInReview(t *testing.T, server *Server, authHeader string) string {
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task for Review",
			Spec:       "Test task for review",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote the task to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Claim the task
	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Submit the task to move it to review state
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Work completed",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("failed to submit task to review state: got status %d", submitW.Code)
	}

	return taskID
}

// TestReviewWithApproveVerdictSucceeds verifies that posting an approve review succeeds.
func TestReviewWithApproveVerdictSucceeds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Post an approve review
	reviewPayload := map[string]interface{}{
		"actor":   "reviewer-1",
		"verdict": "approve",
		"note":    "Looks good!",
	}
	reviewBody, _ := json.Marshal(reviewPayload)
	reviewReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/review", bytes.NewReader(reviewBody))
	reviewReq.Header.Set("Authorization", authHeader)
	reviewReq.Header.Set("Content-Type", "application/json")
	reviewW := httptest.NewRecorder()
	server.mux.ServeHTTP(reviewW, reviewReq)

	if reviewW.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d; body: %s", reviewW.Code, reviewW.Body.String())
	}

	var event store.Event
	if err := json.NewDecoder(reviewW.Body).Decode(&event); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify event details
	if event.TaskID != taskID {
		t.Errorf("expected task_id %q, got %q", taskID, event.TaskID)
	}
	if event.Actor != "reviewer-1" {
		t.Errorf("expected actor 'reviewer-1', got %q", event.Actor)
	}
	if event.Kind != "review" {
		t.Errorf("expected kind 'review', got %q", event.Kind)
	}
	if event.Verdict == nil || *event.Verdict != "approve" {
		t.Errorf("expected verdict 'approve', got %v", event.Verdict)
	}
	if event.Note == nil || *event.Note != "Looks good!" {
		t.Errorf("expected note 'Looks good!', got %v", event.Note)
	}
}

// TestTransitionToDoneAfterApproveSucceeds verifies that transition to done succeeds from approved state.
func TestTransitionToDoneAfterApproveSucceeds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Manually set task state to approved (simulating MR-9 verdict aggregation)
	_, err := server.store.Conn().ExecContext(context.Background(),
		"UPDATE task SET state = ? WHERE id = ?", "approved", taskID)
	if err != nil {
		t.Fatalf("failed to set task to approved: %v", err)
	}

	// Now transition from approved to done
	transitionPayload := map[string]interface{}{
		"to":   "done",
		"note": "Approved and merged to main",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", transitionW.Code, transitionW.Body.String())
	}

	var task store.Task
	if err := json.NewDecoder(transitionW.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if task.State != "done" {
		t.Errorf("expected state 'done', got %q", task.State)
	}
}

// TestTransitionFromReviewToDoneReturns409 verifies that transition to done from review state is no longer allowed.
func TestTransitionFromReviewToDoneReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Try to transition directly from review to done (should fail)
	transitionPayload := map[string]interface{}{
		"to": "done",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusConflict {
		t.Fatalf("expected status 409, got %d", transitionW.Code)
	}

	// Verify task state is still review
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var task store.TaskWithDepsAndLinks
	json.NewDecoder(getW.Body).Decode(&task)

	if task.State != "review" {
		t.Errorf("expected task to still be in 'review', got %q", task.State)
	}
}

func TestTransitionFromReviewToReadyReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Try to transition from review to ready (should fail, only allowed from approved)
	transitionPayload := map[string]interface{}{
		"to": "ready",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusConflict {
		t.Fatalf("expected status 409, got %d", transitionW.Code)
	}
}

// TestTransitionToReadyFromApprovedReturnsToClaimablePool verifies that transition to ready from approved allows reclaiming.
func TestTransitionToReadyFromApprovedReturnsToClaimablePool(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Manually set task state to approved (simulating MR-9 verdict aggregation)
	_, err := server.store.Conn().ExecContext(context.Background(),
		"UPDATE task SET state = ? WHERE id = ?", "approved", taskID)
	if err != nil {
		t.Fatalf("failed to set task to approved: %v", err)
	}

	// Transition back to ready from approved (human overrides approval for rework)
	transitionPayload := map[string]interface{}{
		"to":   "ready",
		"note": "Needs rework",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	if err := json.NewDecoder(transitionW.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if task.State != "ready" {
		t.Errorf("expected state 'ready', got %q", task.State)
	}

	// Verify it can be claimed again
	claimPayload := map[string]string{"agent_id": "test-agent-2", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	if claimW.Code != http.StatusOK {
		t.Errorf("expected claim to succeed (status 200), got %d", claimW.Code)
	}
}

// TestReviewOnNonReviewTaskReturns409 verifies that posting a review on a non-review task fails.
func TestReviewOnNonReviewTaskReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task but leave it in backlog (no promote, no claim)
	taskPayload := []store.TaskInput{
		{
			Title:      "Backlog Task",
			Spec:       "This stays in backlog",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to post a review on a backlog task
	reviewPayload := map[string]interface{}{
		"actor":   "reviewer",
		"verdict": "approve",
	}
	reviewBody, _ := json.Marshal(reviewPayload)
	reviewReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/review", bytes.NewReader(reviewBody))
	reviewReq.Header.Set("Authorization", authHeader)
	reviewReq.Header.Set("Content-Type", "application/json")
	reviewW := httptest.NewRecorder()
	server.mux.ServeHTTP(reviewW, reviewReq)

	if reviewW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", reviewW.Code)
	}
}

// TestReviewWithInvalidVerdictReturns400 verifies that posting a review with invalid verdict returns 400.
func TestReviewWithInvalidVerdictReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Post a review with invalid verdict
	reviewPayload := map[string]interface{}{
		"actor":   "reviewer",
		"verdict": "invalid-verdict",
	}
	reviewBody, _ := json.Marshal(reviewPayload)
	reviewReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/review", bytes.NewReader(reviewBody))
	reviewReq.Header.Set("Authorization", authHeader)
	reviewReq.Header.Set("Content-Type", "application/json")
	reviewW := httptest.NewRecorder()
	server.mux.ServeHTTP(reviewW, reviewReq)

	if reviewW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", reviewW.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(reviewW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "INVALID_VERDICT" {
		t.Errorf("expected error code 'INVALID_VERDICT', got %v", errObj["code"])
	}
}

// TestTransitionWithInvalidTargetStateReturns400 verifies that transition with invalid target state returns 400.
func TestTransitionWithInvalidTargetStateReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	taskID := setupTaskInReview(t, server, authHeader)

	// Try to transition to an invalid state
	transitionPayload := map[string]interface{}{
		"to": "invalid-state",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", transitionW.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(transitionW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "INVALID_TARGET_STATE" {
		t.Errorf("expected error code 'INVALID_TARGET_STATE', got %v", errObj["code"])
	}
}

// TestTransitionToBlockedFromActiveStateSucceeds verifies that transition to blocked from an active state succeeds.
func TestTransitionToBlockedFromActiveStateSucceeds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Set up a task in in_progress state
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Task to Block",
			Spec:       "Test task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote and claim
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Transition to blocked
	transitionPayload := map[string]interface{}{
		"to":   "blocked",
		"note": "Blocked on external dependency",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	if err := json.NewDecoder(transitionW.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if task.State != "blocked" {
		t.Errorf("expected state 'blocked', got %q", task.State)
	}
}

// Helper to create a task in checks state
func createTaskInChecksState(t *testing.T, server *Server, authHeader string) string {
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:        "Test checks task",
			Spec:         "Test spec",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus"},
			AwaitChecks:  true,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote and claim
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Submit to enter checks state
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "done",
		"links": []map[string]string{
			{"kind": "pr", "value": "https://github.com/o/r/pull/1"},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("failed to submit task to checks state: %d", submitW.Code)
	}

	return taskID
}

func TestTransitionChecksToBlockedClearsChecksStartedAt(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createTaskInChecksState(t, server, authHeader)

	// Get task before transition to verify checks_started_at is set
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var taskBefore store.Task
	json.NewDecoder(getW.Body).Decode(&taskBefore)

	if taskBefore.State != "checks" {
		t.Fatalf("expected state 'checks', got %q", taskBefore.State)
	}
	if taskBefore.ChecksStartedAt == nil {
		t.Fatalf("expected checks_started_at to be set")
	}

	// Transition to blocked
	transitionPayload := map[string]interface{}{
		"to":   "blocked",
		"note": "Manual block from checks",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	json.NewDecoder(transitionW.Body).Decode(&task)

	if task.State != "blocked" {
		t.Errorf("expected state 'blocked', got %q", task.State)
	}
	if task.ChecksStartedAt != nil {
		t.Errorf("expected checks_started_at=nil after transition, got %v", task.ChecksStartedAt)
	}
	if (task.Assignee == nil) != (taskBefore.Assignee == nil) || (task.Assignee != nil && *task.Assignee != *taskBefore.Assignee) {
		t.Errorf("expected assignee to be kept after checks -> blocked, before=%v after=%v", taskBefore.Assignee, task.Assignee)
	}
}

func TestTransitionChecksToFailedClearsChecksStartedAt(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createTaskInChecksState(t, server, authHeader)

	transitionPayload := map[string]interface{}{
		"to":   "failed",
		"note": "Failed from checks",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	json.NewDecoder(transitionW.Body).Decode(&task)

	if task.State != "failed" {
		t.Errorf("expected state 'failed', got %q", task.State)
	}
	if task.ChecksStartedAt != nil {
		t.Errorf("expected checks_started_at=nil after transition, got %v", task.ChecksStartedAt)
	}
}

func TestTransitionChecksToSupersededClearsChecksStartedAt(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := createTaskInChecksState(t, server, authHeader)

	transitionPayload := map[string]interface{}{
		"to":   "superseded",
		"note": "Superseded from checks",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	json.NewDecoder(transitionW.Body).Decode(&task)

	if task.State != "superseded" {
		t.Errorf("expected state 'superseded', got %q", task.State)
	}
	if task.ChecksStartedAt != nil {
		t.Errorf("expected checks_started_at=nil after transition, got %v", task.ChecksStartedAt)
	}
}

func TestTransitionChecksToReviewCreatesReviewTasks(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:        "Test checks task",
			Spec:         "Test spec",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus"},
			AwaitChecks:  true,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote and claim
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Submit to enter checks state
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "done",
		"links": []map[string]string{
			{"kind": "pr", "value": "https://github.com/o/r/pull/1"},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	// Transition to review
	transitionPayload := map[string]interface{}{
		"to":   "review",
		"note": "Operator bypass",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	var task store.Task
	json.NewDecoder(transitionW.Body).Decode(&task)

	if task.State != "review" {
		t.Errorf("expected state 'review', got %q", task.State)
	}
	if task.ChecksStartedAt != nil {
		t.Errorf("expected checks_started_at=nil after transition, got %v", task.ChecksStartedAt)
	}

	// Verify review tasks were created
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var reviewTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&reviewTasks)

	if len(reviewTasks) == 0 {
		t.Errorf("expected review tasks to be created")
	}
}

func TestTransitionChecksToReviewRecordsCustomActor(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:        "Test checks task",
			Spec:         "Test spec",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus"},
			AwaitChecks:  true,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote and claim
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Submit to enter checks state
	submitPayload := map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "done",
		"links": []map[string]string{
			{"kind": "pr", "value": "https://github.com/o/r/pull/1"},
		},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	// Transition to review with custom actor
	transitionPayload := map[string]interface{}{
		"to":    "review",
		"note":  "Operator bypass",
		"actor": "my-custom-operator",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", transitionW.Code)
	}

	// Get task events and verify operator_bypass event has correct actor
	eventsReq := httptest.NewRequest("GET", "/tasks/"+taskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	var events []store.Event
	json.NewDecoder(eventsW.Body).Decode(&events)

	var foundBypassEvent bool
	for _, event := range events {
		if event.Kind == "operator_bypass" {
			foundBypassEvent = true
			if event.Actor != "my-custom-operator" {
				t.Errorf("operator_bypass event actor: expected 'my-custom-operator', got %q", event.Actor)
			}
			break
		}
	}

	if !foundBypassEvent {
		t.Errorf("operator_bypass event not found in task events")
	}
}

func TestTransitionToReviewFromNonChecksStateReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a task in backlog state
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Task in backlog",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to transition to review from backlog (should fail)
	transitionPayload := map[string]interface{}{
		"to": "review",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	if transitionW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", transitionW.Code)
	}
}

// TestListProjectsReturnsAllProjects verifies that GET /projects returns all created projects ordered by created_at.
func TestListProjectsReturnsAllProjects(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create multiple projects
	projects := []map[string]string{
		{"name": "list-test-project-a", "repo": "https://github.com/example/repo-a"},
		{"name": "list-test-project-b", "repo": "https://github.com/example/repo-b"},
		{"name": "list-test-project-c", "repo": "https://github.com/example/repo-c"},
	}

	createdProjects := make([]store.Project, len(projects))
	for i, p := range projects {
		payload := map[string]string{"name": p["name"], "repo": p["repo"]}
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest("POST", "/projects", bytes.NewReader(body))
		req.Header.Set("Authorization", authHeader)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		var resp store.Project
		json.NewDecoder(w.Body).Decode(&resp)
		createdProjects[i] = resp
	}

	// List all projects
	listReq := httptest.NewRequest("GET", "/projects", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var respProjects []store.Project
	if err := json.NewDecoder(listW.Body).Decode(&respProjects); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify all created projects are in the response
	for _, created := range createdProjects {
		found := false
		for _, resp := range respProjects {
			if resp.ID == created.ID {
				// Verify the fields match
				if resp.Name != created.Name {
					t.Errorf("expected name %q, got %q", created.Name, resp.Name)
				}
				if resp.Repo != created.Repo {
					t.Errorf("expected repo %q, got %q", created.Repo, resp.Repo)
				}
				if resp.CreatedAt != created.CreatedAt {
					t.Errorf("expected created_at %q, got %q", created.CreatedAt, resp.CreatedAt)
				}
				found = true
				break
			}
		}
		if !found {
			t.Errorf("created project %q not found in list response", created.ID)
		}
	}

	// Verify projects are ordered by created_at
	for i := 1; i < len(respProjects); i++ {
		if respProjects[i].CreatedAt < respProjects[i-1].CreatedAt {
			t.Errorf("projects not ordered by created_at: %s >= %s", respProjects[i-1].CreatedAt, respProjects[i].CreatedAt)
		}
	}
}

// TestListProjectsWithoutAuth verifies that GET /projects returns 401 without a token.
func TestListProjectsWithoutAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	listReq := httptest.NewRequest("GET", "/projects", nil)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", listW.Code)
	}
}

// TestListProjectsReturnsEmptyArray verifies that GET /projects returns [] (not null) when no projects exist.
// This test uses a fresh database to ensure no prior projects exist.
func TestListProjectsReturnsEmptyArray(t *testing.T) {
	tmpdb := t.TempDir() + "/test.db"
	s, err := store.Open(tmpdb, defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil)
	authHeader := "Bearer test-token"

	// List projects without creating any
	listReq := httptest.NewRequest("GET", "/projects", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var respProjects []store.Project
	if err := json.NewDecoder(listW.Body).Decode(&respProjects); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if respProjects == nil {
		t.Error("expected empty array, got nil")
	}
	if len(respProjects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(respProjects))
	}
}

// TestListProjectsWithClaimableFilter verifies that GET /projects?claimable=true&model=haiku&kind=implement
// returns only projects with at least one claimable haiku implement task.
func TestListProjectsWithClaimableFilter(t *testing.T) {
	tmpdb := t.TempDir() + "/test.db"
	s, err := store.Open(tmpdb, defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil)
	authHeader := "Bearer test-token"

	// Create project 1 with a claimable haiku implement task
	proj1Payload := map[string]string{"name": "project-with-claimable", "repo": "https://github.com/example/repo1"}
	proj1Body, _ := json.Marshal(proj1Payload)
	proj1Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(proj1Body))
	proj1Req.Header.Set("Authorization", authHeader)
	proj1Req.Header.Set("Content-Type", "application/json")
	proj1W := httptest.NewRecorder()
	server.mux.ServeHTTP(proj1W, proj1Req)
	var proj1 store.Project
	json.NewDecoder(proj1W.Body).Decode(&proj1)

	// Create project 2 with only blocked tasks
	proj2Payload := map[string]string{"name": "project-blocked-only", "repo": "https://github.com/example/repo2"}
	proj2Body, _ := json.Marshal(proj2Payload)
	proj2Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(proj2Body))
	proj2Req.Header.Set("Authorization", authHeader)
	proj2Req.Header.Set("Content-Type", "application/json")
	proj2W := httptest.NewRecorder()
	server.mux.ServeHTTP(proj2W, proj2Req)
	var proj2 store.Project
	json.NewDecoder(proj2W.Body).Decode(&proj2)

	// Create documents for both projects
	for _, proj := range []store.Project{proj1, proj2} {
		docPayload := map[string]string{
			"kind":  "design",
			"title": "DESIGN.md",
			"ref":   "DESIGN.md",
		}
		docBody, _ := json.Marshal(docPayload)
		docReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/documents", bytes.NewReader(docBody))
		docReq.Header.Set("Authorization", authHeader)
		docReq.Header.Set("Content-Type", "application/json")
		docW := httptest.NewRecorder()
		server.mux.ServeHTTP(docW, docReq)
		var doc store.Document
		json.NewDecoder(docW.Body).Decode(&doc)

		// Create a task in each project
		taskPayload := []store.TaskInput{
			{
				Title:      "test-task",
				Spec:       "test spec",
				DocumentID: doc.ID,
				Model:      "haiku",
			},
		}
		taskBody, _ := json.Marshal(taskPayload)
		taskReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/tasks", bytes.NewReader(taskBody))
		taskReq.Header.Set("Authorization", authHeader)
		taskReq.Header.Set("Content-Type", "application/json")
		taskW := httptest.NewRecorder()
		server.mux.ServeHTTP(taskW, taskReq)
		var tasks []store.Task
		json.NewDecoder(taskW.Body).Decode(&tasks)

		// Promote the task to ready (needed for claimable)
		promoteReq := httptest.NewRequest("POST", "/tasks/"+tasks[0].ID+"/promote", nil)
		promoteReq.Header.Set("Authorization", authHeader)
		promoteW := httptest.NewRecorder()
		server.mux.ServeHTTP(promoteW, promoteReq)

		// For proj2, transition the task to blocked to exclude it from claimable filter
		if proj.ID == proj2.ID {
			blockReq := httptest.NewRequest("POST", "/tasks/"+tasks[0].ID+"/transition", bytes.NewReader([]byte(`{"to":"blocked"}`)))
			blockReq.Header.Set("Authorization", authHeader)
			blockReq.Header.Set("Content-Type", "application/json")
			blockW := httptest.NewRecorder()
			server.mux.ServeHTTP(blockW, blockReq)
		}
	}

	// List projects with claimable filter
	listReq := httptest.NewRequest("GET", "/projects?claimable=true&model=haiku&kind=implement", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var respProjects []store.Project
	if err := json.NewDecoder(listW.Body).Decode(&respProjects); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify only proj1 is returned
	if len(respProjects) != 1 {
		t.Errorf("expected 1 project, got %d", len(respProjects))
	}
	if len(respProjects) > 0 && respProjects[0].ID != proj1.ID {
		t.Errorf("expected project %q, got %q", proj1.ID, respProjects[0].ID)
	}
}

// TestListProjectsClaimableWithMultipleFilters verifies that model and kind filters AND-compose.
func TestListProjectsClaimableWithMultipleFilters(t *testing.T) {
	tmpdb := t.TempDir() + "/test.db"
	s, err := store.Open(tmpdb, defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil)
	authHeader := "Bearer test-token"

	// Create a project with two tasks: one haiku, one sonnet
	projPayload := map[string]string{"name": "multi-model-project", "repo": "https://github.com/example/repo"}
	projBody, _ := json.Marshal(projPayload)
	projReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projBody))
	projReq.Header.Set("Authorization", authHeader)
	projReq.Header.Set("Content-Type", "application/json")
	projW := httptest.NewRecorder()
	server.mux.ServeHTTP(projW, projReq)
	var proj store.Project
	json.NewDecoder(projW.Body).Decode(&proj)

	// Create document
	docPayload := map[string]string{
		"kind":  "design",
		"title": "DESIGN.md",
		"ref":   "DESIGN.md",
	}
	docBody, _ := json.Marshal(docPayload)
	docReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/documents", bytes.NewReader(docBody))
	docReq.Header.Set("Authorization", authHeader)
	docReq.Header.Set("Content-Type", "application/json")
	docW := httptest.NewRecorder()
	server.mux.ServeHTTP(docW, docReq)
	var doc store.Document
	json.NewDecoder(docW.Body).Decode(&doc)

	// Create haiku and sonnet tasks
	taskPayload := []store.TaskInput{
		{
			Title:      "haiku-task",
			Spec:       "test spec",
			DocumentID: doc.ID,
			Model:      "haiku",
		},
		{
			Title:      "sonnet-task",
			Spec:       "test spec",
			DocumentID: doc.ID,
			Model:      "sonnet",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	taskReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/tasks", bytes.NewReader(taskBody))
	taskReq.Header.Set("Authorization", authHeader)
	taskReq.Header.Set("Content-Type", "application/json")
	taskW := httptest.NewRecorder()
	server.mux.ServeHTTP(taskW, taskReq)
	var tasks []store.Task
	json.NewDecoder(taskW.Body).Decode(&tasks)

	// Promote both to ready
	for _, task := range tasks {
		promoteReq := httptest.NewRequest("POST", "/tasks/"+task.ID+"/promote", nil)
		promoteReq.Header.Set("Authorization", authHeader)
		promoteW := httptest.NewRecorder()
		server.mux.ServeHTTP(promoteW, promoteReq)
	}

	// Filter for haiku model - should return the project
	haikuReq := httptest.NewRequest("GET", "/projects?claimable=true&model=haiku&kind=implement", nil)
	haikuReq.Header.Set("Authorization", authHeader)
	haikuW := httptest.NewRecorder()
	server.mux.ServeHTTP(haikuW, haikuReq)

	var haikuProjects []store.Project
	json.NewDecoder(haikuW.Body).Decode(&haikuProjects)
	if len(haikuProjects) != 1 {
		t.Errorf("expected 1 project for haiku filter, got %d", len(haikuProjects))
	}

	// Filter for sonnet model - should also return the project
	sonnetReq := httptest.NewRequest("GET", "/projects?claimable=true&model=sonnet&kind=implement", nil)
	sonnetReq.Header.Set("Authorization", authHeader)
	sonnetW := httptest.NewRecorder()
	server.mux.ServeHTTP(sonnetW, sonnetReq)

	var sonnetProjects []store.Project
	json.NewDecoder(sonnetW.Body).Decode(&sonnetProjects)
	if len(sonnetProjects) != 1 {
		t.Errorf("expected 1 project for sonnet filter, got %d", len(sonnetProjects))
	}

	// Filter for both haiku and implement - should return the project (AND logic)
	bothReq := httptest.NewRequest("GET", "/projects?claimable=true&model=haiku&kind=implement", nil)
	bothReq.Header.Set("Authorization", authHeader)
	bothW := httptest.NewRecorder()
	server.mux.ServeHTTP(bothW, bothReq)

	var bothProjects []store.Project
	json.NewDecoder(bothW.Body).Decode(&bothProjects)
	if len(bothProjects) != 1 {
		t.Errorf("expected 1 project for both filters, got %d", len(bothProjects))
	}
}

// TestListProjectsClaimableUnchangedWithoutFilters verifies backward compatibility:
// GET /projects without filters returns all projects.
func TestListProjectsClaimableUnchangedWithoutFilters(t *testing.T) {
	tmpdb := t.TempDir() + "/test.db"
	s, err := store.Open(tmpdb, defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, nil)
	authHeader := "Bearer test-token"

	// Create two projects
	for i := 0; i < 2; i++ {
		projPayload := map[string]string{
			"name": "test-project-" + string(rune('a'+i)),
			"repo": "https://github.com/example/repo-" + string(rune('a'+i)),
		}
		projBody, _ := json.Marshal(projPayload)
		projReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projBody))
		projReq.Header.Set("Authorization", authHeader)
		projReq.Header.Set("Content-Type", "application/json")
		projW := httptest.NewRecorder()
		server.mux.ServeHTTP(projW, projReq)
	}

	// List without filters
	listReq := httptest.NewRequest("GET", "/projects", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var respProjects []store.Project
	if err := json.NewDecoder(listW.Body).Decode(&respProjects); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify both projects are returned (no filter applied)
	if len(respProjects) != 2 {
		t.Errorf("expected 2 projects without filters, got %d", len(respProjects))
	}
}

// TestClaimTaskWithModelMismatchReturns409ModelMismatch tests that claiming a task
// with a mismatched model returns HTTP 409 with error code MODEL_MISMATCH.
func TestClaimTaskWithModelMismatchReturns409ModelMismatch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project and document
	projPayload := map[string]string{"name": "test-project", "repo": "https://github.com/example/repo"}
	projBody, _ := json.Marshal(projPayload)
	projReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projBody))
	projReq.Header.Set("Authorization", authHeader)
	projReq.Header.Set("Content-Type", "application/json")
	projW := httptest.NewRecorder()
	server.mux.ServeHTTP(projW, projReq)

	var proj store.Project
	json.NewDecoder(projW.Body).Decode(&proj)

	// Register a document
	docPayload := map[string]string{
		"kind":  "design",
		"title": "DESIGN.md",
		"ref":   "DESIGN.md",
	}
	docBody, _ := json.Marshal(docPayload)
	docReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/documents", bytes.NewReader(docBody))
	docReq.Header.Set("Authorization", authHeader)
	docReq.Header.Set("Content-Type", "application/json")
	docW := httptest.NewRecorder()
	server.mux.ServeHTTP(docW, docReq)

	var doc store.Document
	json.NewDecoder(docW.Body).Decode(&doc)

	// Create a task with model="haiku"
	tasksPayload := []map[string]interface{}{
		{
			"title":       "Test Task",
			"spec":        "Test spec",
			"document_id": doc.ID,
			"model":       "haiku",
		},
	}
	tasksBody, _ := json.Marshal(tasksPayload)
	tasksReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/tasks", bytes.NewReader(tasksBody))
	tasksReq.Header.Set("Authorization", authHeader)
	tasksReq.Header.Set("Content-Type", "application/json")
	tasksW := httptest.NewRecorder()
	server.mux.ServeHTTP(tasksW, tasksReq)

	var tasks []store.Task
	json.NewDecoder(tasksW.Body).Decode(&tasks)
	taskID := tasks[0].ID

	// Promote the task to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Try to claim with mismatched model "sonnet"
	claimPayload := map[string]string{"agent_id": "test-agent", "model": "sonnet"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Should return 409 Conflict with MODEL_MISMATCH error code
	if claimW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", claimW.Code)
	}

	var errResp struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	json.NewDecoder(claimW.Body).Decode(&errResp)
	if errResp.Error.Code != "MODEL_MISMATCH" {
		t.Errorf("expected error code MODEL_MISMATCH, got %s", errResp.Error.Code)
	}
}

// TestClaimTaskWithEmptyModelReturns400EmptyModel tests that claiming a task
// with an empty model field returns HTTP 400 with error code EMPTY_MODEL.
func TestClaimTaskWithEmptyModelReturns400EmptyModel(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project and document
	projPayload := map[string]string{"name": "test-project", "repo": "https://github.com/example/repo"}
	projBody, _ := json.Marshal(projPayload)
	projReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projBody))
	projReq.Header.Set("Authorization", authHeader)
	projReq.Header.Set("Content-Type", "application/json")
	projW := httptest.NewRecorder()
	server.mux.ServeHTTP(projW, projReq)

	var proj store.Project
	json.NewDecoder(projW.Body).Decode(&proj)

	// Register a document
	docPayload := map[string]string{
		"kind":  "design",
		"title": "DESIGN.md",
		"ref":   "DESIGN.md",
	}
	docBody, _ := json.Marshal(docPayload)
	docReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/documents", bytes.NewReader(docBody))
	docReq.Header.Set("Authorization", authHeader)
	docReq.Header.Set("Content-Type", "application/json")
	docW := httptest.NewRecorder()
	server.mux.ServeHTTP(docW, docReq)

	var doc store.Document
	json.NewDecoder(docW.Body).Decode(&doc)

	// Create a task with model="haiku"
	tasksPayload := []map[string]interface{}{
		{
			"title":       "Test Task",
			"spec":        "Test spec",
			"document_id": doc.ID,
			"model":       "haiku",
		},
	}
	tasksBody, _ := json.Marshal(tasksPayload)
	tasksReq := httptest.NewRequest("POST", "/projects/"+proj.ID+"/tasks", bytes.NewReader(tasksBody))
	tasksReq.Header.Set("Authorization", authHeader)
	tasksReq.Header.Set("Content-Type", "application/json")
	tasksW := httptest.NewRecorder()
	server.mux.ServeHTTP(tasksW, tasksReq)

	var tasks []store.Task
	json.NewDecoder(tasksW.Body).Decode(&tasks)
	taskID := tasks[0].ID

	// Promote the task to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Try to claim with empty model
	claimPayload := map[string]string{"agent_id": "test-agent", "model": ""}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Should return 400 Bad Request with EMPTY_MODEL error code
	if claimW.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", claimW.Code)
	}

	var errResp struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	json.NewDecoder(claimW.Body).Decode(&errResp)
	if errResp.Error.Code != "EMPTY_MODEL" {
		t.Errorf("expected error code EMPTY_MODEL, got %s", errResp.Error.Code)
	}
}

// TestGetTaskEventsReturnsEmptyArray verifies GET /tasks/{id}/events returns [] for task with no events.
func TestGetTaskEventsReturnsEmptyArray(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test Spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var tasks []store.Task
	json.NewDecoder(createW.Body).Decode(&tasks)
	taskID := tasks[0].ID

	// Get events for a task with no events (still in backlog)
	eventsReq := httptest.NewRequest("GET", "/tasks/"+taskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	if eventsW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", eventsW.Code)
	}

	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode events: %v", err)
	}

	if events == nil {
		t.Error("expected empty array, got nil")
	}
	if len(events) != 0 {
		t.Errorf("expected 0 events, got %d", len(events))
	}
}

// TestGetTaskEventsReturnsChronologicalOrder verifies events are in chronological order.
func TestGetTaskEventsReturnsChronologicalOrder(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Use the helper to set up a claimed task
	taskID, _ := setupClaimedTask(t, server, authHeader)

	// Submit the task
	submitBody, _ := json.Marshal(map[string]interface{}{
		"agent_id": "test-agent",
		"result":   "Completed",
	})
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)
	if submitW.Code != http.StatusOK {
		t.Errorf("submit failed with status %d", submitW.Code)
	}

	// Get events
	eventsReq := httptest.NewRequest("GET", "/tasks/"+taskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	if eventsW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", eventsW.Code)
	}

	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode events: %v", err)
	}

	if events == nil {
		t.Error("expected array, got nil")
	}

	if len(events) < 3 {
		t.Errorf("expected at least 3 events (promote, claim, submit), got %d", len(events))
	}

	// Verify chronological order (string comparison works for RFC3339 timestamps)
	for i := 1; i < len(events); i++ {
		if events[i].CreatedAt < events[i-1].CreatedAt {
			t.Errorf("events not in chronological order: event %d (%s) is before event %d (%s)", i, events[i].CreatedAt, i-1, events[i-1].CreatedAt)
		}
	}

	// Verify expected event kinds exist
	kinds := make(map[string]bool)
	for _, event := range events {
		kinds[event.Kind] = true
	}

	expectedKinds := []string{"transition", "claim", "submit"}
	for _, kind := range expectedKinds {
		if !kinds[kind] {
			t.Errorf("expected event kind %q not found", kind)
		}
	}
}

// TestGetTaskEventsRequiresAuth verifies GET /tasks/{id}/events requires authentication.
func TestGetTaskEventsRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	eventsReq := httptest.NewRequest("GET", "/tasks/some-id/events", nil)
	// No Authorization header
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	if eventsW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", eventsW.Code)
	}
}

// TestAPIResponseStrictlyValidJSONWithStoredControlChars verifies the read path
// always returns strictly-valid JSON even when a task's free-text fields contain
// raw control characters in the store (e.g. legacy data that predates write-side
// sanitization). The bad bytes are injected directly into the DB to bypass the
// write path, simulating an existing bad row. Both encoding/json (json.Valid uses
// the same scanner jq uses, which rejects unescaped U+0000–U+001F) and a full
// json.Unmarshal must accept the response, and the control chars must be ESCAPED —
// not stripped — so the spec round-trips losslessly on the wire.
func TestAPIResponseStrictlyValidJSONWithStoredControlChars(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a clean task first.
	taskPayload := []store.TaskInput{{
		Title:      "Control char task",
		Spec:       "clean spec",
		DocumentID: docID,
	}}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var created []store.Task
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	taskID := created[0].ID

	// Inject raw control characters directly into the store, bypassing the write
	// path's sanitization, to simulate pre-existing bad data.
	badSpec := "line one\nline two\x00\x0bnull-and-vtab"
	badResult := "result with\x01\x1fcontrol"
	if _, err := server.store.Conn().ExecContext(context.Background(),
		"UPDATE task SET spec = ?, result = ? WHERE id = ?", badSpec, badResult, taskID); err != nil {
		t.Fatalf("failed to inject control chars: %v", err)
	}

	// Both GET /tasks/{id} and GET /projects/{id}/tasks must return strictly-valid JSON.
	for _, ep := range []string{"/tasks/" + taskID, "/projects/" + projectID + "/tasks"} {
		getReq := httptest.NewRequest("GET", ep, nil)
		getReq.Header.Set("Authorization", authHeader)
		getW := httptest.NewRecorder()
		server.mux.ServeHTTP(getW, getReq)
		if getW.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", ep, getW.Code)
		}
		body := getW.Body.Bytes()

		// Strict-parser check: equivalent to what jq enforces.
		if !json.Valid(body) {
			t.Errorf("%s: response is not strictly-valid JSON: %q", ep, string(body))
		}
		// No literal control bytes may appear in the wire body (json.Encoder writes a
		// single trailing newline, which is the only legitimate raw \n).
		for i, b := range body {
			if b < 0x20 && b != '\n' {
				t.Errorf("%s: raw response contains unescaped control byte 0x%02x at offset %d", ep, b, i)
				break
			}
		}
	}

	// Field readability + lossless escaping: spec/result must unmarshal back to exactly
	// what was stored — control chars preserved, just escaped on the wire.
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var got store.TaskWithDepsAndLinks
	if err := json.Unmarshal(getW.Body.Bytes(), &got); err != nil {
		t.Fatalf("strict unmarshal failed: %v", err)
	}
	if got.Spec != badSpec {
		t.Errorf("spec not preserved through escaping:\n got %q\nwant %q", got.Spec, badSpec)
	}
	if got.Result == nil || *got.Result != badResult {
		t.Errorf("result not preserved through escaping: got %v want %q", got.Result, badResult)
	}
}

// TestCreateTaskSanitizesControlChars verifies the write path strips raw control
// characters from free-text on create while preserving legitimate newlines and tabs,
// and that the response is strictly-valid JSON.
func TestCreateTaskSanitizesControlChars(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	spec := "first line\nsecond\tline\x00\x0b\x1fjunk"
	wantSpec := "first line\nsecond\tlinejunk" // \n and \t kept; \x00 \x0b \x1f dropped
	taskPayload := []store.TaskInput{{
		Title:      "Title\x00with\x07controls",
		Spec:       spec,
		DocumentID: docID,
	}}
	taskBody, _ := json.Marshal(taskPayload)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	if !json.Valid(w.Body.Bytes()) {
		t.Errorf("create response is not strictly-valid JSON")
	}
	var created []store.Task
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created[0].Spec != wantSpec {
		t.Errorf("spec not sanitized:\n got %q\nwant %q", created[0].Spec, wantSpec)
	}
	if created[0].Title != "Titlewithcontrols" {
		t.Errorf("title not sanitized: got %q", created[0].Title)
	}
}

// TestUpdateTaskDependsOnSucceeds verifies that updating depends_on succeeds.
func TestUpdateTaskDependsOnSucceeds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create two tasks
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "First task",
			DocumentID: docID,
		},
		{
			Title:      "Task 2",
			Spec:       "Second task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	task1ID := createdTasks[0].ID
	task2ID := createdTasks[1].ID

	// Update task2 to depend on task1
	updatePayload := map[string]interface{}{
		"depends_on": []string{task1ID},
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+task2ID, bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var updatedTask store.Task
	if err := json.NewDecoder(updateW.Body).Decode(&updatedTask); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if updatedTask.ID != task2ID {
		t.Errorf("expected task id %q, got %q", task2ID, updatedTask.ID)
	}
}

// TestUpdateTaskDependsOnSelfDependencyReturns400 verifies that self-dependency returns 400 with SELF_DEPENDENCY code.
func TestUpdateTaskDependsOnSelfDependencyReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "First task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to make task depend on itself
	updatePayload := map[string]interface{}{
		"depends_on": []string{taskID},
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID, bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "SELF_DEPENDENCY" {
		t.Errorf("expected error code SELF_DEPENDENCY, got %q", errObj["code"])
	}
}

// TestUpdateTaskDependsOnCycleReturns409 verifies that cycle detection returns 409 with CYCLE_DETECTED code.
func TestUpdateTaskDependsOnCycleReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create three tasks
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "First task",
			DocumentID: docID,
		},
		{
			Title:      "Task 2",
			Spec:       "Second task",
			DocumentID: docID,
		},
		{
			Title:      "Task 3",
			Spec:       "Third task",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	task1ID := createdTasks[0].ID
	task2ID := createdTasks[1].ID
	task3ID := createdTasks[2].ID

	// Set up: task1 -> task2 -> task3
	// First, make task2 depend on task1
	update1Payload := map[string]interface{}{
		"depends_on": []string{task1ID},
	}
	update1Body, _ := json.Marshal(update1Payload)
	update1Req := httptest.NewRequest("PATCH", "/tasks/"+task2ID, bytes.NewReader(update1Body))
	update1Req.Header.Set("Authorization", authHeader)
	update1Req.Header.Set("Content-Type", "application/json")
	update1W := httptest.NewRecorder()
	server.mux.ServeHTTP(update1W, update1Req)

	// Make task3 depend on task2
	update2Payload := map[string]interface{}{
		"depends_on": []string{task2ID},
	}
	update2Body, _ := json.Marshal(update2Payload)
	update2Req := httptest.NewRequest("PATCH", "/tasks/"+task3ID, bytes.NewReader(update2Body))
	update2Req.Header.Set("Authorization", authHeader)
	update2Req.Header.Set("Content-Type", "application/json")
	update2W := httptest.NewRecorder()
	server.mux.ServeHTTP(update2W, update2Req)

	// Try to make task1 depend on task3, creating a cycle: task1 -> task3 -> task2 -> task1
	cyclePayload := map[string]interface{}{
		"depends_on": []string{task3ID},
	}
	cycleBody, _ := json.Marshal(cyclePayload)
	cycleReq := httptest.NewRequest("PATCH", "/tasks/"+task1ID, bytes.NewReader(cycleBody))
	cycleReq.Header.Set("Authorization", authHeader)
	cycleReq.Header.Set("Content-Type", "application/json")
	cycleW := httptest.NewRecorder()
	server.mux.ServeHTTP(cycleW, cycleReq)

	if cycleW.Code != http.StatusConflict {
		t.Fatalf("expected status 409, got %d; body: %s", cycleW.Code, cycleW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(cycleW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "CYCLE_DETECTED" {
		t.Errorf("expected error code CYCLE_DETECTED, got %q", errObj["code"])
	}
}

// TestUpdateTaskDependsOnUnknownTaskReturns404 verifies that unknown task returns 404.
func TestUpdateTaskDependsOnUnknownTaskReturns404(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Try to update a non-existent task
	updatePayload := map[string]interface{}{
		"depends_on": []string{},
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/unknown-task-id", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "NOT_FOUND" {
		t.Errorf("expected error code NOT_FOUND, got %q", errObj["code"])
	}
}

// TestUpdateTaskDependsOnRequiresAuth verifies that update endpoint requires auth.
func TestUpdateTaskDependsOnRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	// Try to update without auth
	updatePayload := map[string]interface{}{
		"depends_on": []string{},
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/some-task-id", bytes.NewReader(updateBody))
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusUnauthorized {
		t.Fatalf("expected status 401, got %d", updateW.Code)
	}
}

// TestSupersedTaskCreatesNewTask verifies that superseding a task creates a new task with copied fields.
func TestSupersedTaskCreatesNewTask(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task to supersede
	taskPayload := []store.TaskInput{
		{
			Title:      "Original Task",
			Spec:       "Original specification",
			DocumentID: docID,
			Model:      "haiku",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	originalTaskID := createdTasks[0].ID
	originalModel := createdTasks[0].Model

	// Supersede the task without model override
	supersedePayload := map[string]interface{}{}
	supersedeBody, _ := json.Marshal(supersedePayload)
	supersedeReq := httptest.NewRequest("POST", "/tasks/"+originalTaskID+"/supersede", bytes.NewReader(supersedeBody))
	supersedeReq.Header.Set("Authorization", authHeader)
	supersedeReq.Header.Set("Content-Type", "application/json")
	supersedeW := httptest.NewRecorder()
	server.mux.ServeHTTP(supersedeW, supersedeReq)

	if supersedeW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d; body: %s", supersedeW.Code, supersedeW.Body.String())
	}

	var newTask store.Task
	if err := json.NewDecoder(supersedeW.Body).Decode(&newTask); err != nil {
		t.Fatalf("failed to decode supersede response: %v", err)
	}

	// Verify new task has different ID
	if newTask.ID == originalTaskID {
		t.Errorf("expected new task ID to be different from original, got same ID %q", newTask.ID)
	}

	// Verify new task has same title and spec
	if newTask.Title != "Original Task" {
		t.Errorf("expected title 'Original Task', got %q", newTask.Title)
	}
	if newTask.Spec != "Original specification" {
		t.Errorf("expected spec 'Original specification', got %q", newTask.Spec)
	}

	// Verify model is preserved
	if newTask.Model != originalModel {
		t.Errorf("expected model %q, got %q", originalModel, newTask.Model)
	}

	// Verify new task is in backlog state
	if newTask.State != "backlog" {
		t.Errorf("expected state 'backlog', got %q", newTask.State)
	}
}

// TestSupersedTaskWithModelOverride verifies that superseding a task with model override uses the new model.
func TestSupersedTaskWithModelOverride(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task with haiku model
	taskPayload := []store.TaskInput{
		{
			Title:      "Task with Haiku",
			Spec:       "Test specification",
			DocumentID: docID,
			Model:      "haiku",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	originalTaskID := createdTasks[0].ID

	// Supersede with model override to sonnet
	supersedePayload := map[string]interface{}{
		"model": "sonnet",
	}
	supersedeBody, _ := json.Marshal(supersedePayload)
	supersedeReq := httptest.NewRequest("POST", "/tasks/"+originalTaskID+"/supersede", bytes.NewReader(supersedeBody))
	supersedeReq.Header.Set("Authorization", authHeader)
	supersedeReq.Header.Set("Content-Type", "application/json")
	supersedeW := httptest.NewRecorder()
	server.mux.ServeHTTP(supersedeW, supersedeReq)

	if supersedeW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", supersedeW.Code)
	}

	var newTask store.Task
	if err := json.NewDecoder(supersedeW.Body).Decode(&newTask); err != nil {
		t.Fatalf("failed to decode supersede response: %v", err)
	}

	// Verify new task has the overridden model
	if newTask.Model != "sonnet" {
		t.Errorf("expected model 'sonnet', got %q", newTask.Model)
	}
}

// TestSupersedTaskUnknownIDReturns404 verifies that superseding an unknown task returns 404.
func TestSupersedTaskUnknownIDReturns404(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	supersedePayload := map[string]interface{}{}
	supersedeBody, _ := json.Marshal(supersedePayload)
	supersedeReq := httptest.NewRequest("POST", "/tasks/nonexistent-id/supersede", bytes.NewReader(supersedeBody))
	supersedeReq.Header.Set("Authorization", authHeader)
	supersedeReq.Header.Set("Content-Type", "application/json")
	supersedeW := httptest.NewRecorder()
	server.mux.ServeHTTP(supersedeW, supersedeReq)

	if supersedeW.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", supersedeW.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(supersedeW.Body).Decode(&errResp)
	errObj := errResp["error"].(map[string]interface{})
	if errObj["code"] != "NOT_FOUND" {
		t.Errorf("expected error code 'NOT_FOUND', got %q", errObj["code"])
	}
}

// TestSupersedTaskRequiresAuth verifies that supersede endpoint requires auth.
func TestSupersedTaskRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	supersedePayload := map[string]interface{}{}
	supersedeBody, _ := json.Marshal(supersedePayload)
	supersedeReq := httptest.NewRequest("POST", "/tasks/some-id/supersede", bytes.NewReader(supersedeBody))
	// No Authorization header
	supersedeW := httptest.NewRecorder()
	server.mux.ServeHTTP(supersedeW, supersedeReq)

	if supersedeW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", supersedeW.Code)
	}
}

// TestSupersedTaskTerminalStateReturns409 verifies that superseding a task in a terminal state returns 409.
func TestSupersedTaskTerminalStateReturns409(t *testing.T) {
	terminalStates := []string{"done", "failed", "abandoned", "superseded"}

	for _, terminalState := range terminalStates {
		t.Run("state_"+terminalState, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			authHeader := "Bearer test-token"

			projectID, docID := setupProjectAndDocument(t, server, authHeader)

			// Create a task and a dependent
			taskPayload := []store.TaskInput{
				{
					Title:      "Task to Supersede",
					Spec:       "Test specification",
					DocumentID: docID,
					Model:      "haiku",
				},
				{
					Title:      "Dependent Task",
					Spec:       "Dependent specification",
					DocumentID: docID,
					Model:      "haiku",
				},
			}
			taskBody, _ := json.Marshal(taskPayload)
			createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
			createReq.Header.Set("Authorization", authHeader)
			createReq.Header.Set("Content-Type", "application/json")
			createW := httptest.NewRecorder()
			server.mux.ServeHTTP(createW, createReq)

			var createdTasks []store.Task
			json.NewDecoder(createW.Body).Decode(&createdTasks)
			taskID := createdTasks[0].ID
			dependentID := createdTasks[1].ID

			// Set the dependent to depend on the task
			depPayload := map[string]interface{}{"depends_on": []string{taskID}}
			depBody, _ := json.Marshal(depPayload)
			depReq := httptest.NewRequest("PATCH", "/tasks/"+dependentID, bytes.NewReader(depBody))
			depReq.Header.Set("Authorization", authHeader)
			depReq.Header.Set("Content-Type", "application/json")
			depW := httptest.NewRecorder()
			server.mux.ServeHTTP(depW, depReq)

			// Manually set the task to terminal state
			conn := server.store.Conn()
			_, err := conn.ExecContext(context.Background(), "UPDATE task SET state = ? WHERE id = ?", terminalState, taskID)
			if err != nil {
				t.Fatalf("failed to set task to terminal state: %v", err)
			}

			// Attempt to supersede the task in terminal state
			supersedePayload := map[string]interface{}{}
			supersedeBody, _ := json.Marshal(supersedePayload)
			supersedeReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/supersede", bytes.NewReader(supersedeBody))
			supersedeReq.Header.Set("Authorization", authHeader)
			supersedeReq.Header.Set("Content-Type", "application/json")
			supersedeW := httptest.NewRecorder()
			server.mux.ServeHTTP(supersedeW, supersedeReq)

			// Verify 409 status
			if supersedeW.Code != http.StatusConflict {
				t.Errorf("expected status 409, got %d; body: %s", supersedeW.Code, supersedeW.Body.String())
			}

			// Verify error response
			var errResp map[string]interface{}
			json.NewDecoder(supersedeW.Body).Decode(&errResp)
			if errResp["error"] == nil {
				t.Errorf("expected error in response, got none")
			}

			// Verify task state is unchanged
			getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
			getReq.Header.Set("Authorization", authHeader)
			getW := httptest.NewRecorder()
			server.mux.ServeHTTP(getW, getReq)

			var taskAfter store.TaskWithDepsAndLinks
			json.NewDecoder(getW.Body).Decode(&taskAfter)
			if taskAfter.State != terminalState {
				t.Errorf("expected task state to remain %q, got %q", terminalState, taskAfter.State)
			}

			// Verify dependent still depends on original task
			getDepReq := httptest.NewRequest("GET", "/tasks/"+dependentID, nil)
			getDepReq.Header.Set("Authorization", authHeader)
			getDepW := httptest.NewRecorder()
			server.mux.ServeHTTP(getDepW, getDepReq)

			var depAfter store.TaskWithDepsAndLinks
			json.NewDecoder(getDepW.Body).Decode(&depAfter)
			if len(depAfter.DependsOn) != 1 || depAfter.DependsOn[0] != taskID {
				t.Errorf("expected dependent to still depend on task %q, got %v", taskID, depAfter.DependsOn)
			}
		})
	}
}

// TestListTasksWithIncludeSupersededFilter verifies that superseded tasks are excluded by default
// but can be included with the include_superseded filter.
func TestListTasksWithIncludeSupersededFilter(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task
	taskPayload := []store.TaskInput{
		{
			Title:      "Task to Supersede",
			Spec:       "Test specification",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	oldTaskID := createdTasks[0].ID

	// Verify old task appears in list before superseding
	listReq1 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq1.Header.Set("Authorization", authHeader)
	listW1 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW1, listReq1)

	var listBefore []store.Task
	json.NewDecoder(listW1.Body).Decode(&listBefore)
	found := false
	for _, task := range listBefore {
		if task.ID == oldTaskID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected oldTask to appear in list before superseding")
	}

	// Supersede the task
	supersedePayload := map[string]interface{}{}
	supersedeBody, _ := json.Marshal(supersedePayload)
	supersedeReq := httptest.NewRequest("POST", "/tasks/"+oldTaskID+"/supersede", bytes.NewReader(supersedeBody))
	supersedeReq.Header.Set("Authorization", authHeader)
	supersedeReq.Header.Set("Content-Type", "application/json")
	supersedeW := httptest.NewRecorder()
	server.mux.ServeHTTP(supersedeW, supersedeReq)

	if supersedeW.Code != http.StatusCreated {
		t.Errorf("expected status 201, got %d", supersedeW.Code)
	}

	var newTask store.Task
	json.NewDecoder(supersedeW.Body).Decode(&newTask)

	// Verify old task is excluded from list by default
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	var listAfter []store.Task
	json.NewDecoder(listW2.Body).Decode(&listAfter)
	for _, task := range listAfter {
		if task.ID == oldTaskID {
			t.Errorf("expected oldTask to be excluded from list after superseding")
		}
	}

	// Verify new task appears in list
	found = false
	for _, task := range listAfter {
		if task.ID == newTask.ID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected newTask to appear in list after superseding")
	}

	// Verify old task can be included with include_superseded=true
	listReq3 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?include_superseded=true", nil)
	listReq3.Header.Set("Authorization", authHeader)
	listW3 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW3, listReq3)

	var listWithSuperseded []store.Task
	json.NewDecoder(listW3.Body).Decode(&listWithSuperseded)
	found = false
	for _, task := range listWithSuperseded {
		if task.ID == oldTaskID {
			found = true
			if task.State != "superseded" {
				t.Errorf("expected oldTask state to be superseded, got %q", task.State)
			}
			if task.SupersededBy == nil || *task.SupersededBy != newTask.ID {
				t.Errorf("expected oldTask.SupersededBy to be %s, got %v", newTask.ID, task.SupersededBy)
			}
			break
		}
	}
	if !found {
		t.Errorf("expected oldTask to appear in list with include_superseded=true")
	}
}

// Helper to submit a review verdict from a review task.
func submitReviewVerdict(t *testing.T, server *Server, authHeader string, reviewTaskID string, verdict string, note string) {
	claimPayload := map[string]string{"agent_id": "reviewer-agent", "model": "opus"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)
	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim review task: got status %d", claimW.Code)
	}

	submitPayload := map[string]interface{}{
		"agent_id": "reviewer-agent",
		"result":   note,
		"verdict":  verdict,
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)
	if submitW.Code != http.StatusOK {
		t.Fatalf("failed to submit review verdict: got status %d; body: %s", submitW.Code, submitW.Body.String())
	}
}

// TestEndToEndEscalationLadder verifies the escalation ladder: haiku → sonnet → opus, then blocks.
func TestEndToEndEscalationLadder(t *testing.T) {
	// Use custom thresholds for testing: haiku=2, sonnet=2, opus=2
	thresholds := map[string]int{"haiku": 2, "sonnet": 2, "opus": 2}
	server := setupTestServerWithThresholds(t, "test-token", thresholds)
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create an implement task with haiku model
	taskPayload := []store.TaskInput{
		{
			Title:      "Escalation Test Task",
			Spec:       "Test task for escalation ladder",
			DocumentID: docID,
			Model:      "haiku",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Verify initial model is haiku
	if createdTasks[0].Model != "haiku" {
		t.Fatalf("expected model 'haiku', got %q", createdTasks[0].Model)
	}

	// Promote to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Helper to promote a backlog task to ready (skip if already ready)
	promoteTask := func(taskID string) {
		// Check current state first
		getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
		getReq.Header.Set("Authorization", authHeader)
		getW := httptest.NewRecorder()
		server.mux.ServeHTTP(getW, getReq)
		var task store.TaskWithDepsAndLinks
		json.NewDecoder(getW.Body).Decode(&task)

		// Only promote if in backlog state
		if task.State == "backlog" {
			promReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
			promReq.Header.Set("Authorization", authHeader)
			promW := httptest.NewRecorder()
			server.mux.ServeHTTP(promW, promReq)
			if promW.Code != http.StatusOK {
				t.Fatalf("failed to promote task: got status %d", promW.Code)
			}
		}
	}

	// Helper to claim, submit, and get review tasks for rejecting
	rejectAndEscalate := func(currentTaskID string, expectedModel string, expectedReviewRound int) (string, *string) {
		// Claim as the current model
		claimPayload := map[string]string{"agent_id": "impl-agent", "model": expectedModel}
		claimBody, _ := json.Marshal(claimPayload)
		claimReq := httptest.NewRequest("POST", "/tasks/"+currentTaskID+"/claim", bytes.NewReader(claimBody))
		claimReq.Header.Set("Authorization", authHeader)
		claimReq.Header.Set("Content-Type", "application/json")
		claimW := httptest.NewRecorder()
		server.mux.ServeHTTP(claimW, claimReq)
		if claimW.Code != http.StatusOK {
			t.Fatalf("failed to claim task as %s: got status %d", expectedModel, claimW.Code)
		}

		// Submit to move to review (spawns review tasks)
		submitPayload := map[string]interface{}{
			"agent_id": "impl-agent",
			"result":   "Work in progress",
			"links":    []map[string]string{},
		}
		submitBody, _ := json.Marshal(submitPayload)
		submitReq := httptest.NewRequest("POST", "/tasks/"+currentTaskID+"/submit", bytes.NewReader(submitBody))
		submitReq.Header.Set("Authorization", authHeader)
		submitReq.Header.Set("Content-Type", "application/json")
		submitW := httptest.NewRecorder()
		server.mux.ServeHTTP(submitW, submitReq)
		if submitW.Code != http.StatusOK {
			t.Fatalf("failed to submit task: got status %d; body: %s", submitW.Code, submitW.Body.String())
		}

		var submittedTask store.TaskWithDepsAndLinks
		json.NewDecoder(submitW.Body).Decode(&submittedTask)
		if submittedTask.ReviewRound != expectedReviewRound {
			t.Errorf("expected review_round %d, got %d", expectedReviewRound, submittedTask.ReviewRound)
		}

		// Get the review tasks for the current round (list all review tasks for project, then filter)
		listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review&state=ready", nil)
		listReq.Header.Set("Authorization", authHeader)
		listW := httptest.NewRecorder()
		server.mux.ServeHTTP(listW, listReq)

		var allReviewTasks []store.Task
		json.NewDecoder(listW.Body).Decode(&allReviewTasks)

		// Find the review task for this parent
		var reviewTaskID string
		for _, task := range allReviewTasks {
			if task.TargetTaskID != nil && *task.TargetTaskID == currentTaskID {
				reviewTaskID = task.ID
				break
			}
		}
		if reviewTaskID == "" {
			t.Fatalf("expected 1 ready review task for %s, got none", currentTaskID)
		}

		// Submit reject verdict
		submitReviewVerdict(t, server, authHeader, reviewTaskID, "reject", "Needs improvement")

		// Get the parent task to see if it escalated
		getReq := httptest.NewRequest("GET", "/tasks/"+currentTaskID, nil)
		getReq.Header.Set("Authorization", authHeader)
		getW := httptest.NewRecorder()
		server.mux.ServeHTTP(getW, getReq)

		var parentTask store.TaskWithDepsAndLinks
		json.NewDecoder(getW.Body).Decode(&parentTask)

		return currentTaskID, parentTask.SupersededBy
	}

	// Rounds 1-2: haiku task, submit and reject (no escalation yet)
	currentTaskID := taskID
	currentModel := "haiku"
	for round := 1; round <= 2; round++ {
		_, supersededBy := rejectAndEscalate(currentTaskID, currentModel, round)
		if supersededBy != nil {
			t.Fatalf("expected no escalation at round %d, but task was superseded by %s", round, *supersededBy)
		}
	}

	// Round 3: haiku task should escalate to sonnet
	_, supersededBy := rejectAndEscalate(currentTaskID, currentModel, 3)
	if supersededBy == nil {
		t.Fatalf("expected task to escalate at round 3, but SupersededBy is nil")
	}
	escalatedTaskID := *supersededBy

	// Promote the escalated task to ready
	promoteTask(escalatedTaskID)

	// Verify the escalated task is sonnet
	getReq := httptest.NewRequest("GET", "/tasks/"+escalatedTaskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var escalatedTask store.TaskWithDepsAndLinks
	json.NewDecoder(getW.Body).Decode(&escalatedTask)

	if escalatedTask.Model != "sonnet" {
		t.Errorf("expected escalated model 'sonnet', got %q", escalatedTask.Model)
	}
	if escalatedTask.ReviewRound != 0 {
		t.Errorf("expected escalated task to start at review_round 0, got %d", escalatedTask.ReviewRound)
	}

	// Continue with sonnet: rounds 1-2 before escalating to opus
	currentTaskID = escalatedTaskID
	currentModel = "sonnet"
	for round := 1; round <= 2; round++ {
		_, supersededBy := rejectAndEscalate(currentTaskID, currentModel, round)
		if supersededBy != nil {
			t.Fatalf("expected no escalation for sonnet at round %d, but task was superseded", round)
		}
	}

	// Round 3: sonnet task should escalate to opus
	_, supersededBy = rejectAndEscalate(currentTaskID, currentModel, 3)
	if supersededBy == nil {
		t.Fatalf("expected sonnet task to escalate to opus at round 3, but SupersededBy is nil")
	}
	opusTaskID := *supersededBy

	// Promote the escalated task to ready
	promoteTask(opusTaskID)

	// Verify the escalated task is opus
	getReq = httptest.NewRequest("GET", "/tasks/"+opusTaskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW = httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	json.NewDecoder(getW.Body).Decode(&escalatedTask)

	if escalatedTask.Model != "opus" {
		t.Errorf("expected final escalated model 'opus', got %q", escalatedTask.Model)
	}

	// Opus at rounds 1-2: should not block yet
	currentTaskID = opusTaskID
	currentModel = "opus"
	for round := 1; round <= 2; round++ {
		_, supersededBy := rejectAndEscalate(currentTaskID, currentModel, round)
		if supersededBy != nil {
			t.Fatalf("expected no escalation for opus at round %d, but task was superseded", round)
		}
	}

	// At round 3, opus should block (no escalation since it's the top tier)
	claimPayload := map[string]string{"agent_id": "impl-agent", "model": "opus"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+currentTaskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	submitPayload := map[string]interface{}{
		"agent_id": "impl-agent",
		"result":   "Work in progress",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+currentTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	var submittedTask store.TaskWithDepsAndLinks
	json.NewDecoder(submitW.Body).Decode(&submittedTask)

	// Get and reject via review task
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review&state=ready", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var allReviewTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&allReviewTasks)

	var reviewTaskID string
	for _, task := range allReviewTasks {
		if task.TargetTaskID != nil && *task.TargetTaskID == currentTaskID {
			reviewTaskID = task.ID
			break
		}
	}
	if reviewTaskID == "" {
		t.Fatalf("expected 1 ready review task for final round, got none")
	}

	submitReviewVerdict(t, server, authHeader, reviewTaskID, "reject", "Final rejection")

	// Check that opus task is now blocked
	getReq = httptest.NewRequest("GET", "/tasks/"+currentTaskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW = httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var finalTask store.TaskWithDepsAndLinks
	json.NewDecoder(getW.Body).Decode(&finalTask)

	if finalTask.State != "blocked" {
		t.Errorf("expected opus task to be 'blocked' at threshold, got %q", finalTask.State)
	}
	if finalTask.SupersededBy != nil {
		t.Errorf("expected no supersession for top-tier opus, but SupersededBy is %v", finalTask.SupersededBy)
	}
}

// TestEscalateOptOutBlocksAtFirstThreshold verifies that escalate=false blocks at first threshold.
func TestEscalateOptOutBlocksAtFirstThreshold(t *testing.T) {
	// Use custom thresholds for testing: haiku=2
	thresholds := map[string]int{"haiku": 2}
	server := setupTestServerWithThresholds(t, "test-token", thresholds)
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a haiku task with escalate=false
	escalateDisabled := false
	taskPayload := []store.TaskInput{
		{
			Title:      "No Escalation Task",
			Spec:       "Task with escalation disabled",
			DocumentID: docID,
			Model:      "haiku",
			Escalate:   &escalateDisabled,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote to ready
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	// Claim and submit at threshold (round 5) with a reject
	claimPayload := map[string]string{"agent_id": "impl-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Cycle through rejection loops until at threshold (2 rounds)
	for round := 0; round < 2; round++ {
		submitPayload := map[string]interface{}{
			"agent_id": "impl-agent",
			"result":   "Work in progress",
			"links":    []map[string]string{},
		}
		submitBody, _ := json.Marshal(submitPayload)
		submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
		submitReq.Header.Set("Authorization", authHeader)
		submitReq.Header.Set("Content-Type", "application/json")
		submitW := httptest.NewRecorder()
		server.mux.ServeHTTP(submitW, submitReq)

		// Get review task
		listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review&state=ready", nil)
		listReq.Header.Set("Authorization", authHeader)
		listW := httptest.NewRecorder()
		server.mux.ServeHTTP(listW, listReq)

		var allReviewTasks []store.Task
		json.NewDecoder(listW.Body).Decode(&allReviewTasks)

		var reviewTaskID string
		for _, task := range allReviewTasks {
			if task.TargetTaskID != nil && *task.TargetTaskID == taskID {
				reviewTaskID = task.ID
				break
			}
		}
		if reviewTaskID == "" {
			t.Fatalf("round %d: expected 1 review task, got none", round)
		}

		// Reject
		submitReviewVerdict(t, server, authHeader, reviewTaskID, "reject", "Needs work")

		// Re-claim for next round
		if round <= 5 {
			claimReq = httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
			claimReq.Header.Set("Authorization", authHeader)
			claimReq.Header.Set("Content-Type", "application/json")
			claimW = httptest.NewRecorder()
			server.mux.ServeHTTP(claimW, claimReq)
		}
	}

	// At round 3 (threshold exceeded), it should block instead of escalate
	submitPayload := map[string]interface{}{
		"agent_id": "impl-agent",
		"result":   "Final attempt",
		"links":    []map[string]string{},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	// Get review task
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?kind=review&state=ready", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var allReviewTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&allReviewTasks)

	var reviewTaskID string
	for _, task := range allReviewTasks {
		if task.TargetTaskID != nil && *task.TargetTaskID == taskID {
			reviewTaskID = task.ID
			break
		}
	}

	// Reject at threshold
	submitReviewVerdict(t, server, authHeader, reviewTaskID, "reject", "Still needs work")

	// Verify task is blocked (not escalated)
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var finalTask store.TaskWithDepsAndLinks
	json.NewDecoder(getW.Body).Decode(&finalTask)

	if finalTask.State != "blocked" {
		t.Errorf("expected task with escalate=false to be 'blocked' at threshold, got %q", finalTask.State)
	}
	if finalTask.SupersededBy != nil {
		t.Errorf("expected no supersession for escalate=false task, but SupersededBy is %v", finalTask.SupersededBy)
	}
}

// TestArchiveProjectAndGetArchivedAt verifies that archiving a project sets archived_at and GET returns it.
func TestArchiveProjectAndGetArchivedAt(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a project
	createPayload := map[string]string{
		"name": "archive-test-project",
		"repo": "https://github.com/example/test-repo",
	}
	createBody, _ := json.Marshal(createPayload)
	createReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(createBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var project store.Project
	json.NewDecoder(createW.Body).Decode(&project)

	// Verify initial archived_at is nil
	if project.ArchivedAt != nil {
		t.Errorf("expected ArchivedAt to be nil for new project, got %v", project.ArchivedAt)
	}

	// Archive the project
	archiveReq := httptest.NewRequest("POST", "/projects/"+project.ID+"/archive", nil)
	archiveReq.Header.Set("Authorization", authHeader)
	archiveW := httptest.NewRecorder()
	server.mux.ServeHTTP(archiveW, archiveReq)

	if archiveW.Code != http.StatusOK {
		t.Errorf("expected status 200 for archive, got %d", archiveW.Code)
	}

	var archivedProject store.Project
	json.NewDecoder(archiveW.Body).Decode(&archivedProject)

	// Verify archived_at is set
	if archivedProject.ArchivedAt == nil {
		t.Error("expected ArchivedAt to be set after archiving, got nil")
	}

	// Get the project and verify archived_at is returned
	getReq := httptest.NewRequest("GET", "/projects/"+project.ID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var retrievedProject store.Project
	json.NewDecoder(getW.Body).Decode(&retrievedProject)

	if retrievedProject.ArchivedAt == nil {
		t.Error("expected ArchivedAt in GET response, got nil")
	}
	// Compare string values, not pointers
	if *archivedProject.ArchivedAt != *retrievedProject.ArchivedAt {
		t.Errorf("archived_at mismatch: archive response %q != get response %q", *archivedProject.ArchivedAt, *retrievedProject.ArchivedAt)
	}
}

// TestListProjectsExcludesArchivedByDefault verifies that GET /projects excludes archived projects.
func TestListProjectsExcludesArchivedByDefault(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create two projects
	p1 := map[string]string{"name": "active-project", "repo": "https://github.com/example/active"}
	p1Body, _ := json.Marshal(p1)
	p1Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(p1Body))
	p1Req.Header.Set("Authorization", authHeader)
	p1Req.Header.Set("Content-Type", "application/json")
	p1W := httptest.NewRecorder()
	server.mux.ServeHTTP(p1W, p1Req)
	var activeProject store.Project
	json.NewDecoder(p1W.Body).Decode(&activeProject)

	p2 := map[string]string{"name": "archived-project", "repo": "https://github.com/example/archived"}
	p2Body, _ := json.Marshal(p2)
	p2Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(p2Body))
	p2Req.Header.Set("Authorization", authHeader)
	p2Req.Header.Set("Content-Type", "application/json")
	p2W := httptest.NewRecorder()
	server.mux.ServeHTTP(p2W, p2Req)
	var archivedProject store.Project
	json.NewDecoder(p2W.Body).Decode(&archivedProject)

	// Archive the second project
	archiveReq := httptest.NewRequest("POST", "/projects/"+archivedProject.ID+"/archive", nil)
	archiveReq.Header.Set("Authorization", authHeader)
	archiveW := httptest.NewRecorder()
	server.mux.ServeHTTP(archiveW, archiveReq)

	// List projects without include_archived
	listReq := httptest.NewRequest("GET", "/projects", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var projects []store.Project
	json.NewDecoder(listW.Body).Decode(&projects)

	// Find our projects in the list (filter by name to handle test isolation)
	var foundActive, foundArchived bool
	for _, p := range projects {
		if p.ID == activeProject.ID && p.Name == "active-project" {
			foundActive = true
		}
		if p.ID == archivedProject.ID && p.Name == "archived-project" {
			foundArchived = true
		}
	}

	// Verify only the active project is returned
	if !foundActive {
		t.Error("expected active project in list")
	}
	if foundArchived {
		t.Error("did not expect archived project in default list (should exclude archived)")
	}
}

// TestListProjectsIncludesArchivedWithFlag verifies that GET /projects?include_archived=true returns archived projects.
func TestListProjectsIncludesArchivedWithFlag(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create two projects
	p1 := map[string]string{"name": "active-project-2", "repo": "https://github.com/example/active2"}
	p1Body, _ := json.Marshal(p1)
	p1Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(p1Body))
	p1Req.Header.Set("Authorization", authHeader)
	p1Req.Header.Set("Content-Type", "application/json")
	p1W := httptest.NewRecorder()
	server.mux.ServeHTTP(p1W, p1Req)
	var activeProject store.Project
	json.NewDecoder(p1W.Body).Decode(&activeProject)

	p2 := map[string]string{"name": "archived-project-2", "repo": "https://github.com/example/archived2"}
	p2Body, _ := json.Marshal(p2)
	p2Req := httptest.NewRequest("POST", "/projects", bytes.NewReader(p2Body))
	p2Req.Header.Set("Authorization", authHeader)
	p2Req.Header.Set("Content-Type", "application/json")
	p2W := httptest.NewRecorder()
	server.mux.ServeHTTP(p2W, p2Req)
	var archivedProject store.Project
	json.NewDecoder(p2W.Body).Decode(&archivedProject)

	// Archive the second project
	archiveReq := httptest.NewRequest("POST", "/projects/"+archivedProject.ID+"/archive", nil)
	archiveReq.Header.Set("Authorization", authHeader)
	archiveW := httptest.NewRecorder()
	server.mux.ServeHTTP(archiveW, archiveReq)

	// List projects WITH include_archived=true
	listReq := httptest.NewRequest("GET", "/projects?include_archived=true", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	var projects []store.Project
	json.NewDecoder(listW.Body).Decode(&projects)

	// Verify archived_at is set on archived project (filter by name to handle test isolation)
	hasActiveProject := false
	hasArchivedProject := false
	for _, p := range projects {
		if p.ID == activeProject.ID && p.Name == "active-project-2" {
			hasActiveProject = true
			if p.ArchivedAt != nil {
				t.Errorf("expected ArchivedAt to be nil for active project, got %v", p.ArchivedAt)
			}
		}
		if p.ID == archivedProject.ID && p.Name == "archived-project-2" {
			hasArchivedProject = true
			if p.ArchivedAt == nil {
				t.Error("expected ArchivedAt to be set for archived project, got nil")
			}
		}
	}

	if !hasActiveProject {
		t.Error("active project not found in list")
	}
	if !hasArchivedProject {
		t.Error("archived project not found in list")
	}
}

// TestListTasksWithFieldsSummary verifies fields=summary omits spec and result.
func TestListTasksWithFieldsSummary(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task with spec and result
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "This is the spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d", createW.Code)
	}

	// List with fields=summary
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?fields=summary", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []map[string]interface{}
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(tasks))
	}

	task := tasks[0]
	// Verify spec and result are absent
	if _, hasSpec := task["spec"]; hasSpec {
		t.Error("spec should be absent in summary response")
	}
	if _, hasResult := task["result"]; hasResult {
		t.Error("result should be absent in summary response")
	}

	// Verify other fields are present
	if _, hasID := task["id"]; !hasID {
		t.Error("id should be present in summary response")
	}
	if _, hasTitle := task["title"]; !hasTitle {
		t.Error("title should be present in summary response")
	}
	if _, hasState := task["state"]; !hasState {
		t.Error("state should be present in summary response")
	}
}

// TestListTasksWithoutFieldsSummary verifies spec and result are present without fields=summary.
func TestListTasksWithoutFieldsSummary(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task with spec
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "This is the spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	// List without fields parameter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []map[string]interface{}
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 task, got %d", len(tasks))
	}

	task := tasks[0]
	// Verify spec is present
	if _, hasSpec := task["spec"]; !hasSpec {
		t.Error("spec should be present in normal task response")
	}
	if spec, ok := task["spec"].(string); !ok || spec != "This is the spec" {
		t.Errorf("expected spec 'This is the spec', got %v", task["spec"])
	}
	// Verify result field is present (even if nil)
	if _, hasResult := task["result"]; !hasResult {
		t.Error("result field should be present in normal task response")
	}
}

// TestListTasksFieldsSummaryComposesWithFilters verifies fields=summary composes with state= and kind=.
func TestListTasksFieldsSummaryComposesWithFilters(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create tasks
	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "Spec 1",
			DocumentID: docID,
		},
		{
			Title:      "Task 2",
			Spec:       "Spec 2",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d", createW.Code)
	}

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)

	// Manually convert one task to review kind
	conn := server.store.Conn()
	reviewTaskID := createdTasks[1].ID
	_, err := conn.ExecContext(context.Background(), "UPDATE task SET kind = 'review' WHERE id = ?", reviewTaskID)
	if err != nil {
		t.Fatalf("failed to set task to review kind: %v", err)
	}

	// Test 1: List with fields=summary and kind=implement filter
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?fields=summary&kind=implement", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW.Code)
	}

	var tasks []map[string]interface{}
	if err := json.NewDecoder(listW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 task with kind=implement, got %d", len(tasks))
	}

	task := tasks[0]
	// Verify spec and result are absent
	if _, hasSpec := task["spec"]; hasSpec {
		t.Error("spec should be absent in summary response")
	}
	if _, hasResult := task["result"]; hasResult {
		t.Error("result should be absent in summary response")
	}

	// Verify kind filter was applied
	if kind, ok := task["kind"]; !ok || kind != "implement" {
		t.Errorf("expected kind 'implement', got %v", kind)
	}

	// Test 2: List with fields=summary and state=backlog filter
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?fields=summary&state=backlog", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	if listW2.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", listW2.Code)
	}

	var tasks2 []map[string]interface{}
	if err := json.NewDecoder(listW2.Body).Decode(&tasks2); err != nil {
		t.Fatalf("failed to decode tasks: %v", err)
	}

	// Both tasks should be in backlog state (initial state after creation)
	if len(tasks2) != 2 {
		t.Errorf("expected 2 tasks with state=backlog, got %d", len(tasks2))
	}

	for i, task2 := range tasks2 {
		// Verify spec and result are absent
		if _, hasSpec := task2["spec"]; hasSpec {
			t.Error("spec should be absent in summary response with state= filter")
		}
		if _, hasResult := task2["result"]; hasResult {
			t.Error("result should be absent in summary response with state= filter")
		}

		// Verify state filter was applied
		if state, ok := task2["state"]; !ok || state != "backlog" {
			t.Errorf("task %d: expected state 'backlog', got %v", i, state)
		}
	}
}

// TestUpdateEscalationSucceedsWithTrue verifies that updating escalate to true succeeds.
func TestUpdateEscalationSucceedsWithTrue(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task with escalate=false
	escalateFalse := false
	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
			Model:      "haiku",
			Escalate:   &escalateFalse,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Update escalate to true
	updatePayload := map[string]interface{}{
		"escalate": true,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var updatedTask store.Task
	if err := json.NewDecoder(updateW.Body).Decode(&updatedTask); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if updatedTask.ID != taskID {
		t.Errorf("expected task id %q, got %q", taskID, updatedTask.ID)
	}
	if updatedTask.Escalate != true {
		t.Errorf("expected escalate=true, got %v", updatedTask.Escalate)
	}
}

// TestUpdateEscalationSucceedsWithFalse verifies that updating escalate to false succeeds.
func TestUpdateEscalationSucceedsWithFalse(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a task with escalate=true (default)
	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
			Model:      "haiku",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Update escalate to false
	updatePayload := map[string]interface{}{
		"escalate": false,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var updatedTask store.Task
	if err := json.NewDecoder(updateW.Body).Decode(&updatedTask); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if updatedTask.ID != taskID {
		t.Errorf("expected task id %q, got %q", taskID, updatedTask.ID)
	}
	if updatedTask.Escalate != false {
		t.Errorf("expected escalate=false, got %v", updatedTask.Escalate)
	}
}

// TestUpdateEscalationRequiresAuth verifies that the escalation endpoint requires auth.
func TestUpdateEscalationRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Try to update without auth
	updatePayload := map[string]interface{}{
		"escalate": true,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusUnauthorized {
		t.Fatalf("expected status 401, got %d", updateW.Code)
	}
}

// escalationBaseline captures the pre-request state of a task so a rejected escalation PATCH can
// be proven to have mutated nothing.
type escalationBaseline struct {
	escalate bool
	state    string
	events   []store.Event
}

// captureEscalationBaseline records a task's current escalate flag, state, and full event history
// through the API so it can be compared after an invalid request.
func captureEscalationBaseline(t *testing.T, server *Server, authHeader, taskID string) escalationBaseline {
	t.Helper()
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var task store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode baseline task: %v", err)
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+taskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)
	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode baseline events: %v", err)
	}

	return escalationBaseline{escalate: task.Escalate, state: task.State, events: events}
}

// assertEscalationUnchanged verifies that a rejected escalation PATCH did not mutate the task:
// the escalate flag, state, and prior event history must all be identical to the captured baseline.
func assertEscalationUnchanged(t *testing.T, server *Server, authHeader, taskID string, baseline escalationBaseline) {
	t.Helper()
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var after store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&after); err != nil {
		t.Fatalf("failed to decode task after rejected request: %v", err)
	}
	if after.Escalate != baseline.escalate {
		t.Errorf("escalate mutated by rejected request: want %v, got %v", baseline.escalate, after.Escalate)
	}
	if after.State != baseline.state {
		t.Errorf("state mutated by rejected request: want %q, got %q", baseline.state, after.State)
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+taskID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)
	var eventsAfter []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&eventsAfter); err != nil {
		t.Fatalf("failed to decode events after rejected request: %v", err)
	}
	if len(eventsAfter) != len(baseline.events) {
		t.Errorf("event history changed by rejected request: want %d events, got %d", len(baseline.events), len(eventsAfter))
	}
	for i, want := range baseline.events {
		if i >= len(eventsAfter) {
			break
		}
		if got := eventsAfter[i]; got.ID != want.ID || got.Kind != want.Kind || got.Actor != want.Actor {
			t.Errorf("prior event %d changed by rejected request: want %+v, got %+v", i, want, got)
		}
	}
}

// TestUpdateEscalationMissingFieldReturns400 verifies that missing escalate field returns 400.
func TestUpdateEscalationMissingFieldReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	baseline := captureEscalationBaseline(t, server, authHeader, taskID)

	// Try to update with empty payload
	updatePayload := map[string]interface{}{}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error field is not a map: %v", errResp)
	}
	if code, ok := errObj["code"]; !ok || code != "MISSING_FIELD" {
		t.Errorf("expected error code MISSING_FIELD, got %v", code)
	}

	// The rejected request must not have mutated the task.
	assertEscalationUnchanged(t, server, authHeader, taskID, baseline)
}

// TestUpdateEscalationNullFieldReturns400 verifies that null escalate field returns 400.
func TestUpdateEscalationNullFieldReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	baseline := captureEscalationBaseline(t, server, authHeader, taskID)

	// Try to update with null escalate
	updatePayload := map[string]interface{}{
		"escalate": nil,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error field is not a map: %v", errResp)
	}
	if code, ok := errObj["code"]; !ok || code != "NULL_FIELD" {
		t.Errorf("expected error code NULL_FIELD, got %v", code)
	}

	// The rejected request must not have mutated the task.
	assertEscalationUnchanged(t, server, authHeader, taskID, baseline)
}

// TestUpdateEscalationStringFieldReturns400 verifies that string escalate field returns 400.
func TestUpdateEscalationStringFieldReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	baseline := captureEscalationBaseline(t, server, authHeader, taskID)

	// Try to update with string escalate
	updateBody := []byte(`{"escalate": "true"}`)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error field is not a map: %v", errResp)
	}
	if code, ok := errObj["code"]; !ok || code != "INVALID_FIELD_TYPE" {
		t.Errorf("expected error code INVALID_FIELD_TYPE, got %v", code)
	}

	// The rejected request must not have mutated the task.
	assertEscalationUnchanged(t, server, authHeader, taskID, baseline)
}

// TestUpdateEscalationUnknownFieldReturns400 verifies that unknown fields return 400.
func TestUpdateEscalationUnknownFieldReturns400(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	baseline := captureEscalationBaseline(t, server, authHeader, taskID)

	// Try to update with unknown field
	updateBody := []byte(`{"escalate": true, "unknown_field": "value"}`)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var errResp map[string]interface{}
	json.NewDecoder(updateW.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error field is not a map: %v", errResp)
	}
	if code, ok := errObj["code"]; !ok || code != "UNKNOWN_FIELD" {
		t.Errorf("expected error code UNKNOWN_FIELD, got %v", code)
	}

	// The rejected request must not have mutated the task.
	assertEscalationUnchanged(t, server, authHeader, taskID, baseline)
}

// TestUpdateEscalationMissingTaskReturns404 verifies that missing task returns 404.
func TestUpdateEscalationMissingTaskReturns404(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	updatePayload := map[string]interface{}{
		"escalate": true,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/non-existent-id/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusNotFound {
		t.Fatalf("expected status 404, got %d", updateW.Code)
	}
}

// TestUpdateEscalationTerminalTaskReturns409 verifies that terminal tasks cannot be updated.
func TestUpdateEscalationTerminalTaskReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Manually set task to a terminal state (done) to test rejection
	_, err := server.store.Conn().ExecContext(context.Background(),
		"UPDATE task SET state = ? WHERE id = ?", "done", taskID)
	if err != nil {
		t.Fatalf("failed to set task to done: %v", err)
	}

	// Try to update escalate on terminal task
	updatePayload := map[string]interface{}{
		"escalate": false,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusConflict {
		t.Fatalf("expected status 409, got %d; body: %s", updateW.Code, updateW.Body.String())
	}
}

// TestUpdateEscalationBlockedTaskSucceeds verifies that escalate can be changed on a task in
// state=blocked (reached via /transition, not the unrelated held flag set by /hold) and that the
// update does not unblock or otherwise resume the task.
func TestUpdateEscalationBlockedTaskSucceeds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Promote and claim so the task is in an active state that can transition to blocked.
	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Transition to state=blocked via the transition API.
	transitionPayload := map[string]interface{}{
		"to":   "blocked",
		"note": "Blocked on external dependency",
	}
	transitionBody, _ := json.Marshal(transitionPayload)
	transitionReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/transition", bytes.NewReader(transitionBody))
	transitionReq.Header.Set("Authorization", authHeader)
	transitionReq.Header.Set("Content-Type", "application/json")
	transitionW := httptest.NewRecorder()
	server.mux.ServeHTTP(transitionW, transitionReq)

	var blockedTask store.Task
	if err := json.NewDecoder(transitionW.Body).Decode(&blockedTask); err != nil {
		t.Fatalf("failed to decode transition response: %v", err)
	}
	if blockedTask.State != "blocked" {
		t.Fatalf("precondition failed: expected state 'blocked', got %q", blockedTask.State)
	}

	// Update escalate on the now-blocked task.
	updatePayload := map[string]interface{}{
		"escalate": false,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var updatedTask store.Task
	if err := json.NewDecoder(updateW.Body).Decode(&updatedTask); err != nil {
		t.Fatalf("failed to decode update response: %v", err)
	}
	if updatedTask.State != "blocked" {
		t.Errorf("expected state to remain 'blocked', got %q", updatedTask.State)
	}
	if updatedTask.Escalate != false {
		t.Errorf("expected escalate to be false, got %v", updatedTask.Escalate)
	}
}

// TestUpdateEscalationPreservesOtherFields verifies through the API that state, dependencies, and
// prior event history remain intact after changing the escalation policy.
func TestUpdateEscalationPreservesOtherFields(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Task 1",
			Spec:       "Task 1 spec",
			DocumentID: docID,
		},
		{
			Title:      "Task 2",
			Spec:       "Task 2 spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	task1ID := createdTasks[0].ID
	task2ID := createdTasks[1].ID

	// Set task2 to depend on task1
	depPayload := map[string]interface{}{
		"depends_on": []string{task1ID},
	}
	depBody, _ := json.Marshal(depPayload)
	depReq := httptest.NewRequest("PATCH", "/tasks/"+task2ID, bytes.NewReader(depBody))
	depReq.Header.Set("Authorization", authHeader)
	depReq.Header.Set("Content-Type", "application/json")
	depW := httptest.NewRecorder()
	server.mux.ServeHTTP(depW, depReq)

	// Record prior history on task2 by promoting and claiming it, which appends a "claim" event.
	promoteReq := httptest.NewRequest("POST", "/tasks/"+task2ID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	claimPayload := map[string]string{"agent_id": "test-agent", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+task2ID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	// Get the original task (with deps) and its event history to compare against.
	getReq := httptest.NewRequest("GET", "/tasks/"+task2ID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)

	var originalTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&originalTask); err != nil {
		t.Fatalf("failed to decode original task: %v", err)
	}
	if len(originalTask.DependsOn) != 1 || originalTask.DependsOn[0] != task1ID {
		t.Fatalf("precondition failed: expected task2 to depend on task1, got %v", originalTask.DependsOn)
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+task2ID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)

	var originalEvents []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&originalEvents); err != nil {
		t.Fatalf("failed to decode original events: %v", err)
	}
	if len(originalEvents) == 0 {
		t.Fatalf("precondition failed: expected at least one prior event")
	}

	// Update escalate
	updatePayload := map[string]interface{}{
		"escalate": false,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+task2ID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	var updatedTask store.Task
	json.NewDecoder(updateW.Body).Decode(&updatedTask)

	// Verify state, model, and review round are preserved
	if updatedTask.State != originalTask.State {
		t.Errorf("expected state %q, got %q", originalTask.State, updatedTask.State)
	}
	if updatedTask.Model != originalTask.Model {
		t.Errorf("expected model %q, got %q", originalTask.Model, updatedTask.Model)
	}
	if updatedTask.ReviewRound != originalTask.ReviewRound {
		t.Errorf("expected review_round %d, got %d", originalTask.ReviewRound, updatedTask.ReviewRound)
	}
	if updatedTask.Title != originalTask.Title {
		t.Errorf("expected title %q, got %q", originalTask.Title, updatedTask.Title)
	}

	// Verify dependencies remain intact through the API.
	getAfterReq := httptest.NewRequest("GET", "/tasks/"+task2ID, nil)
	getAfterReq.Header.Set("Authorization", authHeader)
	getAfterW := httptest.NewRecorder()
	server.mux.ServeHTTP(getAfterW, getAfterReq)

	var taskAfter store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getAfterW.Body).Decode(&taskAfter); err != nil {
		t.Fatalf("failed to decode task after update: %v", err)
	}
	if len(taskAfter.DependsOn) != 1 || taskAfter.DependsOn[0] != task1ID {
		t.Errorf("expected depends_on to remain [%q], got %v", task1ID, taskAfter.DependsOn)
	}

	// Verify prior event history remains intact (the escalation update may append its own
	// policy-change event, but every event that existed before it must still be present).
	eventsAfterReq := httptest.NewRequest("GET", "/tasks/"+task2ID+"/events", nil)
	eventsAfterReq.Header.Set("Authorization", authHeader)
	eventsAfterW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsAfterW, eventsAfterReq)

	var eventsAfter []store.Event
	if err := json.NewDecoder(eventsAfterW.Body).Decode(&eventsAfter); err != nil {
		t.Fatalf("failed to decode events after update: %v", err)
	}
	if len(eventsAfter) < len(originalEvents) {
		t.Fatalf("expected at least %d events after update, got %d", len(originalEvents), len(eventsAfter))
	}
	for i, want := range originalEvents {
		got := eventsAfter[i]
		if got.ID != want.ID || got.Kind != want.Kind || got.Actor != want.Actor {
			t.Errorf("prior event %d changed: want %+v, got %+v", i, want, got)
		}
	}
}

// TestUpdateEscalationIdempotent verifies that repeating the same value is idempotent.
func TestUpdateEscalationIdempotent(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	escalateFalse := false
	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
			Escalate:   &escalateFalse,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Update escalate to false (same value)
	updatePayload := map[string]interface{}{
		"escalate": false,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", updateW.Code, updateW.Body.String())
	}

	var updatedTask store.Task
	if err := json.NewDecoder(updateW.Body).Decode(&updatedTask); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if updatedTask.Escalate != false {
		t.Errorf("expected escalate=false, got %v", updatedTask.Escalate)
	}
}

// TestUpdateEscalationFullIDResolution verifies that full task ID works.
func TestUpdateEscalationFullIDResolution(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Update using full ID
	updatePayload := map[string]interface{}{
		"escalate": true,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskID+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", updateW.Code)
	}
}

// TestUpdateEscalationPrefixIDResolution verifies that unique prefix ID resolution works.
func TestUpdateEscalationPrefixIDResolution(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:      "Test Task",
			Spec:       "Test spec",
			DocumentID: docID,
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	// Get the first 8 characters as a unique prefix
	taskIDPrefix := taskID[:8]

	// Update using prefix ID
	updatePayload := map[string]interface{}{
		"escalate": true,
	}
	updateBody, _ := json.Marshal(updatePayload)
	updateReq := httptest.NewRequest("PATCH", "/tasks/"+taskIDPrefix+"/escalation", bytes.NewReader(updateBody))
	updateReq.Header.Set("Authorization", authHeader)
	updateReq.Header.Set("Content-Type", "application/json")
	updateW := httptest.NewRecorder()
	server.mux.ServeHTTP(updateW, updateReq)

	if updateW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", updateW.Code)
	}
}

// TestPprofDisabledReturns404 verifies that /debug/pprof/ and its sub-routes return 404
// when pprof is not enabled, exactly as if the feature didn't exist.
func TestPprofDisabledReturns404(t *testing.T) {
	server := setupTestServerWithPprof(t, "test-token", false)

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/profile", "/debug/pprof/cmdline"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Errorf("path %s: expected status 404, got %d", path, w.Code)
		}
	}
}

// TestPprofEnabledRequiresAuth verifies that every registered pprof route, including
// named-profile sub-routes, goes through the bearer-token auth middleware.
func TestPprofEnabledRequiresAuth(t *testing.T) {
	server := setupTestServerWithPprof(t, "test-token", true)

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/goroutine", "/debug/pprof/cmdline"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Errorf("path %s: unauthenticated request: expected status 401, got %d", path, w.Code)
		}
	}
}

// TestPprofEnabledAuthenticatedIndex verifies that an authenticated request to the pprof
// index succeeds once pprof is enabled.
func TestPprofEnabledAuthenticatedIndex(t *testing.T) {
	server := setupTestServerWithPprof(t, "test-token", true)

	req := httptest.NewRequest("GET", "/debug/pprof/", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", w.Code)
	}
}

// TestPprofEnabledAuthenticatedNamedProfile verifies that an authenticated request to a
// named profile sub-route (e.g. heap) succeeds once pprof is enabled.
func TestPprofEnabledAuthenticatedNamedProfile(t *testing.T) {
	server := setupTestServerWithPprof(t, "test-token", true)

	req := httptest.NewRequest("GET", "/debug/pprof/heap", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", w.Code)
	}
}

// logCapture captures slog output for testing.
type logCapture struct {
	records []*slog.Record
}

func (lc *logCapture) Enabled(ctx context.Context, level slog.Level) bool {
	return true
}

func (lc *logCapture) Handle(ctx context.Context, record slog.Record) error {
	lc.records = append(lc.records, &record)
	return nil
}

func (lc *logCapture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return lc
}

func (lc *logCapture) WithGroup(name string) slog.Handler {
	return lc
}

// TestLatencyLoggingSlowRequest verifies a slow request produces an INFO record with correct fields.
func TestLatencyLoggingSlowRequest(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	// Use threshold 0ms so all requests are considered slow
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 0, logger)

	// Create a project first
	ctx := context.Background()
	_, err = s.CreateProject(ctx, "test", "repo")
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	// Test a protected endpoint (all requests are slow with 0ms threshold)
	req := httptest.NewRequest("GET", "/projects", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	if len(capture.records) != 1 {
		t.Fatalf("expected exactly one log record, got %d", len(capture.records))
	}

	record := capture.records[0]
	if record.Level != slog.LevelInfo {
		t.Errorf("expected INFO level, got %v", record.Level)
	}

	// Check all required fields
	method := getAttrValue(record, "method")
	if method != "GET" {
		t.Errorf("expected method 'GET', got %q", method)
	}

	pattern := getAttrValue(record, "pattern")
	if pattern != "GET /projects" {
		t.Errorf("expected pattern 'GET /projects', got %q", pattern)
	}

	status := getAttrValue(record, "status")
	if status != "200" {
		t.Errorf("expected status '200', got %q", status)
	}

	bytesStr := getAttrValue(record, "bytes")
	if bytesStr == "" {
		t.Errorf("expected bytes field to be present")
	}
	bytesVal, err := strconv.Atoi(bytesStr)
	if err != nil {
		t.Errorf("expected bytes to be an integer, got: %q", bytesStr)
	}
	expectedBytes := w.Body.Len()
	if bytesVal != expectedBytes {
		t.Errorf("expected bytes %d, got %d", expectedBytes, bytesVal)
	}

	durationMsStr := getAttrValue(record, "duration_ms")
	if durationMsStr == "" {
		t.Errorf("expected duration_ms field to be present")
	}
	durationMsVal, err := strconv.Atoi(durationMsStr)
	if err != nil {
		t.Errorf("expected duration_ms to be an integer, got: %q", durationMsStr)
	}
	if durationMsVal < 0 {
		t.Errorf("expected duration_ms to be >= 0, got %d", durationMsVal)
	}
}

// TestLatencyLoggingFastRequest verifies a fast request produces a DEBUG record, not INFO.
func TestLatencyLoggingFastRequest(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	// Use very high threshold (10 seconds) so normal requests are fast
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 10000, logger)

	// Create a project first
	ctx := context.Background()
	_, err = s.CreateProject(ctx, "test", "repo")
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	// Test a protected endpoint (fast relative to high threshold)
	req := httptest.NewRequest("GET", "/projects", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	if len(capture.records) != 1 {
		t.Fatalf("expected exactly one log record, got %d", len(capture.records))
	}

	record := capture.records[0]
	if record.Level != slog.LevelDebug {
		t.Errorf("expected DEBUG level for fast request, got %v", record.Level)
	}
}

// TestLatencyLoggingHealthzExcluded verifies /healthz is not logged.
func TestLatencyLoggingHealthzExcluded(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 500, logger)

	req := httptest.NewRequest("GET", "/healthz", nil)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	// /healthz should not be logged (even with a logger configured)
	if len(capture.records) > 0 {
		t.Errorf("expected no log records for /healthz, got %d", len(capture.records))
	}
}

// getAttrValue extracts the value of an attribute by key from record attrs.
func getAttrValue(record *slog.Record, key string) string {
	var result string
	record.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			result = a.Value.String()
			return false
		}
		return true
	})
	return result
}

// TestLatencyLoggingQueryParams verifies query parameter names (not values) are logged.
func TestLatencyLoggingQueryParams(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 0, logger)

	// Create a project first
	ctx := context.Background()
	project, err := s.CreateProject(ctx, "test", "repo")
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	req := httptest.NewRequest("GET", "/projects?claimable=true&model=haiku", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	if len(capture.records) == 0 {
		t.Errorf("expected log record, got none")
	}

	// Check that query params are logged but not their values
	if len(capture.records) > 0 {
		record := capture.records[0]
		queryParams := getAttrValue(record, "query_params")
		if !strings.Contains(queryParams, "claimable") || !strings.Contains(queryParams, "model") {
			t.Errorf("expected query param names in log, got: %s", queryParams)
		}
		if strings.Contains(queryParams, "true") || strings.Contains(queryParams, "haiku") {
			t.Errorf("expected query param values NOT in log, got: %s", queryParams)
		}
	}

	_ = project
}

// TestNoOpRegressionWithDependentReady verifies that an agent_merge=false task submitted
// with only a no_op link (no PR) moves to done after two independent reviewers approve,
// no merge task is created, and a ready dependent becomes claimable.
// Also includes a PR-backed agent_merge=false control that remains approved.
func TestNoOpRegressionWithDependentReady(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create implement task with agent_merge=false (default) and two reviewers
	taskPayload := []store.TaskInput{
		{
			Key:          "impl-noop",
			Title:        "No-op implementation",
			Spec:         "Implement with no-op link submission",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus", "sonnet"},
			AgentMerge:   false,
		},
		{
			Key:          "impl-pr-control",
			Title:        "PR-backed implementation (control)",
			Spec:         "Implement with normal PR submission",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus"},
			AgentMerge:   false,
		},
		{
			Key:        "dependent-task",
			Title:      "Dependent task",
			Spec:       "This task depends on the no-op task",
			DocumentID: docID,
			DependsOn:  []string{"impl-noop"},
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	if createW.Code != http.StatusCreated {
		t.Fatalf("failed to create tasks: got status %d; body: %s", createW.Code, createW.Body.String())
	}

	var createdTasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode created tasks: %v", err)
	}

	if len(createdTasks) != 3 {
		t.Fatalf("expected 3 tasks, got %d", len(createdTasks))
	}

	noOpTaskID := createdTasks[0].ID
	prControlTaskID := createdTasks[1].ID
	dependentTaskID := createdTasks[2].ID

	// Promote all tasks to ready
	for _, task := range []string{noOpTaskID, prControlTaskID, dependentTaskID} {
		promoteReq := httptest.NewRequest("POST", "/tasks/"+task+"/promote", nil)
		promoteReq.Header.Set("Authorization", authHeader)
		promoteW := httptest.NewRecorder()
		server.mux.ServeHTTP(promoteW, promoteReq)
		if promoteW.Code != http.StatusOK {
			t.Fatalf("failed to promote task %s: got status %d", task, promoteW.Code)
		}
	}

	// Claim and submit the no-op task with only no_op link
	claimPayload := map[string]string{"agent_id": "agent-noop", "model": "haiku"}
	claimBody, _ := json.Marshal(claimPayload)
	claimReq := httptest.NewRequest("POST", "/tasks/"+noOpTaskID+"/claim", bytes.NewReader(claimBody))
	claimReq.Header.Set("Authorization", authHeader)
	claimReq.Header.Set("Content-Type", "application/json")
	claimW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimW, claimReq)

	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim no-op task: got status %d", claimW.Code)
	}

	// Submit with only no_op link (no PR link)
	submitPayload := map[string]interface{}{
		"agent_id": "agent-noop",
		"result":   "Verified no-op",
		"links":    []map[string]string{{"kind": "no_op", "value": "acceptance already satisfied on main at abc123"}},
	}
	submitBody, _ := json.Marshal(submitPayload)
	submitReq := httptest.NewRequest("POST", "/tasks/"+noOpTaskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("failed to submit no-op task: got status %d; body: %s", submitW.Code, submitW.Body.String())
	}

	var submittedTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(submitW.Body).Decode(&submittedTask); err != nil {
		t.Fatalf("failed to decode submit response: %v", err)
	}

	if submittedTask.State != "review" {
		t.Errorf("expected state 'review' after submit, got %q", submittedTask.State)
	}

	// Check that dependent is NOT claimable while parent is in review
	listBeforeReviewReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?claimable=true", nil)
	listBeforeReviewReq.Header.Set("Authorization", authHeader)
	listBeforeReviewW := httptest.NewRecorder()
	server.mux.ServeHTTP(listBeforeReviewW, listBeforeReviewReq)

	if listBeforeReviewW.Code != http.StatusOK {
		t.Fatalf("failed to get claimable tasks before review: got status %d", listBeforeReviewW.Code)
	}

	var claimableBeforeReview []store.Task
	if err := json.NewDecoder(listBeforeReviewW.Body).Decode(&claimableBeforeReview); err != nil {
		t.Fatalf("failed to decode claimable tasks before review: %v", err)
	}

	for _, task := range claimableBeforeReview {
		if task.ID == dependentTaskID {
			t.Error("dependent should not be claimable while parent is in review (before any approvals)")
		}
	}

	// Verify dependent task is in ready state
	dependentBeforeReviewReq := httptest.NewRequest("GET", "/tasks/"+dependentTaskID, nil)
	dependentBeforeReviewReq.Header.Set("Authorization", authHeader)
	dependentBeforeReviewW := httptest.NewRecorder()
	server.mux.ServeHTTP(dependentBeforeReviewW, dependentBeforeReviewReq)

	if dependentBeforeReviewW.Code != http.StatusOK {
		t.Fatalf("failed to get dependent task: got status %d", dependentBeforeReviewW.Code)
	}

	var dependentTaskBefore store.TaskWithDepsAndLinks
	if err := json.NewDecoder(dependentBeforeReviewW.Body).Decode(&dependentTaskBefore); err != nil {
		t.Fatalf("failed to decode dependent task: %v", err)
	}

	if dependentTaskBefore.State != "ready" {
		t.Errorf("expected dependent task state 'ready' while parent is in review, got %q", dependentTaskBefore.State)
	}

	// Get all tasks to find review tasks for the no-op implementation
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)

	if listW.Code != http.StatusOK {
		t.Fatalf("failed to get task list: got status %d", listW.Code)
	}

	var allTasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&allTasks); err != nil {
		t.Fatalf("failed to decode task list: %v", err)
	}

	// Find review tasks for the no-op task (should be 2: opus and sonnet)
	// Map review task IDs to their models from the list
	reviewTaskToModel := make(map[string]string)
	for _, task := range allTasks {
		if task.Kind == "review" && task.TargetTaskID != nil && *task.TargetTaskID == noOpTaskID {
			reviewTaskToModel[task.ID] = task.Model
		}
	}

	if len(reviewTaskToModel) != 2 {
		t.Fatalf("expected 2 review tasks for no-op task, got %d; all tasks: %v", len(reviewTaskToModel), len(allTasks))
	}

	// Claim and approve from both reviewers using each task's actual model
	// We need to track approvals to check dependent state after first and second approval
	approvalCount := 0
	for reviewTaskID, model := range reviewTaskToModel {
		reviewClaimPayload := map[string]string{"agent_id": "reviewer-" + model + "-noop", "model": model}
		reviewClaimBody, _ := json.Marshal(reviewClaimPayload)
		reviewClaimReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/claim", bytes.NewReader(reviewClaimBody))
		reviewClaimReq.Header.Set("Authorization", authHeader)
		reviewClaimReq.Header.Set("Content-Type", "application/json")
		reviewClaimW := httptest.NewRecorder()
		server.mux.ServeHTTP(reviewClaimW, reviewClaimReq)

		if reviewClaimW.Code != http.StatusOK {
			t.Fatalf("failed to claim review task: got status %d", reviewClaimW.Code)
		}

		// Submit approval
		reviewSubmitPayload := map[string]interface{}{
			"agent_id": "reviewer-" + model + "-noop",
			"result":   "Verified no-op approach",
			"verdict":  "approve",
		}
		reviewSubmitBody, _ := json.Marshal(reviewSubmitPayload)
		reviewSubmitReq := httptest.NewRequest("POST", "/tasks/"+reviewTaskID+"/submit", bytes.NewReader(reviewSubmitBody))
		reviewSubmitReq.Header.Set("Authorization", authHeader)
		reviewSubmitReq.Header.Set("Content-Type", "application/json")
		reviewSubmitW := httptest.NewRecorder()
		server.mux.ServeHTTP(reviewSubmitW, reviewSubmitReq)

		if reviewSubmitW.Code != http.StatusOK {
			t.Fatalf("failed to submit review approval from %s: got status %d; body: %s", model, reviewSubmitW.Code, reviewSubmitW.Body.String())
		}

		approvalCount++

		// After first approval, check that dependent is still not claimable
		if approvalCount == 1 {
			listAfterFirstApprovalReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?claimable=true", nil)
			listAfterFirstApprovalReq.Header.Set("Authorization", authHeader)
			listAfterFirstApprovalW := httptest.NewRecorder()
			server.mux.ServeHTTP(listAfterFirstApprovalW, listAfterFirstApprovalReq)

			if listAfterFirstApprovalW.Code != http.StatusOK {
				t.Fatalf("failed to get claimable tasks after first approval: got status %d", listAfterFirstApprovalW.Code)
			}

			var claimableAfterFirstApproval []store.Task
			if err := json.NewDecoder(listAfterFirstApprovalW.Body).Decode(&claimableAfterFirstApproval); err != nil {
				t.Fatalf("failed to decode claimable tasks after first approval: %v", err)
			}

			for _, task := range claimableAfterFirstApproval {
				if task.ID == dependentTaskID {
					t.Error("dependent should not be claimable after only one reviewer approved")
				}
			}
		}
	}

	// Check the no-op task state after all reviewers approved
	getAfterApprovalReq := httptest.NewRequest("GET", "/tasks/"+noOpTaskID, nil)
	getAfterApprovalReq.Header.Set("Authorization", authHeader)
	getAfterApprovalW := httptest.NewRecorder()
	server.mux.ServeHTTP(getAfterApprovalW, getAfterApprovalReq)

	if getAfterApprovalW.Code != http.StatusOK {
		t.Fatalf("failed to get no-op task after approval: got status %d", getAfterApprovalW.Code)
	}

	var taskAfterApproval store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getAfterApprovalW.Body).Decode(&taskAfterApproval); err != nil {
		t.Fatalf("failed to decode task after approval: %v", err)
	}

	if taskAfterApproval.State != "done" {
		t.Errorf("expected no-op task state 'done' after both reviewers approve, got %q", taskAfterApproval.State)
	}

	// Verify no PR link exists (only no_op link)
	hasPRLink := false
	hasNoOpLink := false
	for _, link := range taskAfterApproval.Links {
		if link.Kind == "pr" {
			hasPRLink = true
		}
		if link.Kind == "no_op" {
			hasNoOpLink = true
		}
	}
	if hasPRLink {
		t.Error("expected no PR link for no-op submission")
	}
	if !hasNoOpLink {
		t.Error("expected no_op link to be present")
	}

	// Re-list tasks after approval to check for merge task (merge tasks spawn on approval)
	listAfterApprovalReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listAfterApprovalReq.Header.Set("Authorization", authHeader)
	listAfterApprovalW := httptest.NewRecorder()
	server.mux.ServeHTTP(listAfterApprovalW, listAfterApprovalReq)

	if listAfterApprovalW.Code != http.StatusOK {
		t.Fatalf("failed to get task list after approval: got status %d", listAfterApprovalW.Code)
	}

	var tasksAfterApproval []store.Task
	if err := json.NewDecoder(listAfterApprovalW.Body).Decode(&tasksAfterApproval); err != nil {
		t.Fatalf("failed to decode task list after approval: %v", err)
	}

	// Assert parent task is done
	if taskAfterApproval.State != "done" {
		t.Errorf("expected no-op task state 'done' after both reviewers approve, got %q", taskAfterApproval.State)
	}

	// Verify no merge task was created for the no-op task
	mergeTaskExists := false
	for _, task := range tasksAfterApproval {
		if task.Kind == "merge" && task.TargetTaskID != nil && *task.TargetTaskID == noOpTaskID {
			mergeTaskExists = true
			break
		}
	}
	if mergeTaskExists {
		t.Error("expected no merge task to be created for no-op submission")
	}

	// Verify the dependent task is now claimable (parent is done)
	claimableReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?claimable=true", nil)
	claimableReq.Header.Set("Authorization", authHeader)
	claimableW := httptest.NewRecorder()
	server.mux.ServeHTTP(claimableW, claimableReq)

	if claimableW.Code != http.StatusOK {
		t.Fatalf("failed to get claimable tasks after finalization: got status %d", claimableW.Code)
	}

	var claimableTasks []store.Task
	if err := json.NewDecoder(claimableW.Body).Decode(&claimableTasks); err != nil {
		t.Fatalf("failed to decode claimable tasks: %v", err)
	}

	dependentIsClaimable := false
	for _, task := range claimableTasks {
		if task.ID == dependentTaskID {
			dependentIsClaimable = true
			break
		}
	}
	if !dependentIsClaimable {
		t.Errorf("expected dependent task to be claimable after parent is done, but it's not in claimable list. Claimable tasks: %d", len(claimableTasks))
	}

	// Now test the PR-backed control: claim and submit with normal PR link
	controlClaimPayload := map[string]string{"agent_id": "agent-pr-control", "model": "haiku"}
	controlClaimBody, _ := json.Marshal(controlClaimPayload)
	controlClaimReq := httptest.NewRequest("POST", "/tasks/"+prControlTaskID+"/claim", bytes.NewReader(controlClaimBody))
	controlClaimReq.Header.Set("Authorization", authHeader)
	controlClaimReq.Header.Set("Content-Type", "application/json")
	controlClaimW := httptest.NewRecorder()
	server.mux.ServeHTTP(controlClaimW, controlClaimReq)

	if controlClaimW.Code != http.StatusOK {
		t.Fatalf("failed to claim PR control task: got status %d", controlClaimW.Code)
	}

	// Submit with PR link
	controlSubmitPayload := map[string]interface{}{
		"agent_id": "agent-pr-control",
		"result":   "Implemented with PR",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/999"}},
	}
	controlSubmitBody, _ := json.Marshal(controlSubmitPayload)
	controlSubmitReq := httptest.NewRequest("POST", "/tasks/"+prControlTaskID+"/submit", bytes.NewReader(controlSubmitBody))
	controlSubmitReq.Header.Set("Authorization", authHeader)
	controlSubmitReq.Header.Set("Content-Type", "application/json")
	controlSubmitW := httptest.NewRecorder()
	server.mux.ServeHTTP(controlSubmitW, controlSubmitReq)

	if controlSubmitW.Code != http.StatusOK {
		t.Fatalf("failed to submit PR control task: got status %d", controlSubmitW.Code)
	}

	// Get review task for PR control and approve it
	listReq2 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)

	if listW2.Code != http.StatusOK {
		t.Fatalf("failed to get task list after PR control submit: got status %d", listW2.Code)
	}

	var allTasks2 []store.Task
	if err := json.NewDecoder(listW2.Body).Decode(&allTasks2); err != nil {
		t.Fatalf("failed to decode task list after PR control submit: %v", err)
	}

	var controlReviewTaskID string
	for _, task := range allTasks2 {
		if task.Kind == "review" && task.TargetTaskID != nil && *task.TargetTaskID == prControlTaskID {
			controlReviewTaskID = task.ID
			break
		}
	}

	if controlReviewTaskID == "" {
		t.Fatalf("review task not found for PR control task")
	}

	// Claim and approve the PR control review task
	controlReviewClaimPayload := map[string]string{"agent_id": "reviewer-opus-control", "model": "opus"}
	controlReviewClaimBody, _ := json.Marshal(controlReviewClaimPayload)
	controlReviewClaimReq := httptest.NewRequest("POST", "/tasks/"+controlReviewTaskID+"/claim", bytes.NewReader(controlReviewClaimBody))
	controlReviewClaimReq.Header.Set("Authorization", authHeader)
	controlReviewClaimReq.Header.Set("Content-Type", "application/json")
	controlReviewClaimW := httptest.NewRecorder()
	server.mux.ServeHTTP(controlReviewClaimW, controlReviewClaimReq)

	if controlReviewClaimW.Code != http.StatusOK {
		t.Fatalf("failed to claim PR control review task: got status %d", controlReviewClaimW.Code)
	}

	// Submit approval for PR control
	controlReviewSubmitPayload := map[string]interface{}{
		"agent_id": "reviewer-opus-control",
		"result":   "Looks good",
		"verdict":  "approve",
	}
	controlReviewSubmitBody, _ := json.Marshal(controlReviewSubmitPayload)
	controlReviewSubmitReq := httptest.NewRequest("POST", "/tasks/"+controlReviewTaskID+"/submit", bytes.NewReader(controlReviewSubmitBody))
	controlReviewSubmitReq.Header.Set("Authorization", authHeader)
	controlReviewSubmitReq.Header.Set("Content-Type", "application/json")
	controlReviewSubmitW := httptest.NewRecorder()
	server.mux.ServeHTTP(controlReviewSubmitW, controlReviewSubmitReq)

	if controlReviewSubmitW.Code != http.StatusOK {
		t.Fatalf("failed to submit PR control review approval: got status %d", controlReviewSubmitW.Code)
	}

	// GET the PR control task and verify it's in approved state (not done, because it has PR and agent_merge=false)
	controlGetReq := httptest.NewRequest("GET", "/tasks/"+prControlTaskID, nil)
	controlGetReq.Header.Set("Authorization", authHeader)
	controlGetW := httptest.NewRecorder()
	server.mux.ServeHTTP(controlGetW, controlGetReq)

	if controlGetW.Code != http.StatusOK {
		t.Fatalf("failed to get PR control task: got status %d", controlGetW.Code)
	}

	var controlFinalTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(controlGetW.Body).Decode(&controlFinalTask); err != nil {
		t.Fatalf("failed to decode PR control final task: %v", err)
	}

	if controlFinalTask.State != "approved" {
		t.Errorf("expected PR control task state 'approved' (waiting for human merge), got %q", controlFinalTask.State)
	}

	// Verify PR link exists for control
	controlHasPRLink := false
	for _, link := range controlFinalTask.Links {
		if link.Kind == "pr" && link.Value == "https://github.com/example/test-repo/pull/999" {
			controlHasPRLink = true
			break
		}
	}
	if !controlHasPRLink {
		t.Error("expected PR link for PR control task")
	}

	// Verify no merge task was created for PR control (because agent_merge=false)
	mergeTaskExistsForControl := false
	listReq3 := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq3.Header.Set("Authorization", authHeader)
	listW3 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW3, listReq3)

	if listW3.Code != http.StatusOK {
		t.Fatalf("failed to get final task list: got status %d", listW3.Code)
	}

	var allTasks3 []store.Task
	if err := json.NewDecoder(listW3.Body).Decode(&allTasks3); err != nil {
		t.Fatalf("failed to decode final task list: %v", err)
	}

	for _, task := range allTasks3 {
		if task.Kind == "merge" && task.TargetTaskID != nil && *task.TargetTaskID == prControlTaskID {
			mergeTaskExistsForControl = true
			break
		}
	}
	if mergeTaskExistsForControl {
		t.Error("expected no merge task for PR control (agent_merge=false)")
	}
}

// TestLatencyLoggingAuthNotLogged verifies Authorization token and query values are never logged.
func TestLatencyLoggingAuthNotLogged(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 0, logger)

	// Create a project first
	ctx := context.Background()
	_, err = s.CreateProject(ctx, "test", "repo")
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	// Test with a query parameter that has a sensitive value
	req := httptest.NewRequest("GET", "/projects?model=secret-model-value", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	if len(capture.records) != 1 {
		t.Fatalf("expected exactly one log record, got %d", len(capture.records))
	}

	record := capture.records[0]
	var fullLog strings.Builder
	record.Attrs(func(a slog.Attr) bool {
		fullLog.WriteString(a.String())
		fullLog.WriteString(" ")
		return true
	})
	logStr := fullLog.String()

	// The param name "model" should be logged but not the value
	if !strings.Contains(logStr, "model") {
		t.Errorf("expected 'model' param name in log")
	}
	if strings.Contains(logStr, "secret-model-value") {
		t.Errorf("expected query param value NOT in log, got: %s", logStr)
	}

	// The Authorization header and token should never be logged
	if strings.Contains(logStr, "test-token") {
		t.Errorf("expected Authorization token NOT in log, got: %s", logStr)
	}
	if strings.Contains(logStr, "Bearer") {
		t.Errorf("expected Authorization header NOT in log, got: %s", logStr)
	}
}

// TestLatencyLoggingResponseSize verifies response size is logged.
func TestLatencyLoggingResponseSize(t *testing.T) {
	capture := &logCapture{}
	logger := slog.New(capture)

	s, err := store.Open("file::memory:?cache=shared", defaultTestAllowedModels())
	if err != nil {
		t.Fatalf("failed to open test store: %v", err)
	}
	server := New(s, "test-token", 5*time.Minute, 5, nil, nil, 999999, false, 0, logger)

	req := httptest.NewRequest("GET", "/projects", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	if len(capture.records) != 1 {
		t.Fatalf("expected exactly one log record, got %d", len(capture.records))
	}

	record := capture.records[0]
	bytesStr := getAttrValue(record, "bytes")
	if bytesStr == "" {
		t.Errorf("expected 'bytes' in log")
	}
	bytesVal, err := strconv.Atoi(bytesStr)
	if err != nil {
		t.Errorf("expected bytes to be an integer, got: %q", bytesStr)
	}
	expectedBytes := w.Body.Len()
	if bytesVal != expectedBytes {
		t.Errorf("expected bytes %d, got %d", expectedBytes, bytesVal)
	}
}

// --- R10 dispute tests (docs/features/research-track.md section 5) ---

// apiClaimTask claims a task via the HTTP API and fails the test on a non-200.
func apiClaimTask(t *testing.T, server *Server, authHeader, taskID, agent, model string) {
	t.Helper()
	payload := map[string]string{"agent_id": agent, "model": model}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/tasks/"+taskID+"/claim", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("failed to claim task %s: got status %d; body: %s", taskID, w.Code, w.Body.String())
	}
}

// apiSubmit posts a submit payload and returns the raw HTTP status and body, without
// asserting on the outcome, so callers can check both success and rejection paths.
func apiSubmit(t *testing.T, server *Server, authHeader, taskID string, payload map[string]interface{}) (int, []byte) {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

// apiErrorCode decodes an error response body and returns its code field.
func apiErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var resp map[string]interface{}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("failed to decode error response: %v; body: %s", err, body)
	}
	errObj, ok := resp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("error response missing 'error' field; body: %s", body)
	}
	code, _ := errObj["code"].(string)
	return code
}

// setupResearchTaskAtReworkPoint creates a research-track task with two reviewers
// (opus, sonnet), submits round 1, has opus raise a blocking P2/changed-text finding
// "f1" and sonnet approve with no findings (so the round is rejected and the parent
// returns to "ready"), then claims the parent again so it is in_progress and ready
// for a rework submission carrying disputes. Returns the parent task id.
func setupResearchTaskAtReworkPoint(t *testing.T, server *Server, authHeader string) string {
	t.Helper()

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskPayload := []store.TaskInput{
		{
			Title:        "Verify claims",
			Spec:         "Verify the claims in the doc",
			DocumentID:   docID,
			Model:        "haiku",
			ReviewModels: []string{"opus", "sonnet"},
			Track:        "research",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)

	var createdTasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&createdTasks); err != nil {
		t.Fatalf("failed to decode created tasks: %v", err)
	}
	parentID := createdTasks[0].ID

	promoteReq := httptest.NewRequest("POST", "/tasks/"+parentID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)
	if promoteW.Code != http.StatusOK {
		t.Fatalf("failed to promote parent: got status %d; body: %s", promoteW.Code, promoteW.Body.String())
	}

	apiClaimTask(t, server, authHeader, parentID, "agent-1", "haiku")

	code, respBody := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Implemented",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
	})
	if code != http.StatusOK {
		t.Fatalf("failed to submit parent round 1: got status %d; body: %s", code, respBody)
	}

	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)
	var allTasks []store.Task
	if err := json.NewDecoder(listW.Body).Decode(&allTasks); err != nil {
		t.Fatalf("failed to decode task list: %v", err)
	}

	var opusTaskID, sonnetTaskID string
	for _, task := range allTasks {
		if task.Kind != "review" || task.TargetTaskID == nil || *task.TargetTaskID != parentID {
			continue
		}
		switch task.Model {
		case "opus":
			opusTaskID = task.ID
		case "sonnet":
			sonnetTaskID = task.ID
		}
	}
	if opusTaskID == "" || sonnetTaskID == "" {
		t.Fatalf("expected both opus and sonnet review tasks to be spawned")
	}

	apiClaimTask(t, server, authHeader, opusTaskID, "opus-reviewer", "opus")
	code, respBody = apiSubmit(t, server, authHeader, opusTaskID, map[string]interface{}{
		"agent_id": "opus-reviewer",
		"result":   "review notes",
		"verdict":  "reject",
		"findings": []map[string]interface{}{
			{
				"id": "f1", "severity": "P2", "file": "src/main.go", "line": 10,
				"summary": "Overstates the source", "in_changed_text": true, "status": "new",
			},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("failed to submit opus review: got status %d; body: %s", code, respBody)
	}

	apiClaimTask(t, server, authHeader, sonnetTaskID, "sonnet-reviewer", "sonnet")
	code, respBody = apiSubmit(t, server, authHeader, sonnetTaskID, map[string]interface{}{
		"agent_id": "sonnet-reviewer",
		"result":   "review notes",
		"verdict":  "approve",
		"findings": []map[string]interface{}{},
	})
	if code != http.StatusOK {
		t.Fatalf("failed to submit sonnet review: got status %d; body: %s", code, respBody)
	}

	// Opus's P2/changed-text finding blocks the round, so the parent returned to
	// "ready". Claim it again so it's in_progress for the rework submission.
	apiClaimTask(t, server, authHeader, parentID, "agent-1", "haiku")

	return parentID
}

// TestSubmitWithValidDisputePersistsAndDoesNotAlterFinding verifies that a
// well-formed dispute of a real, unambiguous round-1 finding is accepted, is
// recorded on the submit event, and never touches the original review event's
// stored finding (docs/features/research-track.md section 5: "It does not vote on
// the round" / no unilateral overturning).
func TestSubmitWithValidDisputePersistsAndDoesNotAlterFinding(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	parentID := setupResearchTaskAtReworkPoint(t, server, authHeader)

	code, respBody := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked, disputing f1",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "The source actually supports the claim as written; see page 4."},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected status 200, got %d; body: %s", code, respBody)
	}

	eventsReq := httptest.NewRequest("GET", "/tasks/"+parentID+"/events", nil)
	eventsReq.Header.Set("Authorization", authHeader)
	eventsW := httptest.NewRecorder()
	server.mux.ServeHTTP(eventsW, eventsReq)
	var events []store.Event
	if err := json.NewDecoder(eventsW.Body).Decode(&events); err != nil {
		t.Fatalf("failed to decode events: %v", err)
	}

	var disputeEvent, opusReviewEvent *store.Event
	for i := range events {
		e := &events[i]
		if e.Kind == "submit" && e.Disputes != nil {
			disputeEvent = e
		}
		if e.Kind == "review" && e.Findings != nil {
			var findings []store.Finding
			if err := json.Unmarshal(*e.Findings, &findings); err == nil {
				for _, f := range findings {
					if f.ID == "f1" {
						opusReviewEvent = e
					}
				}
			}
		}
	}
	if disputeEvent == nil {
		t.Fatalf("expected a submit event with disputes recorded")
	}
	var storedDisputes []store.Dispute
	if err := json.Unmarshal(*disputeEvent.Disputes, &storedDisputes); err != nil {
		t.Fatalf("failed to unmarshal stored disputes: %v", err)
	}
	if len(storedDisputes) != 1 || storedDisputes[0].FindingID != "f1" {
		t.Fatalf("expected one stored dispute for f1, got %+v", storedDisputes)
	}
	if storedDisputes[0].Evidence == "" {
		t.Errorf("expected stored dispute to carry the evidence text")
	}

	if opusReviewEvent == nil {
		t.Fatalf("expected the original opus review event with finding f1 to still exist")
	}
	var origFindings []store.Finding
	if err := json.Unmarshal(*opusReviewEvent.Findings, &origFindings); err != nil {
		t.Fatalf("failed to unmarshal original findings: %v", err)
	}
	if origFindings[0].ID != "f1" || origFindings[0].Status != "new" || origFindings[0].Severity != "P2" {
		t.Errorf("dispute must not alter the original finding, got %+v", origFindings[0])
	}

	// The dispute must reach the raising reviewer's (opus's) next-round review task,
	// and NOT the other reviewer's (sonnet's), since sonnet never raised f1.
	tasksReq := httptest.NewRequest("GET", "/tasks/"+parentID, nil)
	tasksReq.Header.Set("Authorization", authHeader)
	tasksW := httptest.NewRecorder()
	server.mux.ServeHTTP(tasksW, tasksReq)
	var parentTask store.TaskWithDepsAndLinks
	if err := json.NewDecoder(tasksW.Body).Decode(&parentTask); err != nil {
		t.Fatalf("failed to decode parent task: %v", err)
	}

	listReq2 := httptest.NewRequest("GET", "/projects/"+parentTask.ProjectID+"/tasks", nil)
	listReq2.Header.Set("Authorization", authHeader)
	listW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(listW2, listReq2)
	var allTasks []store.Task
	if err := json.NewDecoder(listW2.Body).Decode(&allTasks); err != nil {
		t.Fatalf("failed to decode task list: %v", err)
	}

	var opusRound2, sonnetRound2 *store.Task
	for i := range allTasks {
		task := allTasks[i]
		if task.Kind != "review" || task.TargetTaskID == nil || *task.TargetTaskID != parentID || task.ReviewRound != 2 {
			continue
		}
		switch task.Model {
		case "opus":
			opusRound2 = &allTasks[i]
		case "sonnet":
			sonnetRound2 = &allTasks[i]
		}
	}
	if opusRound2 == nil || sonnetRound2 == nil {
		t.Fatalf("expected round-2 review tasks for both reviewers")
	}
	if !strings.Contains(opusRound2.Spec, "Prior Review Round") || !strings.Contains(opusRound2.Spec, "f1") {
		t.Errorf("expected opus's round-2 spec (the reviewer who raised f1) to include the dispute, got: %s", opusRound2.Spec)
	}
	if strings.Contains(sonnetRound2.Spec, "Prior Review Round") {
		t.Errorf("expected sonnet's round-2 spec (who never raised f1) to have no dispute context, got: %s", sonnetRound2.Spec)
	}
}

// TestSubmitDisputeUnknownFindingID verifies that disputing a finding_id never
// raised in the round being reworked returns 400 UNKNOWN_FINDING_ID.
func TestSubmitDisputeUnknownFindingID(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	parentID := setupResearchTaskAtReworkPoint(t, server, authHeader)

	code, body := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "does-not-exist", "evidence": "some evidence"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", code, body)
	}
	if got := apiErrorCode(t, body); got != "UNKNOWN_FINDING_ID" {
		t.Errorf("expected error code UNKNOWN_FINDING_ID, got %q", got)
	}
}

// TestSubmitDisputeAmbiguousFindingID verifies that when both reviewers raise a
// finding with the same id in the same round, disputing that id returns 400
// AMBIGUOUS_FINDING_ID rather than silently picking one reviewer's finding.
func TestSubmitDisputeAmbiguousFindingID(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)
	taskPayload := []store.TaskInput{
		{
			Title: "Verify claims", Spec: "Verify the claims in the doc", DocumentID: docID,
			Model: "haiku", ReviewModels: []string{"opus", "sonnet"}, Track: "research",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	parentID := createdTasks[0].ID

	promoteReq := httptest.NewRequest("POST", "/tasks/"+parentID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	server.mux.ServeHTTP(httptest.NewRecorder(), promoteReq)

	apiClaimTask(t, server, authHeader, parentID, "agent-1", "haiku")
	code, body := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1", "result": "Implemented",
		"links": []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
	})
	if code != http.StatusOK {
		t.Fatalf("failed round-1 submit: %d; body: %s", code, body)
	}

	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)
	var allTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&allTasks)
	var opusTaskID, sonnetTaskID string
	for _, task := range allTasks {
		if task.Kind != "review" || task.TargetTaskID == nil || *task.TargetTaskID != parentID {
			continue
		}
		switch task.Model {
		case "opus":
			opusTaskID = task.ID
		case "sonnet":
			sonnetTaskID = task.ID
		}
	}

	// Both reviewers independently assign the same finding_id "f1" to a blocking
	// (P2, in_changed_text) finding, so the round is rejected and the parent
	// returns to "ready" for rework.
	sameIDFinding := []map[string]interface{}{
		{"id": "f1", "severity": "P2", "file": "src/main.go", "line": 1, "summary": "overstates the source", "in_changed_text": true, "status": "new"},
	}
	apiClaimTask(t, server, authHeader, opusTaskID, "opus-reviewer", "opus")
	code, body = apiSubmit(t, server, authHeader, opusTaskID, map[string]interface{}{
		"agent_id": "opus-reviewer", "result": "notes", "verdict": "reject", "findings": sameIDFinding,
	})
	if code != http.StatusOK {
		t.Fatalf("failed opus review submit: %d; body: %s", code, body)
	}
	apiClaimTask(t, server, authHeader, sonnetTaskID, "sonnet-reviewer", "sonnet")
	code, body = apiSubmit(t, server, authHeader, sonnetTaskID, map[string]interface{}{
		"agent_id": "sonnet-reviewer", "result": "notes", "verdict": "reject", "findings": sameIDFinding,
	})
	if code != http.StatusOK {
		t.Fatalf("failed sonnet review submit: %d; body: %s", code, body)
	}

	// The round was rejected, so the parent returned to "ready"; claim it again for
	// the rework submission under test.
	apiClaimTask(t, server, authHeader, parentID, "agent-1", "haiku")

	code, body = apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "some evidence"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", code, body)
	}
	if got := apiErrorCode(t, body); got != "AMBIGUOUS_FINDING_ID" {
		t.Errorf("expected error code AMBIGUOUS_FINDING_ID, got %q", got)
	}
}

// TestSubmitDisputeEmptyEvidence verifies that a dispute with empty (or
// whitespace-only) evidence is rejected with 400 INVALID_DISPUTES.
func TestSubmitDisputeEmptyEvidence(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	parentID := setupResearchTaskAtReworkPoint(t, server, authHeader)

	code, body := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "   "},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", code, body)
	}
	if got := apiErrorCode(t, body); got != "INVALID_DISPUTES" {
		t.Errorf("expected error code INVALID_DISPUTES, got %q", got)
	}
}

// TestSubmitDisputeNotAllowedOffResearchTrack verifies that disputes are rejected on
// a non-research-track implement submission and on any review-kind submission,
// regardless of track, so ordinary build/design workflows are never affected by the
// disputes feature.
func TestSubmitDisputeNotAllowedOffResearchTrack(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	t.Run("build-track implement task", func(t *testing.T) {
		projectID, docID := setupProjectAndDocument(t, server, authHeader)
		taskPayload := []store.TaskInput{
			{Title: "Build feature", Spec: "Do it", DocumentID: docID, Model: "haiku", ReviewModels: []string{"opus"}},
		}
		taskBody, _ := json.Marshal(taskPayload)
		createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
		createReq.Header.Set("Authorization", authHeader)
		createReq.Header.Set("Content-Type", "application/json")
		createW := httptest.NewRecorder()
		server.mux.ServeHTTP(createW, createReq)
		var createdTasks []store.Task
		json.NewDecoder(createW.Body).Decode(&createdTasks)
		taskID := createdTasks[0].ID

		promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
		promoteReq.Header.Set("Authorization", authHeader)
		server.mux.ServeHTTP(httptest.NewRecorder(), promoteReq)

		apiClaimTask(t, server, authHeader, taskID, "agent-1", "haiku")
		code, body := apiSubmit(t, server, authHeader, taskID, map[string]interface{}{
			"agent_id": "agent-1",
			"result":   "Implemented",
			"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
			"disputes": []map[string]interface{}{
				{"finding_id": "f1", "evidence": "some evidence"},
			},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("expected status 400, got %d; body: %s", code, body)
		}
		if got := apiErrorCode(t, body); got != "DISPUTES_NOT_ALLOWED" {
			t.Errorf("expected error code DISPUTES_NOT_ALLOWED, got %q", got)
		}
	})

	t.Run("review-kind task", func(t *testing.T) {
		reviewTaskID, _ := setupClaimedReviewTask(t, server, authHeader)
		code, body := apiSubmit(t, server, authHeader, reviewTaskID, map[string]interface{}{
			"agent_id": "opus-reviewer",
			"result":   "notes",
			"verdict":  "approve",
			"disputes": []map[string]interface{}{
				{"finding_id": "f1", "evidence": "some evidence"},
			},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("expected status 400, got %d; body: %s", code, body)
		}
		if got := apiErrorCode(t, body); got != "DISPUTES_NOT_ALLOWED" {
			t.Errorf("expected error code DISPUTES_NOT_ALLOWED, got %q", got)
		}
	})
}

// TestSubmitDisputeNoPriorRound verifies that a research task's first implement
// submission (no prior review round to dispute a finding from) rejects a disputes
// payload with 400 NO_PRIOR_ROUND.
func TestSubmitDisputeNoPriorRound(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)
	taskPayload := []store.TaskInput{
		{Title: "Verify claims", Spec: "Verify", DocumentID: docID, Model: "haiku", ReviewModels: []string{"opus"}, Track: "research"},
	}
	taskBody, _ := json.Marshal(taskPayload)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var createdTasks []store.Task
	json.NewDecoder(createW.Body).Decode(&createdTasks)
	taskID := createdTasks[0].ID

	promoteReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	server.mux.ServeHTTP(httptest.NewRecorder(), promoteReq)

	apiClaimTask(t, server, authHeader, taskID, "agent-1", "haiku")
	code, body := apiSubmit(t, server, authHeader, taskID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Implemented",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "some evidence"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", code, body)
	}
	if got := apiErrorCode(t, body); got != "NO_PRIOR_ROUND" {
		t.Errorf("expected error code NO_PRIOR_ROUND, got %q", got)
	}
}

// TestSubmitDisputeDuplicateAcrossRounds verifies that a finding_id already
// disputed on an earlier rework round cannot be disputed a second time, even when
// the same reviewer reuses that id in a later round's findings (e.g. reporting it
// still_open).
func TestSubmitDisputeDuplicateAcrossRounds(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	parentID := setupResearchTaskAtReworkPoint(t, server, authHeader)

	// Round-2 rework: dispute f1.
	code, body := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked, disputing f1",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "first dispute"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("expected status 200 for first dispute, got %d; body: %s", code, body)
	}

	// Find round-2's review tasks; opus (who raised f1) maintains it, reusing the
	// same finding_id "f1" with status still_open.
	listReq := httptest.NewRequest("GET", "/projects/"+mustProjectID(t, server, authHeader, parentID)+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)
	var allTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&allTasks)
	var opusRound2, sonnetRound2 string
	for _, task := range allTasks {
		if task.Kind != "review" || task.TargetTaskID == nil || *task.TargetTaskID != parentID || task.ReviewRound != 2 {
			continue
		}
		switch task.Model {
		case "opus":
			opusRound2 = task.ID
		case "sonnet":
			sonnetRound2 = task.ID
		}
	}
	if opusRound2 == "" || sonnetRound2 == "" {
		t.Fatalf("expected round-2 review tasks for both reviewers")
	}

	apiClaimTask(t, server, authHeader, opusRound2, "opus-reviewer", "opus")
	code, body = apiSubmit(t, server, authHeader, opusRound2, map[string]interface{}{
		"agent_id": "opus-reviewer", "result": "still not resolved", "verdict": "reject",
		"findings": []map[string]interface{}{
			{"id": "f1", "severity": "P2", "file": "src/main.go", "line": 10, "summary": "overstates the source", "in_changed_text": false, "status": "still_open", "prior_id": "f1"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("failed opus round-2 review submit: %d; body: %s", code, body)
	}
	apiClaimTask(t, server, authHeader, sonnetRound2, "sonnet-reviewer", "sonnet")
	code, body = apiSubmit(t, server, authHeader, sonnetRound2, map[string]interface{}{
		"agent_id": "sonnet-reviewer", "result": "notes", "verdict": "approve", "findings": []map[string]interface{}{},
	})
	if code != http.StatusOK {
		t.Fatalf("failed sonnet round-2 review submit: %d; body: %s", code, body)
	}

	// Round 2 rejected (still_open always blocks), so the parent is back in
	// "ready". Claim it and try to dispute "f1" again.
	apiClaimTask(t, server, authHeader, parentID, "agent-1", "haiku")
	code, body = apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Reworked again",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "second dispute attempt"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d; body: %s", code, body)
	}
	if got := apiErrorCode(t, body); got != "DUPLICATE_DISPUTE" {
		t.Errorf("expected error code DUPLICATE_DISPUTE, got %q", got)
	}
}

// mustProjectID fetches a task's project id via the API.
func mustProjectID(t *testing.T, server *Server, authHeader, taskID string) string {
	t.Helper()
	req := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	var task store.TaskWithDepsAndLinks
	if err := json.NewDecoder(w.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode task: %v", err)
	}
	return task.ProjectID
}

// TestSubmitDisputeNonOwnerAgentReturns409 verifies that submitting a rework with
// disputes as an agent other than the task's assignee returns 409 CONFLICT, exactly
// like any other submit — ownership is not weakened for a disputes payload.
func TestSubmitDisputeNonOwnerAgentReturns409(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	parentID := setupResearchTaskAtReworkPoint(t, server, authHeader)

	code, body := apiSubmit(t, server, authHeader, parentID, map[string]interface{}{
		"agent_id": "someone-else",
		"result":   "Reworked",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
		"disputes": []map[string]interface{}{
			{"finding_id": "f1", "evidence": "some evidence"},
		},
	})
	if code != http.StatusConflict {
		t.Fatalf("expected status 409, got %d; body: %s", code, body)
	}
}

// --- Research reviewer scorecard tests (docs/features/research-track.md section 8) ---

// TestGetResearchReviewerScorecards verifies the reviewer scorecard endpoint for research tasks.
func TestGetResearchReviewerScorecards(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create research task
	taskPayload := []store.TaskInput{
		{
			Title:        "Verify claims",
			Spec:         "Verify the claims",
			DocumentID:   docID,
			Model:        "opus",
			ReviewModels: []string{"sonnet"},
			Track:        "research",
		},
	}
	taskBody, _ := json.Marshal(taskPayload)
	taskReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	taskReq.Header.Set("Authorization", authHeader)
	taskReq.Header.Set("Content-Type", "application/json")
	taskW := httptest.NewRecorder()
	server.mux.ServeHTTP(taskW, taskReq)
	var tasks []store.Task
	json.NewDecoder(taskW.Body).Decode(&tasks)
	parentTaskID := tasks[0].ID

	// Promote and claim
	promoteReq := httptest.NewRequest("POST", "/tasks/"+parentTaskID+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	promoteW := httptest.NewRecorder()
	server.mux.ServeHTTP(promoteW, promoteReq)

	apiClaimTask(t, server, authHeader, parentTaskID, "agent-1", "opus")

	// Submit implement task
	submitPayload := map[string]interface{}{
		"agent_id": "agent-1",
		"result":   "Implemented",
		"links":    []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}},
	}
	code, respBody := apiSubmit(t, server, authHeader, parentTaskID, submitPayload)
	if code != http.StatusOK {
		t.Fatalf("failed to submit: got status %d; body: %s", code, respBody)
	}

	// Get review tasks
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)
	var allTasks []store.Task
	json.NewDecoder(listW.Body).Decode(&allTasks)

	var reviewTaskID string
	for _, task := range allTasks {
		if task.Kind != "review" || task.TargetTaskID == nil || *task.TargetTaskID != parentTaskID {
			continue
		}
		reviewTaskID = task.ID
		break
	}
	if reviewTaskID == "" {
		t.Fatalf("expected review task to be spawned")
	}

	// Claim review task and submit with findings
	apiClaimTask(t, server, authHeader, reviewTaskID, "sonnet-reviewer", "sonnet")
	code, respBody = apiSubmit(t, server, authHeader, reviewTaskID, map[string]interface{}{
		"agent_id": "sonnet-reviewer",
		"result":   "review notes",
		"verdict":  "reject",
		"findings": []map[string]interface{}{
			{
				"id": "f1", "severity": "P1", "file": "a.md", "line": 1,
				"summary": "Bad claim", "in_changed_text": true, "status": "new",
			},
			{
				"id": "f2", "severity": "P2", "file": "b.md", "line": 2,
				"summary": "Missing info", "in_changed_text": true, "status": "new",
			},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("failed to submit review: got status %d; body: %s", code, respBody)
	}

	// Get reviewer scorecards
	scorecardsReq := httptest.NewRequest("GET", "/projects/"+projectID+"/research/reviewers", nil)
	scorecardsReq.Header.Set("Authorization", authHeader)
	scorecardsW := httptest.NewRecorder()
	server.mux.ServeHTTP(scorecardsW, scorecardsReq)

	if scorecardsW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", scorecardsW.Code)
	}

	var scorecards store.ReviewerScorecards
	if err := json.NewDecoder(scorecardsW.Body).Decode(&scorecards); err != nil {
		t.Fatalf("failed to decode scorecards: %v", err)
	}

	// Verify scorecard structure
	if len(scorecards.Scorecards) == 0 {
		t.Fatalf("expected at least 1 scorecard, got 0")
	}

	sc := scorecards.Scorecards[0]
	if sc.Model != "sonnet" {
		t.Errorf("expected model 'sonnet', got %q", sc.Model)
	}

	// Verify the reviewer reviewed at least one task
	if sc.SampleSize != 1 {
		t.Errorf("expected sample size 1, got %d", sc.SampleSize)
	}

	// Verify FindingsRaised map is present and initialized
	if sc.FindingsRaised == nil {
		t.Errorf("expected FindingsRaised map to be initialized, got nil")
	}
	if _, ok := sc.FindingsRaised["p1"]; !ok {
		t.Errorf("expected FindingsRaised map to have p1 key")
	}
}

// TestGetResearchReviewerScorecards_NoResearchTasks verifies empty response for projects with no research tasks.
func TestGetResearchReviewerScorecards_NoResearchTasks(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create project
	projPayload := map[string]interface{}{"name": "test-project", "repo": "https://github.com/example/test-repo"}
	projBody, _ := json.Marshal(projPayload)
	projReq := httptest.NewRequest("POST", "/projects", bytes.NewReader(projBody))
	projReq.Header.Set("Authorization", authHeader)
	projReq.Header.Set("Content-Type", "application/json")
	projW := httptest.NewRecorder()
	server.mux.ServeHTTP(projW, projReq)
	var proj store.Project
	json.NewDecoder(projW.Body).Decode(&proj)

	// Get scorecards for empty project
	scorecardsReq := httptest.NewRequest("GET", "/projects/"+proj.ID+"/research/reviewers", nil)
	scorecardsReq.Header.Set("Authorization", authHeader)
	scorecardsW := httptest.NewRecorder()
	server.mux.ServeHTTP(scorecardsW, scorecardsReq)

	if scorecardsW.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", scorecardsW.Code)
	}

	var scorecards store.ReviewerScorecards
	json.NewDecoder(scorecardsW.Body).Decode(&scorecards)

	if len(scorecards.Scorecards) != 0 {
		t.Fatalf("expected 0 scorecards, got %d", len(scorecards.Scorecards))
	}
}

// TestGetResearchReviewerScorecardsRequiresAuth verifies the reviewer scorecards
// endpoint is read-only auth-protected: no Authorization header must be rejected with
// 401, exactly like every other protected route (docs/features/research-track.md
// section 8, "This goes through a read-only API endpoint").
func TestGetResearchReviewerScorecardsRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	scorecardsReq := httptest.NewRequest("GET", "/projects/some-id/research/reviewers", nil)
	// No Authorization header.
	scorecardsW := httptest.NewRecorder()
	server.mux.ServeHTTP(scorecardsW, scorecardsReq)

	if scorecardsW.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", scorecardsW.Code)
	}
}

// TestLandingReservationEndpoints: POST /tasks/{id}/landing reserves an approved task for the
// current review round only, a reject is then refused with LANDING_IN_PROGRESS, and DELETE
// gives it back.
func TestLandingReservationEndpoints(t *testing.T) {
	server := setupTestServer(t, "test-token")
	taskID := setupTaskInReview(t, server, "Bearer test-token")
	if _, err := server.store.Conn().ExecContext(context.Background(), "UPDATE task SET state = 'approved', review_round = 1 WHERE id = ?", taskID); err != nil {
		t.Fatalf("failed to set task to approved: %v", err)
	}
	if _, err := server.store.Conn().ExecContext(context.Background(), "INSERT INTO task_link (id, task_id, kind, value, review_round) VALUES ('landing-link', ?, 'commit', 'abc', 1)", taskID); err != nil {
		t.Fatalf("failed to record the round's commit: %v", err)
	}
	call := func(method, path string, payload interface{}) *httptest.ResponseRecorder {
		var encoded []byte
		if payload != nil {
			encoded, _ = json.Marshal(payload)
		}
		request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer test-token")
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.mux.ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := call("POST", "/tasks/"+taskID+"/landing", map[string]any{"review_round": 0, "commit": "abc", "attempt": "attempt-1"}); recorder.Code != http.StatusBadRequest {
		t.Errorf("round 0: expected 400, got %d", recorder.Code)
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing", map[string]any{"review_round": 2, "commit": "abc", "attempt": "attempt-1"}); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "STALE_REVIEW_ROUND") {
		t.Fatalf("stale round: expected 409 STALE_REVIEW_ROUND, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing", map[string]any{"review_round": 1, "commit": "not-reviewed", "attempt": "attempt-1"}); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "UNREVIEWED_COMMIT") {
		t.Fatalf("unreviewed commit: expected 409 UNREVIEWED_COMMIT, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing", map[string]any{"review_round": 1, "commit": "abc", "attempt": "attempt-1"}); recorder.Code != http.StatusNoContent {
		t.Fatalf("reserve: expected 204, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("GET", "/tasks/"+taskID, nil); !strings.Contains(recorder.Body.String(), `"landing_round":1`) {
		t.Errorf("GET should expose the reservation, got %s", recorder.Body.String())
	}

	reject := map[string]string{"to": "ready", "note": "rework"}
	if recorder := call("POST", "/tasks/"+taskID+"/transition", reject); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "LANDING_IN_PROGRESS") {
		t.Fatalf("reject while landing: expected 409 LANDING_IN_PROGRESS, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("DELETE", "/tasks/"+taskID+"/landing", nil); recorder.Code != http.StatusBadRequest {
		t.Errorf("cancel without an attempt: expected 400, got %d", recorder.Code)
	}
	if recorder := call("DELETE", "/tasks/"+taskID+"/landing?attempt=someone-else", nil); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "LANDING_ATTEMPT_MISMATCH") {
		t.Fatalf("cancel by another attempt: expected 409 LANDING_ATTEMPT_MISMATCH, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("DELETE", "/tasks/"+taskID+"/landing?attempt=attempt-1", nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("cancel: expected 204, got %d", recorder.Code)
	}
	if recorder := call("POST", "/tasks/"+taskID+"/transition", reject); recorder.Code != http.StatusOK {
		t.Errorf("reject after cancel: expected 200, got %d %s", recorder.Code, recorder.Body.String())
	}
}

// TestCompleteLandingEndpoint: an approved task whose round submitted a commit cannot be marked
// done by a plain transition; only the approve attempt holding its landing reservation can.
func TestCompleteLandingEndpoint(t *testing.T) {
	server := setupTestServer(t, "test-token")
	taskID := setupTaskInReview(t, server, "Bearer test-token")
	if _, err := server.store.Conn().ExecContext(context.Background(), "UPDATE task SET state = 'approved', review_round = 1 WHERE id = ?", taskID); err != nil {
		t.Fatalf("failed to set task to approved: %v", err)
	}
	if _, err := server.store.Conn().ExecContext(context.Background(), "INSERT INTO task_link (id, task_id, kind, value, review_round) VALUES ('complete-link', ?, 'commit', 'abc', 1)", taskID); err != nil {
		t.Fatalf("failed to record the round's commit: %v", err)
	}
	call := func(method, path string, payload interface{}) *httptest.ResponseRecorder {
		var encoded []byte
		if payload != nil {
			encoded, _ = json.Marshal(payload)
		}
		request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer test-token")
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		server.mux.ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := call("POST", "/tasks/"+taskID+"/transition", map[string]string{"to": "done"}); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "LANDING_REQUIRED") {
		t.Fatalf("plain done: expected 409 LANDING_REQUIRED, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing/complete", map[string]string{"attempt": "attempt-1"}); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "NOT_RESERVED") {
		t.Fatalf("complete without a reservation: expected 409 NOT_RESERVED, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing", map[string]any{"review_round": 1, "commit": "abc", "attempt": "attempt-1"}); recorder.Code != http.StatusNoContent {
		t.Fatalf("reserve: expected 204, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing/complete", map[string]string{"attempt": "someone-else"}); recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "LANDING_ATTEMPT_MISMATCH") {
		t.Fatalf("complete by another attempt: expected 409 LANDING_ATTEMPT_MISMATCH, got %d %s", recorder.Code, recorder.Body.String())
	}
	if recorder := call("POST", "/tasks/"+taskID+"/landing/complete", map[string]string{"attempt": "attempt-1", "note": "landed"}); recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), `"state":"done"`) {
		t.Fatalf("complete by the owner: expected 200 done, got %d %s", recorder.Code, recorder.Body.String())
	}
}

// createClaimedResearchTask creates, promotes and claims a research task with the given spec.
func createClaimedResearchTask(t *testing.T, server *Server, authHeader, spec string) string {
	t.Helper()
	projectID, docID := setupProjectAndDocument(t, server, authHeader)
	taskBody, _ := json.Marshal([]store.TaskInput{
		{Title: "Verify claims", Spec: spec, DocumentID: docID, Model: "haiku", ReviewModels: []string{"opus", "sonnet"}, Track: "research"},
	})
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var created []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&created); err != nil || len(created) != 1 {
		t.Fatalf("failed to create task: %v; body: %s", err, createW.Body.String())
	}
	id := created[0].ID
	promoteReq := httptest.NewRequest("POST", "/tasks/"+id+"/promote", nil)
	promoteReq.Header.Set("Authorization", authHeader)
	server.mux.ServeHTTP(httptest.NewRecorder(), promoteReq)
	apiClaimTask(t, server, authHeader, id, "agent-1", "haiku")
	return id
}

func apiGetTask(t *testing.T, server *Server, authHeader, id string) store.TaskWithDepsAndLinks {
	t.Helper()
	req := httptest.NewRequest("GET", "/tasks/"+id, nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET task: status %d; body: %s", w.Code, w.Body.String())
	}
	var task store.TaskWithDepsAndLinks
	if err := json.NewDecoder(w.Body).Decode(&task); err != nil {
		t.Fatalf("failed to decode task: %v", err)
	}
	return task
}

func apiTestManifest(parentID string) map[string]interface{} {
	return map[string]interface{}{
		"version":        1,
		"parent_task_id": parentID,
		"children": []map[string]interface{}{{
			"key": "c1", "title": "Verify c", "spec": "Check c against primary sources",
			"track": "research", "model": "haiku", "review_models": []string{"opus", "sonnet"},
			"agent_merge": false, "escalate": true, "claim_ids": []string{"c"},
			"source_start_points": []string{"https://example.com/a"}, "file_scope": []string{"docs/c.md"},
			"acceptance_criteria": []string{"claim verified"},
			"dependencies":        []map[string]string{{"kind": "parent", "ref": parentID}},
		}},
		"pending_candidates": []map[string]string{{"claim_id": "c", "disposition": "assigned"}},
	}
}

func TestSubmitWithContinuationManifest(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	prLinks := []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}}

	t.Run("accepted manifest is exposed per round with its digest", func(t *testing.T) {
		id := createClaimedResearchTask(t, server, authHeader, "Verify.\n\n## Continuation manifest\n")
		code, body := apiSubmit(t, server, authHeader, id, map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "links": prLinks, "manifest": apiTestManifest(id),
		})
		if code != http.StatusOK {
			t.Fatalf("expected 200, got %d; body: %s", code, body)
		}

		task := apiGetTask(t, server, authHeader, id)
		if len(task.SubmissionManifests) != 1 {
			t.Fatalf("expected 1 submission manifest, got %d", len(task.SubmissionManifests))
		}
		m := task.SubmissionManifests[0]
		sum := sha256.Sum256(m.ManifestJSON)
		if m.ReviewRound != task.ReviewRound || m.ParentTaskID != id || m.ManifestDigest != hex.EncodeToString(sum[:]) {
			t.Errorf("manifest not bound to its round and digest: %+v (task round %d)", m, task.ReviewRound)
		}
	})

	t.Run("manifest with HTML-sensitive characters is served byte-for-byte", func(t *testing.T) {
		id := createClaimedResearchTask(t, server, authHeader, "Verify.\n\n## Continuation manifest\n")
		manifest := apiTestManifest(id)
		child := manifest["children"].([]map[string]interface{})[0]
		child["title"] = "Verify A & B <= 3 > 1"
		child["spec"] = "Check the parent's claim about a<b && c>d"
		code, body := apiSubmit(t, server, authHeader, id, map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "links": prLinks, "manifest": manifest,
		})
		if code != http.StatusOK {
			t.Fatalf("expected 200, got %d; body: %s", code, body)
		}

		task := apiGetTask(t, server, authHeader, id)
		if len(task.SubmissionManifests) != 1 {
			t.Fatalf("expected 1 submission manifest, got %d", len(task.SubmissionManifests))
		}
		m := task.SubmissionManifests[0]
		if !strings.Contains(string(m.ManifestJSON), "A & B <= 3 > 1") {
			t.Errorf("manifest bytes were HTML-escaped: %s", m.ManifestJSON)
		}
		sum := sha256.Sum256(m.ManifestJSON)
		if m.ManifestDigest != hex.EncodeToString(sum[:]) {
			t.Errorf("served manifest bytes hash to %x, want digest %s", sum, m.ManifestDigest)
		}
	})

	t.Run("rejections return 400 and leave the task unchanged", func(t *testing.T) {
		id := createClaimedResearchTask(t, server, authHeader, "Verify the claims.")
		code, body := apiSubmit(t, server, authHeader, id, map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "links": prLinks, "manifest": apiTestManifest(id),
		})
		if code != http.StatusBadRequest || apiErrorCode(t, body) != "PARENT_NOT_OPTED_IN" {
			t.Fatalf("expected 400 PARENT_NOT_OPTED_IN, got %d: %s", code, body)
		}
		optedIn := createClaimedResearchTask(t, server, authHeader, "Verify.\n\n## Continuation manifest\n")
		code, body = apiSubmit(t, server, authHeader, optedIn, map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "links": prLinks, "manifest": apiTestManifest("someone-else"),
		})
		if code != http.StatusBadRequest || apiErrorCode(t, body) != "MISMATCHED_PARENT_TASK" {
			t.Fatalf("expected 400 MISMATCHED_PARENT_TASK, got %d: %s", code, body)
		}
		for _, taskID := range []string{id, optedIn} {
			task := apiGetTask(t, server, authHeader, taskID)
			if task.State != "in_progress" || task.ReviewRound != 0 || len(task.Links) != 0 || len(task.SubmissionManifests) != 0 {
				t.Errorf("task %s changed by rejected submissions: %+v", taskID, task)
			}
		}
	})

	t.Run("submissions without a manifest are unchanged", func(t *testing.T) {
		for name, extra := range map[string]map[string]interface{}{"absent": {}, "null": {"manifest": nil}} {
			id := createClaimedResearchTask(t, server, authHeader, "Verify the claims.")
			payload := map[string]interface{}{"agent_id": "agent-1", "result": "Implemented", "links": prLinks}
			for k, v := range extra {
				payload[k] = v
			}
			if code, body := apiSubmit(t, server, authHeader, id, payload); code != http.StatusOK {
				t.Fatalf("%s: expected 200, got %d; body: %s", name, code, body)
			}
			req := httptest.NewRequest("GET", "/tasks/"+id, nil)
			req.Header.Set("Authorization", authHeader)
			w := httptest.NewRecorder()
			server.mux.ServeHTTP(w, req)
			var raw map[string]json.RawMessage
			if err := json.NewDecoder(w.Body).Decode(&raw); err != nil {
				t.Fatal(err)
			}
			if string(raw["submission_manifests"]) != "[]" {
				t.Errorf("%s: expected submission_manifests [], got %s", name, raw["submission_manifests"])
			}
		}
	})
}

func TestGetTaskExposesPlannedContinuation(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	prLinks := []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/1"}}

	id := createClaimedResearchTask(t, server, authHeader, "Verify.\n\n## Continuation manifest\n")
	if code, body := apiSubmit(t, server, authHeader, id, map[string]interface{}{
		"agent_id": "agent-1", "result": "Implemented", "links": prLinks, "manifest": apiTestManifest(id),
	}); code != http.StatusOK {
		t.Fatalf("expected 200, got %d; body: %s", code, body)
	}

	task := apiGetTask(t, server, authHeader, id)
	if task.Continuation == nil || len(task.Continuation.ProposedChildren) != 1 {
		t.Fatalf("expected one proposed child on GET /tasks/{id}, got %+v", task.Continuation)
	}
	p := task.Continuation.ProposedChildren[0]
	if p.Key != "c1" || p.Status != "pending" || p.InitialState != "ready" || p.CreatedTaskID != "" {
		t.Errorf("proposed child = %+v, want c1 pending ready with no created task", p)
	}
	if len(task.Continuation.CreatedChildren) != 0 {
		t.Errorf("nothing may be created before the merge, got %+v", task.Continuation.CreatedChildren)
	}
	if task.Continuation.ManifestDigest != task.SubmissionManifests[0].ManifestDigest {
		t.Errorf("continuation digest %q != stored manifest digest %q", task.Continuation.ManifestDigest, task.SubmissionManifests[0].ManifestDigest)
	}
	if len(task.FindingFollowUps) != 0 {
		t.Errorf("no finding follow-ups exist, got %+v", task.FindingFollowUps)
	}

	plain := createClaimedResearchTask(t, server, authHeader, "Verify the claims.")
	req := httptest.NewRequest("GET", "/tasks/"+plain, nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(w.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"continuation", "finding_follow_ups"} {
		if _, ok := raw[key]; ok {
			t.Errorf("a task without continuations must omit %q, got %s", key, raw[key])
		}
	}
}

// contEnv drives the reviewed-continuation lifecycle through the HTTP API. Every step asserts its
// status code, so a broken intermediate step fails where it happens instead of weakening a later
// check.
type contEnv struct {
	t      *testing.T
	server *Server
	auth   string
}

func newContEnv(t *testing.T) *contEnv {
	t.Helper()
	return &contEnv{t: t, server: setupTestServer(t, "test-token"), auth: "Bearer test-token"}
}

func (e *contEnv) call(method, path string, payload interface{}) (int, []byte) {
	e.t.Helper()
	var encoded []byte
	if payload != nil {
		encoded, _ = json.Marshal(payload)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	req.Header.Set("Authorization", e.auth)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.server.mux.ServeHTTP(w, req)
	return w.Code, w.Body.Bytes()
}

func (e *contEnv) mustCall(method, path string, payload interface{}, want int) []byte {
	e.t.Helper()
	code, body := e.call(method, path, payload)
	if code != want {
		e.t.Fatalf("%s %s: expected %d, got %d; body: %s", method, path, want, code, body)
	}
	return body
}

func (e *contEnv) get(id string) store.TaskWithDepsAndLinks {
	e.t.Helper()
	return apiGetTask(e.t, e.server, e.auth, id)
}

func (e *contEnv) list(projectID, query string) []store.Task {
	e.t.Helper()
	var tasks []store.Task
	if err := json.Unmarshal(e.mustCall("GET", "/projects/"+projectID+"/tasks"+query, nil, http.StatusOK), &tasks); err != nil {
		e.t.Fatalf("failed to decode task list: %v", err)
	}
	return tasks
}

// newParent creates a claimed research parent whose spec opts in to continuations.
func (e *contEnv) newParent() (parentID, projectID string) {
	e.t.Helper()
	parentID = createClaimedResearchTask(e.t, e.server, e.auth, "Research the sources.\n\n## Continuation manifest\n")
	return parentID, e.get(parentID).ProjectID
}

func (e *contEnv) submit(id, agent string, manifest map[string]interface{}) {
	e.t.Helper()
	payload := map[string]interface{}{
		"agent_id": agent, "result": "Implemented",
		"links": []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/439"}},
	}
	if manifest != nil {
		payload["manifest"] = manifest
	}
	e.mustCall("POST", "/tasks/"+id+"/submit", payload, http.StatusOK)
}

// openReviews returns the unclaimed review tasks of parentID's current round, keyed by model.
func (e *contEnv) openReviews(projectID, parentID string) map[string]string {
	e.t.Helper()
	out := map[string]string{}
	for _, task := range e.list(projectID, "") {
		if task.Kind == "review" && task.State == "ready" && task.TargetTaskID != nil && *task.TargetTaskID == parentID {
			out[task.Model] = task.ID
		}
	}
	if len(out) != 2 {
		e.t.Fatalf("expected opus and sonnet review tasks for %s, got %v", parentID, out)
	}
	return out
}

func (e *contEnv) review(reviewID, model, verdict string, findings []map[string]interface{}) {
	e.t.Helper()
	if findings == nil {
		findings = []map[string]interface{}{}
	}
	e.mustCall("POST", "/tasks/"+reviewID+"/claim", map[string]string{"agent_id": "reviewer-" + model, "model": model}, http.StatusOK)
	e.mustCall("POST", "/tasks/"+reviewID+"/submit", map[string]interface{}{
		"agent_id": "reviewer-" + model, "result": "review notes", "verdict": verdict, "findings": findings,
	}, http.StatusOK)
}

// approveRound has both reviewers approve parentID's open round; opusFindings ride on the opus review.
func (e *contEnv) approveRound(projectID, parentID string, opusFindings []map[string]interface{}) {
	e.t.Helper()
	reviews := e.openReviews(projectID, parentID)
	e.review(reviews["opus"], "opus", "approve", opusFindings)
	if state := e.get(parentID).State; state != "review" {
		e.t.Fatalf("one approval must not move the parent out of review, got %q", state)
	}
	e.review(reviews["sonnet"], "sonnet", "approve", nil)
	if state := e.get(parentID).State; state != "approved" {
		e.t.Fatalf("two approvals must move the parent to approved, got %q", state)
	}
}

// rejectRound has opus reject parentID's open round with a blocking finding and sonnet approve,
// which bounces the parent back to ready.
func (e *contEnv) rejectRound(projectID, parentID string) {
	e.t.Helper()
	reviews := e.openReviews(projectID, parentID)
	e.review(reviews["opus"], "opus", "reject", []map[string]interface{}{{
		"id": "f1", "severity": "P2", "file": "docs/plan.md", "line": 3,
		"summary": "Proposed split does not cover the claims", "in_changed_text": true, "status": "new",
	}})
	e.review(reviews["sonnet"], "sonnet", "approve", nil)
	if state := e.get(parentID).State; state != "ready" {
		e.t.Fatalf("a rejected round must bounce the parent to ready, got %q", state)
	}
}

func (e *contEnv) merge(id string) (int, []byte) {
	e.t.Helper()
	return e.call("POST", "/tasks/"+id+"/transition", map[string]string{"to": "done"})
}

func (e *contEnv) mustMerge(id string) {
	e.t.Helper()
	if code, body := e.merge(id); code != http.StatusOK {
		e.t.Fatalf("merge of %s: expected 200, got %d; body: %s", id, code, body)
	}
}

func (e *contEnv) claimCode(id, agent, model string) int {
	e.t.Helper()
	code, _ := e.call("POST", "/tasks/"+id+"/claim", map[string]string{"agent_id": agent, "model": model})
	return code
}

// titleCounts counts the implement tasks of the project by title.
func (e *contEnv) titleCounts(projectID string) map[string]int {
	e.t.Helper()
	counts := map[string]int{}
	for _, task := range e.list(projectID, "") {
		if task.Kind == "implement" {
			counts[task.Title]++
		}
	}
	return counts
}

func (e *contEnv) claimableIDs(projectID string) map[string]bool {
	e.t.Helper()
	ids := map[string]bool{}
	for _, task := range e.list(projectID, "?claimable=true&model=haiku") {
		ids[task.ID] = true
	}
	return ids
}

func (e *contEnv) execSQL(query string, args ...interface{}) {
	e.t.Helper()
	if _, err := e.server.store.Conn().ExecContext(context.Background(), query, args...); err != nil {
		e.t.Fatalf("sql %q: %v", query, err)
	}
}

func contChild(key, track, file string, deps ...map[string]string) map[string]interface{} {
	return map[string]interface{}{
		"key": key, "title": "Analyze " + key, "spec": "Source-only analysis for " + key,
		"track": track, "model": "haiku", "review_models": []string{"opus", "sonnet"},
		"agent_merge": false, "escalate": true, "claim_ids": []string{"claim-" + key},
		"source_start_points": []string{"https://example.com/" + key}, "file_scope": []string{file},
		"acceptance_criteria": []string{key + " verified"}, "dependencies": deps,
	}
}

func contParentDep(parentID string) map[string]string {
	return map[string]string{"kind": "parent", "ref": parentID}
}

func contManifest(parentID string, children ...map[string]interface{}) map[string]interface{} {
	candidates := make([]map[string]string, 0, len(children))
	for _, c := range children {
		candidates = append(candidates, map[string]string{"claim_id": c["claim_ids"].([]string)[0], "disposition": "assigned"})
	}
	return map[string]interface{}{"version": 1, "parent_task_id": parentID, "children": children, "pending_candidates": candidates}
}

func contTwoSourceManifest(parentID string) map[string]interface{} {
	return contManifest(parentID,
		contChild("source-a", "research", "docs/a.md", contParentDep(parentID)),
		contChild("source-b", "research", "docs/b.md", contParentDep(parentID)))
}

func contCreatedKeys(task store.TaskWithDepsAndLinks) []string {
	keys := []string{}
	if task.Continuation != nil {
		for _, c := range task.Continuation.CreatedChildren {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

func contCreatedByKey(t *testing.T, task store.TaskWithDepsAndLinks, key string) store.CreatedChild {
	t.Helper()
	if task.Continuation != nil {
		for _, c := range task.Continuation.CreatedChildren {
			if c.Key == key {
				return c
			}
		}
	}
	t.Fatalf("no created child with key %q on %s: %+v", key, task.ID, task.Continuation)
	return store.CreatedChild{}
}

// TestResearchContinuationEndToEnd walks an opt-in research parent through the reviewed
// continuation workflow: submit with a manifest, two independent approvals, the human merge that
// creates the children, and the paths that must not create children.
func TestResearchContinuationEndToEnd(t *testing.T) {
	t.Run("submit, two approvals, merge: ready children are claimable with no manual promotion", testContinuationHappyPath)
	t.Run("invalid splits are refused at submit and a corrected manifest then merges", testContinuationInvalidSplits)
	t.Run("changed manifest: only the approved round's manifest creates children", testContinuationChangedManifest)
	t.Run("unmerged work: no merge path other than the verified done creates children", testContinuationUnmerged)
	t.Run("retry: repeated and rolled-back merges never duplicate children", testContinuationRetryIdempotency)
	t.Run("dependencies gate claimability and build children start in backlog", testContinuationDependencyGating)
	t.Run("finding follow-ups still work and stay separate from manifest children", testContinuationFindingFollowUps)
	t.Run("held legacy tasks stay held and are listed as action items", testContinuationHeldLegacyTasks)
}

func testContinuationHappyPath(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()
	e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))

	parent := e.get(parentID)
	if parent.State != "review" {
		t.Fatalf("parent after submit: expected review, got %q", parent.State)
	}
	if len(parent.SubmissionManifests) != 1 || parent.Continuation == nil || len(parent.Continuation.ProposedChildren) != 2 {
		t.Fatalf("expected one stored manifest proposing two children, got %+v", parent)
	}
	digest := parent.SubmissionManifests[0].ManifestDigest
	for _, p := range parent.Continuation.ProposedChildren {
		if p.Status != "pending" || p.InitialState != "ready" || p.CreatedTaskID != "" {
			t.Errorf("proposed child %+v must be pending, start ready and have no task yet", p)
		}
	}

	e.approveRound(projectID, parentID, nil)
	approved := e.get(parentID)
	if got := contCreatedKeys(approved); len(got) != 0 {
		t.Fatalf("children must not exist before the merge, got %v", got)
	}
	if counts := e.titleCounts(projectID); counts["Analyze source-a"] != 0 || counts["Analyze source-b"] != 0 {
		t.Fatalf("no child task may exist before the merge, got %v", counts)
	}
	if approved.Continuation.ManifestDigest != digest {
		t.Errorf("approved manifest digest %q != submitted digest %q", approved.Continuation.ManifestDigest, digest)
	}

	e.mustMerge(parentID)
	done := e.get(parentID)
	if done.State != "done" {
		t.Fatalf("parent after merge: expected done, got %q", done.State)
	}
	if got := contCreatedKeys(done); !reflect.DeepEqual(got, []string{"source-a", "source-b"}) {
		t.Fatalf("created children = %v, want [source-a source-b] in manifest order", got)
	}
	claimable := e.claimableIDs(projectID)
	for _, key := range []string{"source-a", "source-b"} {
		child := contCreatedByKey(t, done, key)
		if child.State != "ready" || child.Track != "research" || !child.Claimable || child.DependencyStatus != "satisfied" || child.ManifestDigest != digest || child.ParentTaskID != parentID {
			t.Errorf("created child %s = %+v, want ready research, claimable, satisfied, digest %s", key, child, digest)
		}
		if !claimable[child.ID] {
			t.Errorf("child %s must be in the claimable list without any promotion", key)
		}
		if e.claimCode(child.ID, "child-worker-"+key, "haiku") != http.StatusOK {
			t.Errorf("child %s must be claimable", key)
		}
		claimed := e.get(child.ID)
		if claimed.State != "in_progress" || claimed.Continuation == nil || claimed.Continuation.ParentInfo == nil ||
			claimed.Continuation.ParentInfo.ID != parentID || claimed.Continuation.ParentInfo.ChildKey != key || claimed.Continuation.ParentInfo.ManifestDigest != digest {
			t.Errorf("claimed child %s lost its provenance: %+v", key, claimed.Continuation)
		}
	}
	for _, p := range done.Continuation.ProposedChildren {
		if p.Status != "created" || p.CreatedTaskID == "" {
			t.Errorf("proposed child %+v must report the task the merge created", p)
		}
	}
}

func testContinuationInvalidSplits(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()

	invalid := map[string]struct {
		manifest map[string]interface{}
		code     string
	}{
		"overlapping file scopes": {contManifest(parentID,
			contChild("a", "research", "docs/shared.md", contParentDep(parentID)),
			contChild("b", "research", "docs/shared.md", contParentDep(parentID))), "OVERLAPPING_FILES"},
		"more than three children": {contManifest(parentID,
			contChild("a", "research", "docs/a.md"), contChild("b", "research", "docs/b.md"),
			contChild("c", "research", "docs/c.md"), contChild("d", "research", "docs/d.md")), "TOO_MANY_CHILDREN"},
		"unknown child dependency": {contManifest(parentID,
			contChild("a", "research", "docs/a.md"),
			contChild("b", "research", "docs/b.md", map[string]string{"kind": "child", "ref": "nope"})), "UNKNOWN_CHILD_DEPENDENCY"},
		"a single reviewer": {contManifest(parentID, func() map[string]interface{} {
			c := contChild("a", "research", "docs/a.md")
			c["review_models"] = []string{"opus"}
			return c
		}()), "INVALID_REVIEW_MODELS"},
	}
	for name, tc := range invalid {
		body := e.mustCall("POST", "/tasks/"+parentID+"/submit", map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "manifest": tc.manifest,
			"links": []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/439"}},
		}, http.StatusBadRequest)
		if got := apiErrorCode(t, body); got != tc.code {
			t.Errorf("%s: expected %s, got %s; body: %s", name, tc.code, got, body)
		}
		task := e.get(parentID)
		if task.State != "in_progress" || task.ReviewRound != 0 || len(task.SubmissionManifests) != 0 || len(task.Links) != 0 {
			t.Fatalf("%s: a refused submission must leave the task untouched, got state %s round %d manifests %d links %d", name, task.State, task.ReviewRound, len(task.SubmissionManifests), len(task.Links))
		}
		if len(e.list(projectID, "?kind=review")) != 0 {
			t.Fatalf("%s: a refused submission must not spawn reviews", name)
		}
	}

	// The worker corrects the split and resubmits; nothing else is needed to reach the children.
	e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
	e.approveRound(projectID, parentID, nil)
	e.mustMerge(parentID)
	if got := contCreatedKeys(e.get(parentID)); !reflect.DeepEqual(got, []string{"source-a", "source-b"}) {
		t.Fatalf("corrected manifest must create its children, got %v", got)
	}
}

func testContinuationChangedManifest(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()

	manifestA := contManifest(parentID,
		contChild("round1-a", "research", "docs/one-a.md", contParentDep(parentID)),
		contChild("round1-b", "research", "docs/one-b.md", contParentDep(parentID)))
	e.submit(parentID, "agent-1", manifestA)
	digestA := e.get(parentID).SubmissionManifests[0].ManifestDigest
	e.rejectRound(projectID, parentID)
	if got := contCreatedKeys(e.get(parentID)); len(got) != 0 {
		t.Fatalf("a rejected round must create no children, got %v", got)
	}
	if code, _ := e.merge(parentID); code != http.StatusConflict {
		t.Fatalf("merging a parent bounced to ready must be refused with 409, got %d", code)
	}

	manifestB := contManifest(parentID,
		contChild("round2-a", "research", "docs/two-a.md", contParentDep(parentID)),
		contChild("round2-b", "research", "docs/two-b.md", contParentDep(parentID)))
	e.mustCall("POST", "/tasks/"+parentID+"/claim", map[string]string{"agent_id": "agent-1", "model": "haiku"}, http.StatusOK)
	e.submit(parentID, "agent-1", manifestB)
	resubmitted := e.get(parentID)
	if len(resubmitted.SubmissionManifests) != 2 || resubmitted.SubmissionManifests[0].ReviewRound != 1 || resubmitted.SubmissionManifests[1].ReviewRound != 2 {
		t.Fatalf("expected manifests for rounds 1 and 2, got %+v", resubmitted.SubmissionManifests)
	}
	digestB := resubmitted.SubmissionManifests[1].ManifestDigest
	if digestA == digestB || resubmitted.SubmissionManifests[0].ManifestDigest != digestA {
		t.Fatalf("round manifests must keep distinct digests, got %s and %s", digestA, digestB)
	}
	if resubmitted.Continuation == nil || resubmitted.Continuation.ManifestDigest != digestB {
		t.Fatalf("the proposal under review must be round 2's manifest, got %+v", resubmitted.Continuation)
	}

	e.approveRound(projectID, parentID, nil)
	e.mustMerge(parentID)
	done := e.get(parentID)
	if got := contCreatedKeys(done); !reflect.DeepEqual(got, []string{"round2-a", "round2-b"}) {
		t.Fatalf("only the approved round's children may be created, got %v", got)
	}
	for _, c := range done.Continuation.CreatedChildren {
		if c.ManifestDigest != digestB {
			t.Errorf("child %s carries digest %s, want round 2's %s", c.Key, c.ManifestDigest, digestB)
		}
	}
	counts := e.titleCounts(projectID)
	if counts["Analyze round1-a"] != 0 || counts["Analyze round1-b"] != 0 || counts["Analyze round2-a"] != 1 || counts["Analyze round2-b"] != 1 {
		t.Fatalf("round 1 children must never exist and round 2 children exist once, got %v", counts)
	}
}

func testContinuationUnmerged(t *testing.T) {
	e := newContEnv(t)

	t.Run("not yet approved", func(t *testing.T) {
		e := newContEnv(t)
		parentID, projectID := e.newParent()
		e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
		if code, _ := e.merge(parentID); code != http.StatusConflict {
			t.Fatalf("merge while in review must be refused with 409, got %d", code)
		}
		reviews := e.openReviews(projectID, parentID)
		e.review(reviews["opus"], "opus", "approve", nil)
		if code, _ := e.merge(parentID); code != http.StatusConflict {
			t.Fatalf("merge with one approval must be refused with 409, got %d", code)
		}
		parent := e.get(parentID)
		if parent.State != "review" || len(contCreatedKeys(parent)) != 0 {
			t.Fatalf("parent must stay in review with no children, got %q %v", parent.State, contCreatedKeys(parent))
		}
		if counts := e.titleCounts(projectID); counts["Analyze source-a"] != 0 {
			t.Fatalf("no child task may exist, got %v", counts)
		}
	})

	t.Run("approved but the work has not landed", func(t *testing.T) {
		parentID, projectID := e.newParent()
		e.mustCall("POST", "/tasks/"+parentID+"/submit", map[string]interface{}{
			"agent_id": "agent-1", "result": "Implemented", "manifest": contTwoSourceManifest(parentID),
			"links": []map[string]string{{"kind": "pr", "value": "https://github.com/example/test-repo/pull/439"}, {"kind": "commit", "value": "abc123"}},
		}, http.StatusOK)
		e.approveRound(projectID, parentID, nil)

		code, body := e.merge(parentID)
		if code != http.StatusConflict || apiErrorCode(t, body) != "LANDING_REQUIRED" {
			t.Fatalf("done before the reviewed commit lands: expected 409 LANDING_REQUIRED, got %d: %s", code, body)
		}
		parent := e.get(parentID)
		if parent.State != "approved" || len(contCreatedKeys(parent)) != 0 || e.titleCounts(projectID)["Analyze source-a"] != 0 {
			t.Fatalf("the refused merge must leave the parent approved with no children, got %q %v", parent.State, contCreatedKeys(parent))
		}

		e.mustCall("POST", "/tasks/"+parentID+"/landing", map[string]interface{}{"review_round": 1, "commit": "abc123", "attempt": "attempt-1"}, http.StatusNoContent)
		if got := contCreatedKeys(e.get(parentID)); len(got) != 0 {
			t.Fatalf("reserving the landing must not create children, got %v", got)
		}
		e.mustCall("POST", "/tasks/"+parentID+"/landing/complete", map[string]string{"attempt": "attempt-1"}, http.StatusOK)
		if got := contCreatedKeys(e.get(parentID)); !reflect.DeepEqual(got, []string{"source-a", "source-b"}) {
			t.Fatalf("the landed merge must create the children, got %v", got)
		}
	})

	t.Run("approved parent that is bounced, blocked or failed", func(t *testing.T) {
		for _, to := range []string{"ready", "blocked", "failed"} {
			parentID, projectID := e.newParent()
			e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
			e.approveRound(projectID, parentID, nil)
			e.mustCall("POST", "/tasks/"+parentID+"/transition", map[string]string{"to": to}, http.StatusOK)
			parent := e.get(parentID)
			if parent.State != to || len(contCreatedKeys(parent)) != 0 || e.titleCounts(projectID)["Analyze source-a"] != 0 {
				t.Fatalf("approved -> %s must not create children, got state %q children %v", to, parent.State, contCreatedKeys(parent))
			}
			if code, _ := e.merge(parentID); code == http.StatusOK {
				t.Fatalf("a parent in %s must not be mergeable to done", to)
			}
			if len(contCreatedKeys(e.get(parentID))) != 0 {
				t.Fatalf("a refused merge from %s created children", to)
			}
		}
	})
}

func testContinuationRetryIdempotency(t *testing.T) {
	t.Run("a second done is refused and creates nothing", func(t *testing.T) {
		e := newContEnv(t)
		parentID, projectID := e.newParent()
		e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
		e.approveRound(projectID, parentID, nil)
		e.mustMerge(parentID)
		first := e.get(parentID)
		firstIDs := []string{contCreatedByKey(t, first, "source-a").ID, contCreatedByKey(t, first, "source-b").ID}
		before := len(e.list(projectID, ""))

		code, body := e.merge(parentID)
		if code != http.StatusConflict || apiErrorCode(t, body) != "CONFLICT" {
			t.Fatalf("repeated done: expected 409 CONFLICT, got %d: %s", code, body)
		}
		after := e.get(parentID)
		if after.State != "done" || !reflect.DeepEqual([]string{contCreatedByKey(t, after, "source-a").ID, contCreatedByKey(t, after, "source-b").ID}, firstIDs) || len(after.Continuation.CreatedChildren) != 2 {
			t.Fatalf("repeated done changed the created children: %+v", after.Continuation.CreatedChildren)
		}
		counts := e.titleCounts(projectID)
		if counts["Analyze source-a"] != 1 || counts["Analyze source-b"] != 1 || len(e.list(projectID, "")) != before {
			t.Fatalf("repeated done duplicated tasks: %v, %d tasks before, %d after", counts, before, len(e.list(projectID, "")))
		}
	})

	t.Run("a rolled-back merge leaves the parent approved and its retry creates the children once", func(t *testing.T) {
		e := newContEnv(t)
		parentID, projectID := e.newParent()
		e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
		e.approveRound(projectID, parentID, nil)

		// Alter the stored manifest after review so its digest no longer matches: the merge must
		// refuse to create children from a manifest the reviewers did not examine.
		var storedJSON string
		if err := e.server.store.Conn().QueryRowContext(context.Background(), "SELECT manifest_json FROM task_submission_manifest WHERE task_id = ?", parentID).Scan(&storedJSON); err != nil {
			t.Fatalf("failed to read stored manifest: %v", err)
		}
		other, _ := json.Marshal(contManifest(parentID, contChild("unreviewed", "research", "docs/unreviewed.md", contParentDep(parentID))))
		e.execSQL("UPDATE task_submission_manifest SET manifest_json = ? WHERE task_id = ?", string(other), parentID)

		if code, body := e.merge(parentID); code != http.StatusInternalServerError {
			t.Fatalf("merge of an altered manifest: expected 500, got %d: %s", code, body)
		}
		parent := e.get(parentID)
		if parent.State != "approved" || len(contCreatedKeys(parent)) != 0 {
			t.Fatalf("a failed merge must roll back to approved with no children, got %q %v", parent.State, contCreatedKeys(parent))
		}
		counts := e.titleCounts(projectID)
		if counts["Analyze unreviewed"] != 0 || counts["Analyze source-a"] != 0 || counts["Analyze source-b"] != 0 {
			t.Fatalf("a failed merge created tasks: %v", counts)
		}

		e.execSQL("UPDATE task_submission_manifest SET manifest_json = ? WHERE task_id = ?", storedJSON, parentID)
		e.mustMerge(parentID)
		done := e.get(parentID)
		if got := contCreatedKeys(done); !reflect.DeepEqual(got, []string{"source-a", "source-b"}) {
			t.Fatalf("the retried merge must create the reviewed children, got %v", got)
		}
		counts = e.titleCounts(projectID)
		if counts["Analyze source-a"] != 1 || counts["Analyze source-b"] != 1 || counts["Analyze unreviewed"] != 0 {
			t.Fatalf("the retried merge must create each child exactly once, got %v", counts)
		}
	})
}

func testContinuationDependencyGating(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()
	e.submit(parentID, "agent-1", contManifest(parentID,
		contChild("first", "research", "docs/first.md", contParentDep(parentID)),
		contChild("second", "research", "docs/second.md", contParentDep(parentID), map[string]string{"kind": "child", "ref": "first"}),
		contChild("impl", "build", "internal/impl.go", contParentDep(parentID))))
	e.approveRound(projectID, parentID, nil)
	e.mustMerge(parentID)

	done := e.get(parentID)
	first, second, impl := contCreatedByKey(t, done, "first"), contCreatedByKey(t, done, "second"), contCreatedByKey(t, done, "impl")
	if first.State != "ready" || !first.Claimable {
		t.Fatalf("first: expected ready and claimable, got %+v", first)
	}
	if second.State != "ready" || second.Claimable || second.DependencyStatus != "blocked" || !reflect.DeepEqual(second.BlockedBy, []string{first.ID}) {
		t.Fatalf("second: expected ready but blocked by first, got %+v", second)
	}
	if impl.State != "backlog" || impl.Claimable || impl.Track != "build" {
		t.Fatalf("impl: a generated build child must start in backlog and not be claimable, got %+v", impl)
	}

	claimable := e.claimableIDs(projectID)
	if !claimable[first.ID] || claimable[second.ID] || claimable[impl.ID] {
		t.Fatalf("claimable list must hold only first, got %v (first %s, second %s, impl %s)", claimable, first.ID, second.ID, impl.ID)
	}
	if code := e.claimCode(second.ID, "worker-2", "haiku"); code != http.StatusConflict {
		t.Fatalf("claiming second before first is done: expected 409, got %d", code)
	}
	if code := e.claimCode(impl.ID, "worker-3", "haiku"); code != http.StatusConflict {
		t.Fatalf("claiming a backlog build child: expected 409, got %d", code)
	}

	// Complete first through its own review and merge; second then becomes claimable.
	if code := e.claimCode(first.ID, "worker-1", "haiku"); code != http.StatusOK {
		t.Fatalf("claiming first: expected 200, got %d", code)
	}
	e.submit(first.ID, "worker-1", nil)
	e.approveRound(projectID, first.ID, nil)
	if got := e.get(second.ID); got.State != "ready" || got.Assignee != nil {
		t.Fatalf("second must still be unclaimed while first awaits its merge, got %+v", got)
	}
	if code := e.claimCode(second.ID, "worker-2", "haiku"); code != http.StatusConflict {
		t.Fatalf("claiming second while first is only approved: expected 409, got %d", code)
	}
	e.mustMerge(first.ID)

	after := contCreatedByKey(t, e.get(parentID), "second")
	if !after.Claimable || after.DependencyStatus != "satisfied" || len(after.BlockedBy) != 0 {
		t.Fatalf("second must be claimable once first is done, got %+v", after)
	}
	if !e.claimableIDs(projectID)[second.ID] {
		t.Fatalf("second must appear in the claimable list once first is done")
	}
	if code := e.claimCode(second.ID, "worker-2", "haiku"); code != http.StatusOK {
		t.Fatalf("claiming second after first is done: expected 200, got %d", code)
	}

	// The build child is queued only by an explicit promotion, and is then claimable.
	e.mustCall("POST", "/tasks/"+impl.ID+"/promote", nil, http.StatusOK)
	if code := e.claimCode(impl.ID, "worker-3", "haiku"); code != http.StatusOK {
		t.Fatalf("claiming the promoted build child: expected 200, got %d", code)
	}
}

func testContinuationFindingFollowUps(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()
	e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
	e.approveRound(projectID, parentID, []map[string]interface{}{{
		"id": "f-future", "severity": "P3", "file": "docs/a.md", "line": 10,
		"summary": "Consider a later survey of related work", "in_changed_text": true, "status": "new",
	}})

	approved := e.get(parentID)
	if len(approved.FindingFollowUps) != 1 {
		t.Fatalf("a non-blocking finding must create exactly one follow-up when the round passes, got %+v", approved.FindingFollowUps)
	}
	followUp := approved.FindingFollowUps[0]
	if followUp.State != "backlog" || followUp.Track != "research" || followUp.Held {
		t.Fatalf("follow-up = %+v, want an unheld research task in backlog", followUp)
	}
	if got := contCreatedKeys(approved); len(got) != 0 {
		t.Fatalf("the follow-up must not be a manifest child, and no child exists before the merge, got %v", got)
	}

	e.mustMerge(parentID)
	done := e.get(parentID)
	if got := contCreatedKeys(done); !reflect.DeepEqual(got, []string{"source-a", "source-b"}) {
		t.Fatalf("created children = %v, want exactly the two manifest children", got)
	}
	if len(done.FindingFollowUps) != 1 || done.FindingFollowUps[0].ID != followUp.ID || done.FindingFollowUps[0].State != "backlog" {
		t.Fatalf("the merge must leave the follow-up as it was, got %+v", done.FindingFollowUps)
	}
	for _, c := range done.Continuation.CreatedChildren {
		if c.ID == followUp.ID {
			t.Fatalf("follow-up %s must not appear among the created children", followUp.ID)
		}
	}
	counts := e.titleCounts(projectID)
	followUpTitles := 0
	for title, n := range counts {
		if strings.HasPrefix(title, "Research follow-up:") {
			followUpTitles += n
		}
	}
	if followUpTitles != 1 || counts["Analyze source-a"] != 1 || counts["Analyze source-b"] != 1 {
		t.Fatalf("expected one follow-up and one of each child, got %v", counts)
	}
	if got := e.get(followUp.ID); got.Continuation != nil && got.Continuation.ParentInfo != nil {
		t.Fatalf("a finding follow-up is not a continuation child, got parent info %+v", got.Continuation.ParentInfo)
	}
}

func testContinuationHeldLegacyTasks(t *testing.T) {
	e := newContEnv(t)
	parentID, projectID := e.newParent()

	// A legacy dependent: a build task that already depends on the parent, parked by an operator.
	var created []store.Task
	dependent := []store.TaskInput{{Title: "Legacy dependent", Spec: "Waits on the parent", DocumentID: e.get(parentID).DocumentID, Model: "haiku", Track: "build", DependsOn: []string{parentID}}}
	if err := json.Unmarshal(e.mustCall("POST", "/projects/"+projectID+"/tasks", dependent, http.StatusCreated), &created); err != nil || len(created) != 1 {
		t.Fatalf("failed to create the legacy dependent: %v", err)
	}
	dependentID := created[0].ID
	e.mustCall("POST", "/tasks/"+dependentID+"/promote", nil, http.StatusOK)
	e.mustCall("POST", "/tasks/"+dependentID+"/hold", nil, http.StatusOK)

	e.submit(parentID, "agent-1", contTwoSourceManifest(parentID))
	e.approveRound(projectID, parentID, []map[string]interface{}{{
		"id": "f-legacy", "severity": "P3", "file": "docs/a.md", "line": 4,
		"summary": "Legacy follow-up the operator parked", "in_changed_text": true, "status": "new",
	}})
	approved := e.get(parentID)
	if len(approved.FindingFollowUps) != 1 {
		t.Fatalf("expected the legacy-style follow-up, got %+v", approved.FindingFollowUps)
	}
	followUpID := approved.FindingFollowUps[0].ID
	e.mustCall("POST", "/tasks/"+followUpID+"/hold", nil, http.StatusOK)

	before := map[string]store.TaskWithDepsAndLinks{followUpID: e.get(followUpID), dependentID: e.get(dependentID)}
	for id, task := range before {
		if !task.Held {
			t.Fatalf("setup: task %s must be held", id)
		}
	}

	e.mustMerge(parentID)
	done := e.get(parentID)
	childIDs := map[string]bool{}
	for _, c := range done.Continuation.CreatedChildren {
		childIDs[c.ID] = true
	}
	if len(childIDs) != 2 {
		t.Fatalf("expected two created children, got %+v", done.Continuation.CreatedChildren)
	}

	claimable := e.claimableIDs(projectID)
	for id, was := range before {
		now := e.get(id)
		if !now.Held || now.State != was.State || now.Assignee != nil || claimable[id] {
			t.Errorf("held task %s changed or became claimable: before %s/%v, now %s held=%v assignee=%v", id, was.State, was.Held, now.State, now.Held, now.Assignee)
		}
		if !reflect.DeepEqual(now.DependsOn, was.DependsOn) {
			t.Errorf("task %s was retargeted: depends_on %v -> %v", id, was.DependsOn, now.DependsOn)
		}
		for _, dep := range now.DependsOn {
			if childIDs[dep] {
				t.Errorf("task %s was repointed at continuation child %s", id, dep)
			}
		}
		if code := e.claimCode(id, "worker-x", "haiku"); code != http.StatusConflict {
			t.Errorf("claiming held task %s: expected 409, got %d", id, code)
		}
	}
	if !reflect.DeepEqual(e.get(dependentID).DependsOn, []string{parentID}) {
		t.Errorf("the legacy dependent must still depend on the parent only, got %v", e.get(dependentID).DependsOn)
	}

	actions := map[string]string{}
	for _, item := range done.Continuation.ActionItems {
		actions[item.TaskID] = item.Type
		if item.State != before[item.TaskID].State {
			t.Errorf("action item %+v reports a state other than the task's %s", item, before[item.TaskID].State)
		}
	}
	if actions[followUpID] != "legacy_held_follow_up" || actions[dependentID] != "held_dependent" || len(actions) != 2 {
		t.Fatalf("action items must list the held follow-up and the held dependent for manual handling, got %+v", done.Continuation.ActionItems)
	}
}

// TestGetResearchPolicyRequiresAuth verifies GET /research/policy requires authentication.
func TestGetResearchPolicyRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	req := httptest.NewRequest("GET", "/research/policy", nil)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
}

// TestGetResearchPolicyReturnsConfiguredPools verifies GET /research/policy returns configured pools.
func TestGetResearchPolicyReturnsConfiguredPools(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Configure a research pool
	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	req := httptest.NewRequest("GET", "/research/policy", nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if mode, ok := resp["mode"].(string); !ok || mode == "" {
		t.Errorf("expected mode in response, got %v", resp["mode"])
	}

	pools, ok := resp["pools"].([]interface{})
	if !ok {
		t.Errorf("expected pools array in response")
	} else if len(pools) == 0 {
		t.Errorf("expected at least one pool in response")
	}
}

// TestGetResearchStatusRequiresAuth verifies GET /research/status requires authentication.
func TestGetResearchStatusRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	req := httptest.NewRequest("GET", "/research/status", nil)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
}

// TestGetResearchStatusReturnsPoolStatus verifies GET /research/status returns pool status.
func TestGetResearchStatusReturnsPoolStatus(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-2",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	req := httptest.NewRequest("GET", "/research/status", nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if mode, ok := resp["mode"].(string); !ok || mode == "" {
		t.Errorf("expected mode in response, got %v", resp["mode"])
	}

	pools, ok := resp["pools"].([]interface{})
	if !ok {
		t.Errorf("expected pools array in response")
	} else if len(pools) == 0 {
		t.Errorf("expected at least one pool in response")
	}
}

// TestRenewResearchPermitRequiresAuth verifies POST /research/permits/{id}/renew requires authentication.
func TestRenewResearchPermitRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	payload := map[string]string{
		"task_id":    "test-task",
		"model":      "haiku",
		"agent_id":   "test-agent",
		"attempt_id": "test-attempt",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/test-permit/renew", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
}

// TestRenewResearchPermitWithMissingFields verifies validation of required fields.
func TestRenewResearchPermitWithMissingFields(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	tests := []struct {
		name        string
		payload     map[string]string
		expectedErr string
	}{
		{
			name:        "missing task_id",
			payload:     map[string]string{"model": "haiku", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt"},
			expectedErr: "MISSING_TASK_ID",
		},
		{
			name:        "missing model",
			payload:     map[string]string{"task_id": "task", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt"},
			expectedErr: "MISSING_MODEL",
		},
		{
			name:        "missing agent_id",
			payload:     map[string]string{"task_id": "task", "model": "haiku", "request_id": "request", "attempt_id": "attempt"},
			expectedErr: "MISSING_AGENT_ID",
		},
		{
			name:        "missing request_id",
			payload:     map[string]string{"task_id": "task", "model": "haiku", "agent_id": "agent", "attempt_id": "attempt"},
			expectedErr: "MISSING_REQUEST_ID",
		},
		{
			name:        "missing attempt_id",
			payload:     map[string]string{"task_id": "task", "model": "haiku", "agent_id": "agent", "request_id": "request"},
			expectedErr: "MISSING_ATTEMPT_ID",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(tt.payload)
			req := httptest.NewRequest("POST", "/research/permits/test-permit/renew", bytes.NewReader(body))
			req.Header.Set("Authorization", authHeader)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			server.mux.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("expected status 400, got %d", w.Code)
			}

			var errResp map[string]interface{}
			json.NewDecoder(w.Body).Decode(&errResp)
			errObj, ok := errResp["error"].(map[string]interface{})
			if !ok {
				t.Fatalf("expected error object in response")
			}
			code, ok := errObj["code"].(string)
			if !ok || code != tt.expectedErr {
				t.Errorf("expected error code %s, got %s", tt.expectedErr, code)
			}
		})
	}
}

// TestRenewResearchPermitNotFound verifies 404 for non-existent permit.
func TestRenewResearchPermitNotFound(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	payload := map[string]string{
		"task_id":    "test-task",
		"model":      "haiku",
		"agent_id":   "test-agent",
		"request_id": "test-request",
		"attempt_id": "test-attempt",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/nonexistent-permit/renew", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", w.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected error object in response")
	}
	code, ok := errObj["code"].(string)
	if !ok || code != "PERMIT_NOT_FOUND" {
		t.Errorf("expected error code PERMIT_NOT_FOUND, got %s", code)
	}
}

// TestFinalizeResearchPermitRequiresAuth verifies POST /research/permits/{id}/finalize requires authentication.
func TestFinalizeResearchPermitRequiresAuth(t *testing.T) {
	server := setupTestServer(t, "test-token")

	payload := map[string]interface{}{
		"task_id":    "test-task",
		"model":      "haiku",
		"agent_id":   "test-agent",
		"attempt_id": "test-attempt",
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/test-permit/finalize", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected status 401, got %d", w.Code)
	}
}

// TestFinalizeResearchPermitWithMissingFields verifies validation of required fields.
func TestFinalizeResearchPermitWithMissingFields(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	tests := []struct {
		name        string
		payload     map[string]interface{}
		expectedErr string
	}{
		{
			name: "missing task_id",
			payload: map[string]interface{}{
				"model": "haiku", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt", "exit_class": "completed",
			},
			expectedErr: "MISSING_TASK_ID",
		},
		{
			name: "missing model",
			payload: map[string]interface{}{
				"task_id": "task", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt", "exit_class": "completed",
			},
			expectedErr: "MISSING_MODEL",
		},
		{
			name: "missing agent_id",
			payload: map[string]interface{}{
				"task_id": "task", "model": "haiku", "request_id": "request", "attempt_id": "attempt", "exit_class": "completed",
			},
			expectedErr: "MISSING_AGENT_ID",
		},
		{
			name: "missing request_id",
			payload: map[string]interface{}{
				"task_id": "task", "model": "haiku", "agent_id": "agent", "attempt_id": "attempt", "exit_class": "completed",
			},
			expectedErr: "MISSING_REQUEST_ID",
		},
		{
			name: "missing exit_class",
			payload: map[string]interface{}{
				"task_id": "task", "model": "haiku", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt",
			},
			expectedErr: "MISSING_EXIT_CLASS",
		},
		{
			name: "invalid exit_class",
			payload: map[string]interface{}{
				"task_id": "task", "model": "haiku", "agent_id": "agent", "request_id": "request", "attempt_id": "attempt", "exit_class": "invalid",
			},
			expectedErr: "INVALID_EXIT_CLASS",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := json.Marshal(tt.payload)
			req := httptest.NewRequest("POST", "/research/permits/test-permit/finalize", bytes.NewReader(body))
			req.Header.Set("Authorization", authHeader)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			server.mux.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Errorf("expected status 400, got %d", w.Code)
			}

			var errResp map[string]interface{}
			json.NewDecoder(w.Body).Decode(&errResp)
			errObj, ok := errResp["error"].(map[string]interface{})
			if !ok {
				t.Fatalf("expected error object in response")
			}
			code, ok := errObj["code"].(string)
			if !ok || code != tt.expectedErr {
				t.Errorf("expected error code %s, got %s", tt.expectedErr, code)
			}
		})
	}
}

// TestFinalizeResearchPermitNotFound verifies 404 for non-existent permit.
func TestFinalizeResearchPermitNotFound(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	payload := map[string]interface{}{
		"task_id":    "test-task",
		"model":      "haiku",
		"agent_id":   "test-agent",
		"request_id": "test-request",
		"attempt_id": "test-attempt",
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/nonexistent-permit/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", w.Code)
	}

	var errResp map[string]interface{}
	json.NewDecoder(w.Body).Decode(&errResp)
	errObj, ok := errResp["error"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected error object in response")
	}
	code, ok := errObj["code"].(string)
	if !ok || code != "PERMIT_NOT_FOUND" {
		t.Errorf("expected error code PERMIT_NOT_FOUND, got %s", code)
	}
}

// TestFinalizeResearchPermitWithValidExitClasses verifies all valid exit classes are accepted.
func TestFinalizeResearchPermitWithValidExitClasses(t *testing.T) {
	validClasses := []string{"completed", "failed", "cancelled", "unknown"}

	for _, exitClass := range validClasses {
		t.Run(exitClass, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			authHeader := "Bearer test-token"

			payload := map[string]interface{}{
				"task_id":    "test-task",
				"model":      "haiku",
				"agent_id":   "test-agent",
				"request_id": "test-request",
				"attempt_id": "test-attempt",
				"exit_class": exitClass,
			}
			body, _ := json.Marshal(payload)

			req := httptest.NewRequest("POST", "/research/permits/nonexistent-permit/finalize", bytes.NewReader(body))
			req.Header.Set("Authorization", authHeader)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			server.mux.ServeHTTP(w, req)

			// We expect 404 (permit not found), not 400 (invalid exit_class)
			if w.Code != http.StatusNotFound {
				t.Errorf("expected status 404, got %d", w.Code)
			}
		})
	}
}

// TestRenewResearchPermitWithIdentityMismatch verifies identity validation on renew.
func TestRenewResearchPermitWithIdentityMismatch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to renew with different task_id
	payload := map[string]string{
		"task_id":    "different-task",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/renew", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if code, ok := resp["error"].(map[string]interface{})["code"]; !ok || code != "PERMIT_IDENTITY_MISMATCH" {
		t.Errorf("expected PERMIT_IDENTITY_MISMATCH error code, got %v", code)
	}
}

// TestRenewResearchPermitWithRequestIDMismatch verifies request_id identity validation on renew.
func TestRenewResearchPermitWithRequestIDMismatch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to renew with different request_id
	payload := map[string]string{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "different-request",
		"attempt_id": grant.Attempt.ID,
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/renew", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if code, ok := resp["error"].(map[string]interface{})["code"]; !ok || code != "PERMIT_IDENTITY_MISMATCH" {
		t.Errorf("expected PERMIT_IDENTITY_MISMATCH error code, got %v", code)
	}
}

// TestRenewResearchPermitSuccessfully verifies successful renewal of a permit.
func TestRenewResearchPermitSuccessfully(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Renew with correct identities
	payload := map[string]string{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/renew", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
		t.Errorf("response: %s", w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	attempt, ok := resp["attempt"].(map[string]interface{})
	if !ok || attempt["state"] != "active" {
		t.Errorf("expected active attempt, got %v", attempt)
	}
}

// TestFinalizeResearchPermitWithIdentityMismatch verifies identity validation on finalize.
func TestFinalizeResearchPermitWithIdentityMismatch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to finalize with different model
	payload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "sonnet",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if code, ok := resp["error"].(map[string]interface{})["code"]; !ok || code != "PERMIT_IDENTITY_MISMATCH" {
		t.Errorf("expected PERMIT_IDENTITY_MISMATCH error code, got %v", code)
	}
}

// TestFinalizeResearchPermitWithRequestIDMismatch verifies request_id identity validation on finalize.
func TestFinalizeResearchPermitWithRequestIDMismatch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to finalize with different request_id
	payload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "different-request",
		"attempt_id": grant.Attempt.ID,
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if code, ok := resp["error"].(map[string]interface{})["code"]; !ok || code != "PERMIT_IDENTITY_MISMATCH" {
		t.Errorf("expected PERMIT_IDENTITY_MISMATCH error code, got %v", code)
	}
}

// TestFinalizeResearchPermitSuccessfully verifies successful finalization of a permit.
func TestFinalizeResearchPermitSuccessfully(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Finalize with correct identities
	payload := map[string]interface{}{
		"task_id":      "task-1",
		"model":        "haiku",
		"agent_id":     "agent-1",
		"request_id":   "request-1",
		"attempt_id":   grant.Attempt.ID,
		"exit_class":   "completed",
		"usage_tokens": 1500,
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", w.Code)
		t.Errorf("response: %s", w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	attempt, ok := resp["attempt"].(map[string]interface{})
	if !ok || attempt["state"] != "finalized" || attempt["exit_class"] != "completed" {
		t.Errorf("expected finalized attempt with exit_class completed, got %v", attempt)
	}
}

// TestFinalizeResearchPermitReplay tests finalizing twice (replay scenario).
func TestFinalizeResearchPermitReplay(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Finalize first time
	payload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("first finalize failed: %d", w.Code)
	}

	// Try to finalize again - FinalizeResearchAttempt is idempotent, so it returns 200 with the finalized attempt
	req = httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected status 200 (idempotent), got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	// Verify that the attempt is still finalized
	attempt, ok := resp["attempt"].(map[string]interface{})
	if !ok || attempt["state"] != "finalized" {
		t.Errorf("expected finalized attempt on replay, got %v", attempt)
	}
}

// TestFinalizeResearchPermitWithNegativeUsageTokens verifies 400 for negative usage_tokens.
func TestFinalizeResearchPermitWithNegativeUsageTokens(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to finalize with negative usage_tokens
	usageTokens := int64(-100)
	payload := map[string]interface{}{
		"task_id":      "task-1",
		"model":        "haiku",
		"agent_id":     "agent-1",
		"request_id":   "request-1",
		"attempt_id":   grant.Attempt.ID,
		"exit_class":   "completed",
		"usage_tokens": usageTokens,
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected status 400, got %d", w.Code)
		t.Errorf("response: %s", w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err == nil {
		errObj, ok := resp["error"].(map[string]interface{})
		if ok {
			code, _ := errObj["code"].(string)
			if code != "INVALID_USAGE_TOKENS" {
				t.Errorf("expected error code INVALID_USAGE_TOKENS, got %s", code)
			}
		}
	}
}

// TestRenewResearchPermitAfterFinalize verifies 409 ATTEMPT_FINALIZED when renewing after finalize.
func TestRenewResearchPermitAfterFinalize(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Finalize the permit
	finalizePayload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
		"exit_class": "completed",
	}
	finalizeBody, _ := json.Marshal(finalizePayload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(finalizeBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("finalize failed: %d", w.Code)
	}

	// Try to renew after finalize - should get 409 ATTEMPT_FINALIZED
	renewPayload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": grant.Attempt.ID,
	}
	renewBody, _ := json.Marshal(renewPayload)

	req = httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/renew", bytes.NewReader(renewBody))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
		t.Errorf("response: %s", w.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err == nil {
		errObj, ok := resp["error"].(map[string]interface{})
		if ok {
			code, _ := errObj["code"].(string)
			if code != "ATTEMPT_FINALIZED" {
				t.Errorf("expected error code ATTEMPT_FINALIZED, got %s", code)
			}
		}
	}
}

// TestFinalizeResearchPermitWithWrongAttemptID verifies 409 ATTEMPT_FENCED for wrong attempt_id.
func TestFinalizeResearchPermitWithWrongAttemptID(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"

	// Create a research permit
	permitReq := store.PermitRequest{
		RequestID: "request-1",
		TaskID:    "task-1",
		ProjectID: "project-1",
		AgentID:   "agent-1",
		Model:     "haiku",
		AccountID: "account-1",
		Class:     "research_write",
		LeaseTTL:  5 * time.Minute,
	}

	cfg := store.ResearchPoolConfig{
		AccountID:          "account-1",
		StartRate:          1.0,
		BurstCapacity:      10,
		ConcurrentLimit:    5,
		CompletionReserved: 2,
	}
	_, err := server.store.ConfigureResearchPool(context.Background(), time.Now(), cfg)
	if err != nil {
		t.Fatalf("failed to configure pool: %v", err)
	}

	grant, err := server.store.RequestResearchPermit(context.Background(), time.Now(), permitReq)
	if err != nil {
		t.Fatalf("failed to request permit: %v", err)
	}

	// Try to finalize with a wrong attempt_id
	payload := map[string]interface{}{
		"task_id":    "task-1",
		"model":      "haiku",
		"agent_id":   "agent-1",
		"request_id": "request-1",
		"attempt_id": "wrong-attempt-id",
		"exit_class": "completed",
	}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/research/permits/"+grant.Permit.ID+"/finalize", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", w.Code)
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&resp); err == nil {
		errObj, ok := resp["error"].(map[string]interface{})
		if ok {
			code, _ := errObj["code"].(string)
			if code != "ATTEMPT_FENCED" {
				t.Errorf("expected error code ATTEMPT_FENCED, got %s", code)
			}
		}
	}
}

// TestFinalizeResearchPermitAfterTaskSubmission verifies finalize works after task submission.
func TestFinalizeResearchPermitAfterTaskSubmission(t *testing.T) {
	r := newResearchAPI(t, policy.ModeEnforce, 5, 5)
	authHeader := "Bearer test-token"

	// Create a task using the research API
	taskID := r.task("research")

	// Claim the task and get research admission
	claimW := r.claim(taskID, nil)
	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim task: got status %d", claimW.Code)
	}

	adm := admission(t, claimW)
	if adm == nil {
		t.Fatal("Research admission not granted for this task")
	}

	permitID := adm["permit_id"].(string)
	attemptID := adm["attempt_id"].(string)

	// Submit the task
	submitPayload := map[string]interface{}{
		"agent_id":   "agent",
		"attempt_id": attemptID,
	}
	submitBody, _ := json.Marshal(submitPayload)

	submitReq := httptest.NewRequest("POST", "/tasks/"+taskID+"/submit", bytes.NewReader(submitBody))
	submitReq.Header.Set("Authorization", authHeader)
	submitReq.Header.Set("Content-Type", "application/json")
	submitW := httptest.NewRecorder()
	r.server.mux.ServeHTTP(submitW, submitReq)

	if submitW.Code != http.StatusOK {
		t.Fatalf("submit failed: %d, response: %s", submitW.Code, submitW.Body.String())
	}

	// Now finalize the permit after submission - should still work
	finalizePayload := map[string]interface{}{
		"task_id":    taskID,
		"model":      "opus",
		"agent_id":   "agent",
		"request_id": adm["request_id"].(string),
		"attempt_id": attemptID,
		"exit_class": "completed",
	}
	finalizeBody, _ := json.Marshal(finalizePayload)

	finalizeReq := httptest.NewRequest("POST", "/research/permits/"+permitID+"/finalize", bytes.NewReader(finalizeBody))
	finalizeReq.Header.Set("Authorization", authHeader)
	finalizeReq.Header.Set("Content-Type", "application/json")
	finalizeW := httptest.NewRecorder()
	r.server.mux.ServeHTTP(finalizeW, finalizeReq)

	if finalizeW.Code != http.StatusOK {
		t.Errorf("expected status 200 after task submission, got %d", finalizeW.Code)
		t.Errorf("response: %s", finalizeW.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(finalizeW.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	attempt, ok := resp["attempt"].(map[string]interface{})
	if !ok || attempt["state"] != "finalized" {
		t.Errorf("expected finalized attempt after task submission, got %v", attempt)
	}
}

// TestFinalizeResearchPermitWithExpiredLease verifies 409 ATTEMPT_EXPIRED for expired lease.
func TestFinalizeResearchPermitWithExpiredLease(t *testing.T) {
	r := newResearchAPI(t, policy.ModeEnforce, 5, 5)
	authHeader := "Bearer test-token"

	// Create a task and claim it to get a permit with research admission
	taskID := r.task("research")
	claimW := r.claim(taskID, nil)
	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim task: got status %d", claimW.Code)
	}

	adm := admission(t, claimW)
	if adm == nil {
		t.Fatal("Research admission not granted for this task")
	}

	permitID := adm["permit_id"].(string)
	attemptID := adm["attempt_id"].(string)
	requestID := adm["request_id"].(string)

	// Advance the clock past the lease expiry (5 minute lease by default)
	r.clock.Advance(6 * time.Minute)

	// Try to finalize after lease expiry - should get 409 ATTEMPT_EXPIRED
	finalizePayload := map[string]interface{}{
		"task_id":    taskID,
		"model":      "opus",
		"agent_id":   "agent",
		"request_id": requestID,
		"attempt_id": attemptID,
		"exit_class": "completed",
	}
	finalizeBody, _ := json.Marshal(finalizePayload)

	finalizeReq := httptest.NewRequest("POST", "/research/permits/"+permitID+"/finalize", bytes.NewReader(finalizeBody))
	finalizeReq.Header.Set("Authorization", authHeader)
	finalizeReq.Header.Set("Content-Type", "application/json")
	finalizeW := httptest.NewRecorder()
	r.server.mux.ServeHTTP(finalizeW, finalizeReq)

	if finalizeW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", finalizeW.Code)
		t.Errorf("response: %s", finalizeW.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(finalizeW.Body).Decode(&resp); err == nil {
		errObj, ok := resp["error"].(map[string]interface{})
		if ok {
			code, _ := errObj["code"].(string)
			if code != "ATTEMPT_EXPIRED" {
				t.Errorf("expected error code ATTEMPT_EXPIRED, got %s", code)
			}
		}
	}
}

// TestRenewResearchPermitWithExpiredLease verifies 409 ATTEMPT_EXPIRED for expired lease on renew.
func TestRenewResearchPermitWithExpiredLease(t *testing.T) {
	r := newResearchAPI(t, policy.ModeEnforce, 5, 5)
	authHeader := "Bearer test-token"

	// Create a task and claim it to get a permit with research admission
	taskID := r.task("research")
	claimW := r.claim(taskID, nil)
	if claimW.Code != http.StatusOK {
		t.Fatalf("failed to claim task: got status %d", claimW.Code)
	}

	adm := admission(t, claimW)
	if adm == nil {
		t.Fatal("Research admission not granted for this task")
	}

	permitID := adm["permit_id"].(string)
	attemptID := adm["attempt_id"].(string)
	requestID := adm["request_id"].(string)

	// Advance the clock past the lease expiry (5 minute lease by default)
	r.clock.Advance(6 * time.Minute)

	// Try to renew after lease expiry - should get 409 ATTEMPT_EXPIRED
	renewPayload := map[string]interface{}{
		"task_id":    taskID,
		"model":      "opus",
		"agent_id":   "agent",
		"request_id": requestID,
		"attempt_id": attemptID,
	}
	renewBody, _ := json.Marshal(renewPayload)

	renewReq := httptest.NewRequest("POST", "/research/permits/"+permitID+"/renew", bytes.NewReader(renewBody))
	renewReq.Header.Set("Authorization", authHeader)
	renewReq.Header.Set("Content-Type", "application/json")
	renewW := httptest.NewRecorder()
	r.server.mux.ServeHTTP(renewW, renewReq)

	if renewW.Code != http.StatusConflict {
		t.Errorf("expected status 409, got %d", renewW.Code)
		t.Errorf("response: %s", renewW.Body.String())
	}

	var resp map[string]interface{}
	if err := json.NewDecoder(renewW.Body).Decode(&resp); err == nil {
		errObj, ok := resp["error"].(map[string]interface{})
		if ok {
			code, _ := errObj["code"].(string)
			if code != "ATTEMPT_EXPIRED" {
				t.Errorf("expected error code ATTEMPT_EXPIRED, got %s", code)
			}
		}
	}
}

// patchTestTasks creates n tasks in a fresh project and returns their ids.
func patchTestTasks(t *testing.T, server *Server, authHeader string, n int) []string {
	t.Helper()
	projectID, docID := setupProjectAndDocument(t, server, authHeader)
	var inputs []store.TaskInput
	for i := 0; i < n; i++ {
		inputs = append(inputs, store.TaskInput{Title: fmt.Sprintf("Task %d", i), Spec: fmt.Sprintf("spec %d", i), DocumentID: docID})
	}
	body, _ := json.Marshal(inputs)
	req := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	var created []store.Task
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil || len(created) != n {
		t.Fatalf("failed to create tasks: %v (%d)", err, len(created))
	}
	ids := make([]string, n)
	for i, c := range created {
		ids[i] = c.ID
	}
	return ids
}

func patchTask(server *Server, authHeader, id, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PATCH", "/tasks/"+id, strings.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	return w
}

func storedTask(t *testing.T, server *Server, id string) store.TaskWithDepsAndLinks {
	t.Helper()
	task, err := server.store.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return task
}

// TestPatchTaskPartialUpdateContract verifies absent fields are unchanged and unsupported fields are rejected.
func TestPatchTaskPartialUpdateContract(t *testing.T) {
	server := setupTestServer(t, "test-token")
	auth := "Bearer test-token"
	ids := patchTestTasks(t, server, auth, 3)
	a, b, c := ids[0], ids[1], ids[2]

	w := patchTask(server, auth, c, fmt.Sprintf(`{"depends_on":[%q,%q]}`, a, b))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp store.TaskWithDepsAndLinks
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resp.DependsOn, []string{a, b}) && !reflect.DeepEqual(resp.DependsOn, []string{b, a}) {
		t.Fatalf("response depends_on = %v, want [a b]", resp.DependsOn)
	}
	before := storedTask(t, server, c)
	if len(before.DependsOn) != 2 {
		t.Fatalf("stored depends_on = %v, want 2 edges", before.DependsOn)
	}

	cases := []struct {
		name, body, wantField string
		wantStatus            int
	}{
		{"empty object is a no-op", `{}`, "", http.StatusOK},
		{"spec rejected", `{"spec":"x"}`, "spec", http.StatusBadRequest},
		{"spec with depends_on rejected", fmt.Sprintf(`{"depends_on":[%q],"spec":"x"}`, a), "spec", http.StatusBadRequest},
		{"title rejected", `{"title":"x"}`, "title", http.StatusBadRequest},
		{"state rejected", `{"state":"done"}`, "state", http.StatusBadRequest},
		{"unknown field rejected", `{"bogus":1}`, "bogus", http.StatusBadRequest},
		{"null depends_on rejected", `{"depends_on":null}`, "", http.StatusBadRequest},
		{"non-array depends_on rejected", `{"depends_on":"x"}`, "", http.StatusBadRequest},
		{"non-object body rejected", `null`, "", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := patchTask(server, auth, c, tc.body)
			if w.Code != tc.wantStatus {
				t.Fatalf("expected %d, got %d: %s", tc.wantStatus, w.Code, w.Body.String())
			}
			if tc.wantField != "" && !strings.Contains(w.Body.String(), tc.wantField) {
				t.Errorf("error does not name %q: %s", tc.wantField, w.Body.String())
			}
			after := storedTask(t, server, c)
			if !reflect.DeepEqual(after.DependsOn, before.DependsOn) {
				t.Errorf("edges changed: before %v after %v", before.DependsOn, after.DependsOn)
			}
			if after.Spec != before.Spec || after.Title != before.Title || after.State != before.State {
				t.Errorf("task fields changed: before %+v after %+v", before, after)
			}
			if tc.wantStatus == http.StatusOK {
				var got store.TaskWithDepsAndLinks
				json.NewDecoder(w.Body).Decode(&got)
				if got.ID != c || len(got.DependsOn) != 2 {
					t.Errorf("no-op response = id %q depends_on %v", got.ID, got.DependsOn)
				}
			}
		})
	}

	// Empty array clears the list.
	w = patchTask(server, auth, c, `{"depends_on":[]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if got := storedTask(t, server, c).DependsOn; len(got) != 0 {
		t.Errorf("depends_on not cleared: %v", got)
	}
}

func postUnclaim(server *Server, authHeader, taskID string, payload map[string]string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/tasks/"+taskID+"/unclaim", bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	return w
}

func TestUnclaimHandsTaskBackToReady(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID, _ := setupClaimedTask(t, server, authHeader)

	if w := postUnclaim(server, authHeader, taskID, map[string]string{"agent_id": "other-agent", "reason": "x"}); w.Code != http.StatusConflict {
		t.Fatalf("non-owner: expected 409, got %d", w.Code)
	} else {
		var e struct {
			Error struct {
				State string `json:"state"`
			} `json:"error"`
		}
		json.NewDecoder(w.Body).Decode(&e)
		if e.Error.State != "in_progress" {
			t.Fatalf("non-owner 409 should carry current state in_progress, got %q", e.Error.State)
		}
	}
	if w := postUnclaim(server, authHeader, taskID, map[string]string{"agent_id": "agent-1"}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing reason: expected 400, got %d", w.Code)
	}

	// setupClaimedTask's owner is whoever it claimed as; read it from the task.
	req := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	req.Header.Set("Authorization", authHeader)
	gw := httptest.NewRecorder()
	server.mux.ServeHTTP(gw, req)
	var task struct {
		Assignee string `json:"assignee"`
	}
	json.NewDecoder(gw.Body).Decode(&task)

	w := postUnclaim(server, authHeader, taskID, map[string]string{"agent_id": task.Assignee, "reason": "session limit"})
	if w.Code != http.StatusOK {
		t.Fatalf("owner: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		State    string  `json:"state"`
		Assignee *string `json:"assignee"`
	}
	json.NewDecoder(w.Body).Decode(&got)
	if got.State != "ready" || got.Assignee != nil {
		t.Fatalf("expected ready and unassigned, got %+v", got)
	}
	if w := postUnclaim(server, authHeader, taskID, map[string]string{"agent_id": task.Assignee, "reason": "again"}); w.Code != http.StatusConflict {
		t.Fatalf("repeat: expected 409, got %d", w.Code)
	} else {
		var e struct {
			Error struct {
				State string `json:"state"`
			} `json:"error"`
		}
		json.NewDecoder(w.Body).Decode(&e)
		if e.Error.State != "ready" {
			t.Fatalf("repeat 409 should carry current state ready, got %q", e.Error.State)
		}
	}
}

func patchReviewModels(t *testing.T, server *Server, authHeader, taskID string, payload map[string]interface{}) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest("PATCH", "/tasks/"+taskID, bytes.NewReader(body))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	return w
}

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]map[string]interface{}
	json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(&resp)
	code, _ := resp["error"]["code"].(string)
	return code
}

func TestPatchTaskReviewModels(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := setupTaskInReview(t, server, authHeader)

	// The task is in review with a default (opus) reviewer; replace it with sonnet.
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"review_models": []string{"sonnet"}})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var got store.Task
	json.NewDecoder(w.Body).Decode(&got)
	if len(got.ReviewModels) != 1 || got.ReviewModels[0] != "sonnet" {
		t.Errorf("review_models = %v", got.ReviewModels)
	}

	for name, tc := range map[string]struct {
		payload map[string]interface{}
		status  int
		code    string
	}{
		"null":    {map[string]interface{}{"review_models": nil}, 400, "INVALID_REVIEW_MODELS"},
		"empty":   {map[string]interface{}{"review_models": []string{}}, 400, "INVALID_REVIEW_MODELS"},
		"unknown": {map[string]interface{}{"review_models": []string{"nope"}}, 400, "UNKNOWN_MODEL"},
	} {
		w := patchReviewModels(t, server, authHeader, taskID, tc.payload)
		if w.Code != tc.status || errorCode(t, w) != tc.code {
			t.Errorf("%s: got %d %q, want %d %s", name, w.Code, errorCode(t, w), tc.status, tc.code)
		}
	}
}

func TestSupersedeWithReviewModels(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := setupTaskInReview(t, server, authHeader)

	supersede := func(id string, payload map[string]interface{}) *httptest.ResponseRecorder {
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest("POST", "/tasks/"+id+"/supersede", bytes.NewReader(body))
		req.Header.Set("Authorization", authHeader)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)
		return w
	}

	if w := supersede(taskID, map[string]interface{}{"review_models": []string{}}); w.Code != 400 || errorCode(t, w) != "INVALID_REVIEW_MODELS" {
		t.Errorf("empty list: %d %q", w.Code, errorCode(t, w))
	}
	if w := supersede(taskID, map[string]interface{}{"review_models": []string{"nope"}}); w.Code != 400 || errorCode(t, w) != "UNKNOWN_MODEL" {
		t.Errorf("unknown model: %d %q", w.Code, errorCode(t, w))
	}
	w := supersede(taskID, map[string]interface{}{"review_models": []string{"sonnet", "haiku"}})
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var replacement store.Task
	json.NewDecoder(w.Body).Decode(&replacement)
	if len(replacement.ReviewModels) != 2 || replacement.ReviewModels[0] != "sonnet" || replacement.ReviewModels[1] != "haiku" {
		t.Errorf("replacement review_models = %v", replacement.ReviewModels)
	}

	// Without review_models the replacement copies the list.
	w = supersede(replacement.ID, map[string]interface{}{})
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var copied store.Task
	json.NewDecoder(w.Body).Decode(&copied)
	if len(copied.ReviewModels) != 2 || copied.ReviewModels[0] != "sonnet" {
		t.Errorf("copied review_models = %v", copied.ReviewModels)
	}
}

func TestPatchTaskReviewModelsAndDependsOnIsAtomic(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	taskID := setupTaskInReview(t, server, authHeader)

	children := func() int {
		var n int
		for _, tk := range mustListTasks(t, server, authHeader, taskID) {
			if tk.TargetTaskID != nil && *tk.TargetTaskID == taskID && tk.State != "abandoned" {
				n++
			}
		}
		return n
	}
	before := children()
	var initial []string
	{
		var got store.Task
		json.NewDecoder(patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{}).Body).Decode(&got)
		initial = got.ReviewModels
	}
	if before == 0 {
		t.Fatalf("expected an open review child before the PATCH")
	}

	for name, deps := range map[string]interface{}{"self": []string{taskID}, "null": nil} {
		w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"review_models": []string{"sonnet"}, "depends_on": deps})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", name, w.Code, w.Body.String())
		}
		gw := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{})
		var got store.Task
		json.NewDecoder(gw.Body).Decode(&got)
		if len(got.ReviewModels) != len(initial) {
			t.Errorf("%s: refused PATCH changed review_models to %v", name, got.ReviewModels)
		}
		if n := children(); n != before {
			t.Errorf("%s: refused PATCH changed live review children %d -> %d", name, before, n)
		}
	}
}

func TestPatchTaskAwaitChecks(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a build track task with await_checks=false (default)
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Test task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "build"
	}]`)))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var tasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode create response: %v", err)
	}
	taskID := tasks[0].ID

	// Verify initial await_checks is false
	var got store.Task
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	if err := json.NewDecoder(getW.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode get response: %v", err)
	}
	if got.AwaitChecks != false {
		t.Fatalf("initial await_checks = %v, want false", got.AwaitChecks)
	}

	// PATCH to set await_checks=true
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"await_checks": true})
	if w.Code != http.StatusOK {
		t.Fatalf("set true: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode patch response: %v", err)
	}
	if got.AwaitChecks != true {
		t.Fatalf("after PATCH true: await_checks = %v, want true", got.AwaitChecks)
	}

	// Verify stored value
	storedTask := storedTask(t, server, taskID)
	if storedTask.AwaitChecks != true {
		t.Fatalf("stored await_checks = %v, want true", storedTask.AwaitChecks)
	}

	// PATCH to set await_checks=false
	w = patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"await_checks": false})
	if w.Code != http.StatusOK {
		t.Fatalf("set false: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode patch response: %v", err)
	}
	if got.AwaitChecks != false {
		t.Fatalf("after PATCH false: await_checks = %v, want false", got.AwaitChecks)
	}

	// PATCH to set await_checks=true again
	w = patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"await_checks": true})
	if w.Code != http.StatusOK {
		t.Fatalf("set true again: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// PATCH with omitted await_checks should not change it while changing another field
	// Create another task to depend on
	createReq2 := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Dependency task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "build"
	}]`)))
	createReq2.Header.Set("Authorization", authHeader)
	createReq2.Header.Set("Content-Type", "application/json")
	createW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(createW2, createReq2)
	var depTasks []store.Task
	if err := json.NewDecoder(createW2.Body).Decode(&depTasks); err != nil {
		t.Fatalf("failed to decode dependency task response: %v", err)
	}
	depTaskID := depTasks[0].ID

	// PATCH to change depends_on while omitting await_checks (which should stay true)
	w = patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"depends_on": []string{depTaskID}})
	if w.Code != http.StatusOK {
		t.Fatalf("omit await_checks: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode patch response: %v", err)
	}
	if got.AwaitChecks != true {
		t.Fatalf("after PATCH omit await_checks while changing depends_on: await_checks = %v, want true", got.AwaitChecks)
	}

	// Verify it's in the summary
	listReq := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks?fields=summary", nil)
	listReq.Header.Set("Authorization", authHeader)
	listW := httptest.NewRecorder()
	server.mux.ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("list summary: expected 200, got %d: %s", listW.Code, listW.Body.String())
	}
	var summaries []map[string]interface{}
	if err := json.NewDecoder(listW.Body).Decode(&summaries); err != nil {
		t.Fatalf("failed to decode summary list: %v", err)
	}
	found := false
	for _, s := range summaries {
		if s["id"] == taskID {
			found = true
			if awaitChecks, ok := s["await_checks"].(bool); !ok || awaitChecks != true {
				t.Fatalf("summary await_checks = %v, want true", s["await_checks"])
			}
			break
		}
	}
	if !found {
		t.Fatalf("task not found in summary list")
	}
}

func TestPatchTaskAwaitChecksRejectResearch(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a research track task
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Test research task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "research"
	}]`)))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var tasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode create response: %v", err)
	}
	taskID := tasks[0].ID

	// Try to PATCH to set await_checks=true on research task
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{"await_checks": true})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "AWAIT_CHECKS_RESEARCH") {
		t.Fatalf("error should contain AWAIT_CHECKS_RESEARCH: %s", w.Body.String())
	}

	// Verify the task is unchanged
	var got store.Task
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	if err := json.NewDecoder(getW.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode get response: %v", err)
	}
	if got.AwaitChecks != false {
		t.Fatalf("await_checks should be unchanged at false, got %v", got.AwaitChecks)
	}
}

func TestPatchTaskAwaitChecksMixedFieldRefusal(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a research track task
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Test research task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "research"
	}]`)))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var tasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode create response: %v", err)
	}
	taskID := tasks[0].ID

	// Create a build task to depend on
	createReq2 := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Dependency task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "build"
	}]`)))
	createReq2.Header.Set("Authorization", authHeader)
	createReq2.Header.Set("Content-Type", "application/json")
	createW2 := httptest.NewRecorder()
	server.mux.ServeHTTP(createW2, createReq2)
	var depTasks []store.Task
	if err := json.NewDecoder(createW2.Body).Decode(&depTasks); err != nil {
		t.Fatalf("failed to decode dependency task response: %v", err)
	}
	depTaskID := depTasks[0].ID

	// Try to PATCH with both depends_on and await_checks=true on research task
	// Should fail on await_checks and not modify depends_on
	w := patchReviewModels(t, server, authHeader, taskID, map[string]interface{}{
		"depends_on":   []string{depTaskID},
		"await_checks": true,
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "AWAIT_CHECKS_RESEARCH") {
		t.Fatalf("error should contain AWAIT_CHECKS_RESEARCH: %s", w.Body.String())
	}

	// Verify that the task was NOT changed (atomicity requirement).
	// Get the task with deps and links to check both await_checks and depends_on.
	getReq := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	getReq.Header.Set("Authorization", authHeader)
	getW := httptest.NewRecorder()
	server.mux.ServeHTTP(getW, getReq)
	var got store.TaskWithDepsAndLinks
	if err := json.NewDecoder(getW.Body).Decode(&got); err != nil {
		t.Fatalf("failed to decode get response: %v", err)
	}
	if got.AwaitChecks != false {
		t.Fatalf("await_checks should be unchanged at false, got %v", got.AwaitChecks)
	}

	// The key atomicity check: depends_on should still be empty (unchanged from the failed PATCH)
	if len(got.DependsOn) > 0 {
		t.Fatalf("depends_on should be empty (not changed by the failed PATCH), got %v", got.DependsOn)
	}
}

func TestPatchTaskAwaitChecksRejectNull(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	// Create a build track task
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader([]byte(`[{
		"title": "Test task",
		"spec": "Test spec",
		"document_id": "`+docID+`",
		"model": "haiku",
		"track": "build"
	}]`)))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	var tasks []store.Task
	if err := json.NewDecoder(createW.Body).Decode(&tasks); err != nil {
		t.Fatalf("failed to decode create response: %v", err)
	}
	taskID := tasks[0].ID

	// Try to PATCH with await_checks=null
	req := httptest.NewRequest("PATCH", "/tasks/"+taskID, bytes.NewReader([]byte(`{"await_checks": null}`)))
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "INVALID_AWAIT_CHECKS") {
		t.Fatalf("error should contain INVALID_AWAIT_CHECKS: %s", w.Body.String())
	}
}

// mustListTasks lists the tasks of the project that holds taskID.
func mustListTasks(t *testing.T, server *Server, authHeader, taskID string) []store.Task {
	t.Helper()
	var self store.Task
	gr := httptest.NewRequest("GET", "/tasks/"+taskID, nil)
	gr.Header.Set("Authorization", authHeader)
	gw := httptest.NewRecorder()
	server.mux.ServeHTTP(gw, gr)
	json.NewDecoder(gw.Body).Decode(&self)
	req := httptest.NewRequest("GET", "/projects/"+self.ProjectID+"/tasks", nil)
	req.Header.Set("Authorization", authHeader)
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	var tasks []store.Task
	json.NewDecoder(w.Body).Decode(&tasks)
	return tasks
}

// TestListTasksSummaryMatchesFullListMinusBodies verifies the fields=summary
// response carries the same keys and values as the full list without spec/result,
// for a task that has both a spec and a result.
func TestListTasksSummaryMatchesFullListMinusBodies(t *testing.T) {
	server := setupTestServer(t, "test-token")
	authHeader := "Bearer test-token"
	projectID, docID := setupProjectAndDocument(t, server, authHeader)

	taskBody, _ := json.Marshal([]store.TaskInput{{Title: "Task 1", Spec: "This is the spec", DocumentID: docID}})
	createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
	createReq.Header.Set("Authorization", authHeader)
	createReq.Header.Set("Content-Type", "application/json")
	createW := httptest.NewRecorder()
	server.mux.ServeHTTP(createW, createReq)
	if createW.Code != http.StatusCreated {
		t.Fatalf("expected status 201, got %d: %s", createW.Code, createW.Body.String())
	}
	if _, err := server.store.Conn().ExecContext(context.Background(), "UPDATE task SET result = ? WHERE project_id = ?", "the result", projectID); err != nil {
		t.Fatalf("failed to set result: %v", err)
	}

	list := func(query string) []map[string]interface{} {
		req := httptest.NewRequest("GET", "/projects/"+projectID+"/tasks"+query, nil)
		req.Header.Set("Authorization", authHeader)
		w := httptest.NewRecorder()
		server.mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", w.Code)
		}
		var out []map[string]interface{}
		if err := json.NewDecoder(w.Body).Decode(&out); err != nil {
			t.Fatalf("failed to decode: %v", err)
		}
		return out
	}

	full := list("")
	summary := list("?fields=summary")
	if len(full) != 1 || len(summary) != 1 {
		t.Fatalf("expected one task each, got %d and %d", len(full), len(summary))
	}
	if full[0]["spec"] != "This is the spec" || full[0]["result"] != "the result" {
		t.Errorf("full list should include spec and result, got %v / %v", full[0]["spec"], full[0]["result"])
	}
	delete(full[0], "spec")
	delete(full[0], "result")
	if !reflect.DeepEqual(full[0], summary[0]) {
		t.Errorf("summary differs from full list minus bodies:\nfull:    %v\nsummary: %v", full[0], summary[0])
	}
}

// TestHoldReleaseAndPatchRecordActor checks the optional actor on hold and release (no body, {},
// {"actor":"x"}) and on PATCH /tasks/{id} dependency and await_checks updates.
func TestHoldReleaseAndPatchRecordActor(t *testing.T) {
	e := newContEnv(t)
	taskID, projectID := e.newParent()
	var created []store.Task
	other := []store.TaskInput{{Title: "Other", Spec: "Other work", DocumentID: e.get(taskID).DocumentID, Model: "haiku", Track: "build"}}
	if err := json.Unmarshal(e.mustCall("POST", "/projects/"+projectID+"/tasks", other, http.StatusCreated), &created); err != nil || len(created) != 1 {
		t.Fatalf("failed to create the second task: %v", err)
	}

	events := func(id string) []store.Event {
		var evs []store.Event
		if err := json.Unmarshal(e.mustCall("GET", "/tasks/"+id+"/events", nil, http.StatusOK), &evs); err != nil {
			t.Fatalf("decode events: %v", err)
		}
		return evs
	}
	lastOf := func(id, kind string) store.Event {
		var last *store.Event
		evs := events(id)
		for i := range evs {
			if evs[i].Kind == kind {
				last = &evs[i]
			}
		}
		if last == nil {
			t.Fatalf("no %s event in %+v", kind, evs)
		}
		return *last
	}

	for _, tc := range []struct {
		name    string
		payload interface{}
		want    string
	}{
		{"no body", nil, "system"},
		{"empty object", map[string]interface{}{}, "system"},
		{"actor", map[string]interface{}{"actor": "x"}, "x"},
	} {
		e.mustCall("POST", "/tasks/"+taskID+"/hold", tc.payload, http.StatusOK)
		if got := lastOf(taskID, "task_held").Actor; got != tc.want {
			t.Errorf("hold %s: actor = %q, want %q", tc.name, got, tc.want)
		}
		e.mustCall("POST", "/tasks/"+taskID+"/release", tc.payload, http.StatusOK)
		if got := lastOf(taskID, "task_released").Actor; got != tc.want {
			t.Errorf("release %s: actor = %q, want %q", tc.name, got, tc.want)
		}
	}

	e.mustCall("PATCH", "/tasks/"+taskID, map[string]interface{}{"depends_on": []string{created[0].ID}, "actor": "x"}, http.StatusOK)
	if got := lastOf(taskID, "task_updated").Actor; got != "x" {
		t.Errorf("depends_on update: actor = %q, want x", got)
	}
	buildID := created[0].ID
	e.mustCall("PATCH", "/tasks/"+buildID, map[string]interface{}{"await_checks": true}, http.StatusOK)
	if got := lastOf(buildID, "task_updated").Actor; got != "system" {
		t.Errorf("await_checks update: actor = %q, want system", got)
	}
}

// TestPatchReviewModelsAndDepsRecordsActorForBoth checks one PATCH changing review_models and
// depends_on records the supplied actor on both the review_models_changed and task_updated events.
func TestPatchReviewModelsAndDepsRecordsActorForBoth(t *testing.T) {
	e := newContEnv(t)
	taskID, projectID := e.newParent()
	var created []store.Task
	other := []store.TaskInput{{Title: "Other", Spec: "Other work", DocumentID: e.get(taskID).DocumentID, Model: "haiku", Track: "build"}}
	if err := json.Unmarshal(e.mustCall("POST", "/projects/"+projectID+"/tasks", other, http.StatusCreated), &created); err != nil || len(created) != 1 {
		t.Fatalf("failed to create the second task: %v", err)
	}
	models := []string{"opus", "sonnet"}
	if len(e.get(taskID).ReviewModels) == 2 && e.get(taskID).ReviewModels[0] == "opus" {
		models = []string{"sonnet"}
	}
	e.mustCall("PATCH", "/tasks/"+taskID, map[string]interface{}{
		"review_models": models, "depends_on": []string{created[0].ID}, "actor": "mcp:bob",
	}, http.StatusOK)

	var evs []store.Event
	if err := json.Unmarshal(e.mustCall("GET", "/tasks/"+taskID+"/events", nil, http.StatusOK), &evs); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	for _, kind := range []string{"review_models_changed", "task_updated"} {
		found := false
		for _, ev := range evs {
			if ev.Kind == kind {
				found = true
				if ev.Actor != "mcp:bob" {
					t.Errorf("%s actor = %q, want mcp:bob", kind, ev.Actor)
				}
			}
		}
		if !found {
			t.Errorf("no %s event in %+v", kind, evs)
	}
}
		}

// TestPromoteTaskOptionalActorBody verifies promote works with no body, {}, and an actor.
func TestPromoteTaskOptionalActorBody(t *testing.T) {
	cases := []struct {
		name, body, wantActor string
	}{
		{"no body", "", "system"},
		{"empty object", "{}", "system"},
		{"actor", `{"actor":"x"}`, "x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := setupTestServer(t, "test-token")
			authHeader := "Bearer test-token"
			projectID, docID := setupProjectAndDocument(t, server, authHeader)

			taskBody, _ := json.Marshal([]store.TaskInput{{Title: "T", Spec: "s", DocumentID: docID}})
			createReq := httptest.NewRequest("POST", "/projects/"+projectID+"/tasks", bytes.NewReader(taskBody))
			createReq.Header.Set("Authorization", authHeader)
			createReq.Header.Set("Content-Type", "application/json")
			createW := httptest.NewRecorder()
			server.mux.ServeHTTP(createW, createReq)
			var created []store.Task
			json.NewDecoder(createW.Body).Decode(&created)
			taskID := created[0].ID

			var reader io.Reader
			if tc.body != "" {
				reader = strings.NewReader(tc.body)
			}
			req := httptest.NewRequest("POST", "/tasks/"+taskID+"/promote", reader)
			req.Header.Set("Authorization", authHeader)
			w := httptest.NewRecorder()
			server.mux.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
			}

			events, err := server.store.ListEvents(context.Background(), taskID)
			if err != nil {
				t.Fatalf("failed to list events: %v", err)
			}
			found := false
			for _, e := range events {
				if e.Kind == "transition" {
					found = true
					if e.Actor != tc.wantActor {
						t.Errorf("actor = %q, want %q", e.Actor, tc.wantActor)
					}
				}
			}
			if !found {
				t.Error("transition event not found")
			}
		})
	}
}
