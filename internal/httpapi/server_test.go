package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"searchswitch/internal/rollout"
	"searchswitch/internal/search"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	oldView, err := search.NewView("old", []search.Document{
		{ID: "a", Text: "search service"},
		{ID: "b", Text: "search index"},
	})
	if err != nil {
		t.Fatal(err)
	}
	newView, err := search.SharedView("new", oldView)
	if err != nil {
		t.Fatal(err)
	}
	router, err := rollout.NewRouter(rollout.Config{MinLatencySamples: 100000}, oldView, newView)
	if err != nil {
		t.Fatal(err)
	}
	return New(router)
}

func TestSearchEndpoint(t *testing.T) {
	handler := testServer(t).Handler()
	request := httptest.NewRequest(http.MethodGet, "/search?request_id=r1&q=search&limit=1", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response rollout.QueryResponse
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response.View != "old" || len(response.Hits) != 1 {
		t.Fatalf("response = %#v", response)
	}
}

func TestSearchEndpointRequiresRequestID(t *testing.T) {
	handler := testServer(t).Handler()
	request := httptest.NewRequest(http.MethodGet, "/search?q=search", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
}
