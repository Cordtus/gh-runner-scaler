package fsstate

import (
	"context"
	"testing"
	"time"
)

// The materializing stamp round-trips through its own file and is cleaned
// up with the container's state (issue #25 materializing clones).
func TestMaterializingMarkRoundTrip(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := s.GetMaterializing(ctx, "gh-runner-2"); err == nil {
		t.Fatal("expected no mark before MarkMaterializing")
	}

	marked := time.Now().Add(-time.Minute)
	if err := s.MarkMaterializing(ctx, "gh-runner-2", marked); err != nil {
		t.Fatalf("MarkMaterializing failed: %v", err)
	}
	got, err := s.GetMaterializing(ctx, "gh-runner-2")
	if err != nil {
		t.Fatalf("GetMaterializing failed: %v", err)
	}
	// The stamp persists as whole Unix seconds.
	if got.Unix() != marked.Unix() {
		t.Fatalf("mark = %v, want %v", got, marked)
	}

	if err := s.ClearMaterializing(ctx, "gh-runner-2"); err != nil {
		t.Fatalf("ClearMaterializing failed: %v", err)
	}
	if _, err := s.GetMaterializing(ctx, "gh-runner-2"); err == nil {
		t.Fatal("mark survived ClearMaterializing")
	}

	// Scale-down state cleanup also removes a leftover mark.
	if err := s.MarkMaterializing(ctx, "gh-runner-3", marked); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "gh-runner-3"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := s.GetMaterializing(ctx, "gh-runner-3"); err == nil {
		t.Fatal("mark survived state Delete")
	}
}
