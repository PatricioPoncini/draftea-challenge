package ids

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewV7AtRoundTrips(t *testing.T) {
	at := time.Date(2026, 3, 31, 23, 59, 59, 123_000_000, time.UTC)
	id, err := NewV7At(at)
	if err != nil {
		t.Fatal(err)
	}
	if !IsV7(id) {
		t.Fatalf("not a v7 uuid: %s", id)
	}
	if got := TimeOf(id); !got.Equal(at) {
		t.Fatalf("TimeOf = %s, want %s", got, at)
	}
}

func TestIsV7RejectsOtherVersions(t *testing.T) {
	if IsV7(uuid.New()) {
		t.Fatal("v4 accepted as v7")
	}
}
