package core

import (
	"errors"
	"fmt"
)

// LifecycleStatus implements the 5-state safe Bot/Thread teardown FSM (spec/01-domain-lifecycle.md §3).
type LifecycleStatus string

const (
	LifecycleActive             LifecycleStatus = "ACTIVE"
	LifecycleRemoving           LifecycleStatus = "REMOVING"
	LifecycleQuarantinedUnknown LifecycleStatus = "QUARANTINED_UNKNOWN"
	LifecycleArchiving          LifecycleStatus = "ARCHIVING"
	LifecycleRemoved            LifecycleStatus = "REMOVED"
)

type LifecycleEvent string

const (
	EvBeginRemove     LifecycleEvent = "BEGIN_REMOVE"
	EvEvaluateUnknown LifecycleEvent = "EVALUATE_UNKNOWN"
	EvUnknownCleared  LifecycleEvent = "UNKNOWN_CLEARED"
	EvArchiveComplete LifecycleEvent = "ARCHIVE_COMPLETE"
)

var ErrInvalidLifecycleTransition = errors.New("invalid lifecycle transition")

// TransitionLifecycle advances the 5-state safe teardown machine.
// When hasUnsettledUnknown is true on REMOVING -> EvEvaluateUnknown, the entity
// moves into QUARANTINED_UNKNOWN so its container/worktree and 24h QueryStep index
// remain frozen until reconciled.
func TransitionLifecycle(cur LifecycleStatus, ev LifecycleEvent, hasUnsettledUnknown bool) (LifecycleStatus, error) {
	switch cur {
	case LifecycleActive:
		if ev == EvBeginRemove {
			return LifecycleRemoving, nil
		}
	case LifecycleRemoving:
		if ev == EvEvaluateUnknown {
			if hasUnsettledUnknown {
				return LifecycleQuarantinedUnknown, nil
			}
			return LifecycleArchiving, nil
		}
	case LifecycleQuarantinedUnknown:
		if ev == EvUnknownCleared && !hasUnsettledUnknown {
			return LifecycleArchiving, nil
		}
	case LifecycleArchiving:
		if ev == EvArchiveComplete {
			return LifecycleRemoved, nil
		}
	case LifecycleRemoved:
		if ev == EvBeginRemove || ev == EvArchiveComplete {
			return LifecycleRemoved, nil // idempotent tombstone
		}
	}
	return cur, fmt.Errorf("%w: %s cannot handle %s (unknown=%v)", ErrInvalidLifecycleTransition, cur, ev, hasUnsettledUnknown)
}
