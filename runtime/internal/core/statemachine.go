package core

import (
	"errors"
	"fmt"
	"strings"
)

// TurnStatus enumerates the 7 states of the centralized Turn FSM.
type TurnStatus string

const (
	TurnQueued    TurnStatus = "QUEUED"
	TurnRunning   TurnStatus = "RUNNING"
	TurnWaiting   TurnStatus = "WAITING"
	TurnPaused    TurnStatus = "PAUSED"
	TurnSucceeded TurnStatus = "SUCCEEDED"
	TurnFailed    TurnStatus = "FAILED"
	TurnCancelled TurnStatus = "CANCELLED"
)

// IsTerminal reports whether the turn status is final.
func (s TurnStatus) IsTerminal() bool {
	return s == TurnSucceeded || s == TurnFailed || s == TurnCancelled
}

// SettlementCode enumerates structured turn terminal outcomes for honest client rendering.
type SettlementCode string

const (
	SettlementTerminateSuccess    SettlementCode = "terminate_success"
	SettlementTurnLimit           SettlementCode = "turn_limit"
	SettlementEpisodeTimeout      SettlementCode = "episode_timeout"
	SettlementModelTransportError SettlementCode = "model_transport_error"
	SettlementReviewDenied        SettlementCode = "review_denied"
	SettlementUserDenied          SettlementCode = "user_denied"
	SettlementCancelled           SettlementCode = "cancelled"
	SettlementStalled             SettlementCode = "stalled"
)

// ClassifySettlementCode maps a terminal failure reason and optional legacy code to a structured SettlementCode.
func ClassifySettlementCode(reason, code string) SettlementCode {
	if strings.EqualFold(strings.TrimSpace(code), "stalled") {
		return SettlementStalled
	}
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case strings.Contains(lower, "stalled"):
		return SettlementStalled
	case strings.Contains(lower, "max steps"), strings.Contains(lower, "turn_limit"), strings.Contains(lower, "budget"):
		return SettlementTurnLimit
	case strings.Contains(lower, "timeout"), strings.Contains(lower, "deadline exceeded"):
		return SettlementEpisodeTimeout
	case strings.Contains(lower, "user_denied"), strings.Contains(lower, "approval_rejected"), strings.Contains(lower, "rejected by user"):
		return SettlementUserDenied
	case strings.Contains(lower, "unverified"), strings.Contains(lower, "review_denied"), strings.Contains(lower, "policy_denied"):
		return SettlementReviewDenied
	case strings.Contains(lower, "cancel"):
		return SettlementCancelled
	default:
		return SettlementModelTransportError
	}
}

// TurnCmdKind enumerates commands/events that drive Turn transitions.
type TurnCmdKind string

const (
	CmdClaim        TurnCmdKind = "CLAIM"
	CmdParkWaiting  TurnCmdKind = "PARK_WAITING"
	CmdWakeWaiting  TurnCmdKind = "WAKE_WAITING"
	CmdPause        TurnCmdKind = "PAUSE"
	CmdResume       TurnCmdKind = "RESUME"
	CmdComplete     TurnCmdKind = "COMPLETE"
	CmdFail         TurnCmdKind = "FAIL"
	CmdCancel       TurnCmdKind = "CANCEL"
	CmdBackoffRetry TurnCmdKind = "BACKOFF_RETRY"
	CmdMarkUnknown  TurnCmdKind = "MARK_UNKNOWN"
	CmdStalled      TurnCmdKind = "STALLED"
)

// TurnState captures the minimal state snapshot required by the pure Transition function.
type TurnState struct {
	Status          TurnStatus
	Revision        int64
	Serial          int64
	BlockedUnknown  bool
	HasPendingSteer bool
	HasUnsettledUnk bool
	Failures        int
	MaxRetries      int
}

// TurnCmd carries inputs for a Turn state transition.
type TurnCmd struct {
	Kind             TurnCmdKind
	ExpectedRevision int64 // required when Kind == CmdResume
	ResumeToWaiting  bool  // true when resuming a paused turn that still has pending waits
	Reason           string
}

// TransitionEffect describes side effects the caller must commit in the same PG transaction.
type TransitionEffect string

const (
	EffectIncrementRevision  TransitionEffect = "INCREMENT_REVISION"
	EffectIncrementSerial    TransitionEffect = "INCREMENT_SERIAL"
	EffectCancelInteractions TransitionEffect = "CANCEL_INTERACTIONS"
	EffectKeepUnknownLock    TransitionEffect = "KEEP_UNKNOWN_LOCK"
	EffectClearUnknownLock   TransitionEffect = "CLEAR_UNKNOWN_LOCK"
	EffectReleaseLease       TransitionEffect = "RELEASE_LEASE"
	EffectScheduleRetry      TransitionEffect = "SCHEDULE_RETRY"
	EffectEmitTerminalEvent  TransitionEffect = "EMIT_TERMINAL_EVENT"
)

var (
	ErrInvalidTransition = errors.New("invalid turn transition")
	ErrRevisionMismatch  = errors.New("turn revision mismatch")
	ErrBlockedByUnknown  = errors.New("thread blocked by unsettled UNKNOWN step")
	ErrUnconsumedSteer   = errors.New("cannot succeed turn with unconsumed STEER")
	ErrTerminalConflict  = errors.New("turn already in terminal state")
)

