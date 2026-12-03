package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Xephyrus/download-widget/internal/config"
	"github.com/Xephyrus/download-widget/internal/db"
)

func TestParseWorkersCapsAtMaxWorkers(t *testing.T) {
	if got := parseWorkers("9", 5); got != config.MaxWorkers {
		t.Fatalf("parseWorkers(\"9\", 5) = %d, want %d", got, config.MaxWorkers)
	}

	if got := parseWorkers("8", 5); got != 8 {
		t.Fatalf("parseWorkers(\"8\", 5) = %d, want 8", got)
	}
}

func TestAPIListOmitsFolderTitle(t *testing.T) {
	store, _, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertFolderTyped("123", "123", "", db.IllustTypeIllust, "private title", nil); err != nil {
		t.Fatal(err)
	}

	s := New(config.Config{}, store, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/list", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	var response struct {
		Data struct {
			Folders []map[string]json.RawMessage `json:"folders"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Data.Folders) != 1 {
		t.Fatalf("got %d folders, want 1", len(response.Data.Folders))
	}
	if _, ok := response.Data.Folders[0]["title"]; ok {
		t.Fatal("folder list response unexpectedly contains title")
	}
}
