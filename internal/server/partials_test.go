package server

import (
	"testing"

	"github.com/Xephyrus/download-widget/internal/config"
)

func TestParseWorkersCapsAtMaxWorkers(t *testing.T) {
	if got := parseWorkers("9", 5); got != config.MaxWorkers {
		t.Fatalf("parseWorkers(\"9\", 5) = %d, want %d", got, config.MaxWorkers)
	}

	if got := parseWorkers("8", 5); got != 8 {
		t.Fatalf("parseWorkers(\"8\", 5) = %d, want 8", got)
	}
}
