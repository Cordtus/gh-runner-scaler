package iface

import (
	"context"
	"time"

	"github.com/Cordtus/gh-runner-scaler/internal/domain"
)

// StateStore abstracts container state tracking (last-active timestamps).
// The filesystem provider uses .state/ files; future providers could
// use Supabase, Redis, a SQL database, etc.
type StateStore interface {
	// GetLastActive returns the last-active timestamp for a container.
	GetLastActive(ctx context.Context, name string) (time.Time, error)

	// SetLastActive updates the last-active timestamp for a container.
	SetLastActive(ctx context.Context, name string, t time.Time) error

	// Create initializes state tracking for a newly scaled-up container.
	Create(ctx context.Context, name string) error

	// Delete removes all tracked state for a container (called on scale-down).
	Delete(ctx context.Context, name string) error

	// ListAll returns state for all tracked containers.
	ListAll(ctx context.Context) (map[string]domain.ContainerState, error)

	// MarkMaterializing records that a template copy for a container is
	// in flight or expired past its bounded wait. Materializing clones
	// are adopted or cleanly deleted in later passes, never torn down as
	// "job complete"; a fresh mark (re-stamped while a class still needs
	// the clone) protects it from sibling classes sharing the prefix.
	MarkMaterializing(ctx context.Context, name string, t time.Time) error

	// GetMaterializing returns the time a container was marked
	// materializing. An error means the container carries no mark.
	GetMaterializing(ctx context.Context, name string) (time.Time, error)

	// ClearMaterializing removes the materializing mark (provisioning
	// finished).
	ClearMaterializing(ctx context.Context, name string) error
}
