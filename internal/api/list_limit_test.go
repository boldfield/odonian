package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/boldfield/odonian/internal/store"
)

func getJSON(t *testing.T, server *Server, path string, out any) int {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	server.mux.ServeHTTP(w, req)
	if w.Code == http.StatusOK && out != nil {
		if err := json.NewDecoder(w.Body).Decode(out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return w.Code
}

func TestListLimitInvalidValues(t *testing.T) {
	server := setupTestServer(t, "test-token")
	taskID, _ := setupClaimedTask(t, server, "Bearer test-token")
	projectID, _ := setupProjectAndDocument(t, server, "Bearer test-token")
	for _, base := range []string{"/projects?", "/projects/" + projectID + "/documents?", "/tasks/" + taskID + "/events?"} {
		for _, bad := range []string{"limit=0", "limit=-1", "limit=1001", "limit=abc", "limit="} {
			if code := getJSON(t, server, base+bad, nil); code != http.StatusBadRequest {
				t.Errorf("%s%s = %d, want 400", base, bad, code)
			}
		}
		if code := getJSON(t, server, base+"limit=1000", nil); code != http.StatusOK {
			t.Errorf("%slimit=1000 = %d, want 200", base, code)
		}
	}
	if code := getJSON(t, server, "/tasks/"+taskID+"/events?order=sideways", nil); code != http.StatusBadRequest {
		t.Errorf("bad order = %d, want 400", code)
	}
}

func TestListProjectsAndDocumentsLimit(t *testing.T) {
	server := setupTestServer(t, "test-token")
	for i := 0; i < 3; i++ {
		if _, err := server.store.CreateProject(context.Background(), fmt.Sprintf("lim-%d", i), "https://example.com/r"); err != nil {
			t.Fatal(err)
		}
	}
	var all, two []store.Project
	getJSON(t, server, "/projects", &all)
	getJSON(t, server, "/projects?limit=2", &two)
	if len(all) < 3 || len(two) != 2 || two[0].ID != all[0].ID || two[1].ID != all[1].ID {
		t.Errorf("projects limit=2 returned %d of %d rows", len(two), len(all))
	}

	p, _ := server.store.CreateProject(context.Background(), "lim-docs", "https://example.com/r")
	for i := 0; i < 3; i++ {
		if _, err := server.store.CreateDocument(context.Background(), p.ID, "feature_spec", fmt.Sprintf("f%d", i), fmt.Sprintf("f%d.md", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	var docs, one []store.Document
	getJSON(t, server, "/projects/"+p.ID+"/documents", &docs)
	getJSON(t, server, "/projects/"+p.ID+"/documents?limit=1", &one)
	if len(docs) != 3 || len(one) != 1 || one[0].ID != docs[0].ID {
		t.Errorf("documents limit=1 returned %d of %d rows", len(one), len(docs))
	}
}

func TestTaskEventsLimitAndOrder(t *testing.T) {
	server := setupTestServer(t, "test-token")
	taskID, _ := setupClaimedTask(t, server, "Bearer test-token")
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := server.store.Conn().ExecContext(ctx,
			`INSERT INTO event (id, task_id, actor, kind, created_at) VALUES (?, ?, 'tester', 'note', '2030-01-01T00:00:00.000000000Z')`,
			fmt.Sprintf("zz-api-%d", i), taskID); err != nil {
			t.Fatal(err)
		}
	}
	var def, asc, desc, top []store.Event
	getJSON(t, server, "/tasks/"+taskID+"/events", &def)
	getJSON(t, server, "/tasks/"+taskID+"/events?order=asc", &asc)
	getJSON(t, server, "/tasks/"+taskID+"/events?order=desc", &desc)
	getJSON(t, server, "/tasks/"+taskID+"/events?order=desc&limit=2", &top)
	a, _ := json.Marshal(def)
	b, _ := json.Marshal(asc)
	if string(a) != string(b) {
		t.Errorf("order=asc differs from default")
	}
	if len(desc) != len(asc) || len(top) != 2 {
		t.Fatalf("lengths asc=%d desc=%d top=%d", len(asc), len(desc), len(top))
	}
	for i := range asc {
		if desc[len(desc)-1-i].ID != asc[i].ID {
			t.Fatalf("desc is not the reverse of asc at %d", i)
		}
	}
	if top[0].ID != desc[0].ID || top[1].ID != desc[1].ID || top[0].ID != "zz-api-2" {
		t.Errorf("limited desc = %s,%s", top[0].ID, top[1].ID)
	}
	var first []store.Event
	getJSON(t, server, "/tasks/"+taskID+"/events?limit=1", &first)
	if len(first) != 1 || first[0].ID != asc[0].ID {
		t.Errorf("asc limit=1 is not the first row")
	}
}