// Transition is the pure centralized 7-state Turn FSM per spec/01-domain-lifecycle.md §2.
func Transition(st TurnState, cmd TurnCmd) (TurnStatus, []TransitionEffect, error) {
	if st.Status.IsTerminal() {
		// Terminal states reject all commands except idempotent CANCEL.
		if cmd.Kind == CmdCancel && st.Status == TurnCancelled {
			return TurnCancelled, nil, nil
		}
		return st.Status, nil, fmt.Errorf("%w: %s cannot accept %s", ErrTerminalConflict, st.Status, cmd.Kind)
	}

	switch st.Status {
	case TurnQueued:
		switch cmd.Kind {
		case CmdClaim:
			if st.BlockedUnknown || st.HasUnsettledUnk {
				return st.Status, nil, ErrBlockedByUnknown
			}
			return TurnRunning, []TransitionEffect{EffectIncrementRevision}, nil
		case CmdCancel:
			return TurnCancelled, []TransitionEffect{
				EffectIncrementRevision, EffectIncrementSerial, EffectCancelInteractions, EffectEmitTerminalEvent,
			}, nil
		default:
			return st.Status, nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, st.Status, cmd.Kind)
		}

	case TurnRunning:
		switch cmd.Kind {
		case CmdParkWaiting:
			return TurnWaiting, []TransitionEffect{EffectIncrementRevision, EffectReleaseLease}, nil
		case CmdMarkUnknown:
			return TurnWaiting, []TransitionEffect{EffectIncrementRevision, EffectKeepUnknownLock, EffectReleaseLease}, nil
		case CmdBackoffRetry:
			maxR := st.MaxRetries
			if maxR <= 0 {
				maxR = 3
			}
			if st.Failures+1 >= maxR {
				return TurnFailed, []TransitionEffect{
					EffectIncrementRevision, EffectCancelInteractions, EffectReleaseLease, EffectEmitTerminalEvent,
				}, nil
			}
			return TurnWaiting, []TransitionEffect{EffectIncrementRevision, EffectScheduleRetry, EffectReleaseLease}, nil
		case CmdPause:
			return TurnPaused, []TransitionEffect{EffectIncrementRevision, EffectReleaseLease}, nil
		case CmdComplete:
			if st.HasPendingSteer {
				return st.Status, nil, ErrUnconsumedSteer
			}
			return TurnSucceeded, []TransitionEffect{EffectIncrementRevision, EffectEmitTerminalEvent}, nil
		case CmdFail, CmdStalled:
			return TurnFailed, []TransitionEffect{
				EffectIncrementRevision, EffectCancelInteractions, EffectEmitTerminalEvent,
			}, nil
		case CmdCancel:
			effects := []TransitionEffect{
				EffectIncrementRevision, EffectIncrementSerial, EffectCancelInteractions, EffectEmitTerminalEvent,
			}
			if st.HasUnsettledUnk || st.BlockedUnknown {
				effects = append(effects, EffectKeepUnknownLock)
			}
			return TurnCancelled, effects, nil
		default:
			return st.Status, nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, st.Status, cmd.Kind)
		}

	case TurnWaiting:
		switch cmd.Kind {
		case CmdWakeWaiting:
			if st.BlockedUnknown || st.HasUnsettledUnk {
				return st.Status, nil, ErrBlockedByUnknown
			}
			return TurnRunning, []TransitionEffect{EffectIncrementRevision}, nil
		case CmdPause:
			return TurnPaused, []TransitionEffect{EffectIncrementRevision}, nil
		case CmdCancel:
			effects := []TransitionEffect{
				EffectIncrementRevision, EffectIncrementSerial, EffectCancelInteractions, EffectEmitTerminalEvent,
			}
			if st.HasUnsettledUnk || st.BlockedUnknown {
				effects = append(effects, EffectKeepUnknownLock)
			}
			return TurnCancelled, effects, nil
		case CmdFail:
			return TurnFailed, []TransitionEffect{
				EffectIncrementRevision, EffectCancelInteractions, EffectEmitTerminalEvent,
			}, nil
		default:
			return st.Status, nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, st.Status, cmd.Kind)
		}

	case TurnPaused:
		switch cmd.Kind {
		case CmdResume:
			if cmd.ExpectedRevision != st.Revision {
				return st.Status, nil, fmt.Errorf("%w: expected=%d current=%d", ErrRevisionMismatch, cmd.ExpectedRevision, st.Revision)
			}
			if cmd.ResumeToWaiting || st.BlockedUnknown || st.HasUnsettledUnk {
				return TurnWaiting, []TransitionEffect{EffectIncrementRevision}, nil
			}
			return TurnRunning, []TransitionEffect{EffectIncrementRevision}, nil
		case CmdCancel:
			effects := []TransitionEffect{
				EffectIncrementRevision, EffectIncrementSerial, EffectCancelInteractions, EffectEmitTerminalEvent,
			}
			if st.HasUnsettledUnk || st.BlockedUnknown {
				effects = append(effects, EffectKeepUnknownLock)
			}
			return TurnCancelled, effects, nil
		default:
			return st.Status, nil, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, st.Status, cmd.Kind)
		}

	default:
		return st.Status, nil, fmt.Errorf("%w: unknown status %s", ErrInvalidTransition, st.Status)
	}
}
