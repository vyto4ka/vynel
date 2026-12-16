// Package vycheck runs the official vycheck diagnostic binary from GitHub Releases in a zero-trace
// temporary directory and returns its structured JSON report.
package vycheck

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CapVycheck is the node agent capability advertised by agents that support ACTION_VYCHECK_START
// and ACTION_VYCHECK_CANCEL.
const CapVycheck = "vycheck"

// Diagnostic modes supported by vycheck.
const (
	ModeMin  = "min"
	ModeMed  = "med"
	ModeFull = "full"
)

// IP address family filters.
const (
	FamilyBoth = "both"
	FamilyV4   = "v4"
	FamilyV6   = "v6"
)

// Run states reported by node agents and the panel batch coordinator.
const (
	StateQueued      = "queued"
	StateDownloading = "downloading"
	StateRunning     = "running"
	StateDone        = "done"
	StateError       = "error"
	StateCanceled    = "canceled"
	StateOffline     = "offline"
	StateUnsupported = "unsupported"
)

// MaxReportBytes caps the accepted JSON report size from a single vycheck run.
const MaxReportBytes = 4 << 20 // 4 MiB

// ErrAlreadyRunning is returned when a vycheck run is already active on the host.
var ErrAlreadyRunning = errors.New("vycheck is already running")

// TimeoutForMode returns the hard execution deadline for a vycheck mode.
// Real-world nodes on slow or congested links can take up to 10x longer than the nominal time
// (min ~90s, med ~4m, full ~6m), so the timeouts are set to 10x those baselines.
func TimeoutForMode(mode string) time.Duration {
	switch mode {
	case ModeMed:
		return 40 * time.Minute
	case ModeFull:
		return 60 * time.Minute
	default:
		return 15 * time.Minute
	}
}

// Request carries validated parameters for ACTION_VYCHECK_START.
type Request struct {
	RunID         string `json:"runId"`
	Mode          string `json:"mode"`
	Lang          string `json:"lang,omitempty"`
	Family        string `json:"family,omitempty"`
	ExpectCountry string `json:"expectCountry,omitempty"`
}

// CancelRequest carries parameters for ACTION_VYCHECK_CANCEL.
type CancelRequest struct {
	RunID string `json:"runId,omitempty"`
}

// Status is the live or final state of a single node's vycheck run.
type Status struct {
	RunID          string          `json:"runId"`
	State          string          `json:"state"`
	Stage          string          `json:"stage,omitempty"`
	StartedAt      int64           `json:"startedAt,omitempty"`
	FinishedAt     int64           `json:"finishedAt,omitempty"`
	VycheckVersion string          `json:"vycheckVersion,omitempty"`
	Error          string          `json:"error,omitempty"`
	Report         json.RawMessage `json:"report,omitempty"`
}

// IsActive reports whether a state means the check is still in flight.
func IsActive(state string) bool {
	return state == StateQueued || state == StateDownloading || state == StateRunning
}

// NormalizeRequest validates and fills default fields on a Request.
func NormalizeRequest(req Request) (Request, error) {
	req.RunID = strings.TrimSpace(req.RunID)
	if req.RunID == "" {
		return req, errors.New("runId is required")
	}
	if len(req.RunID) > 64 {
		return req, errors.New("runId is too long")
	}

	req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
	if req.Mode == "" {
		req.Mode = ModeMin
	}
	switch req.Mode {
	case ModeMin, ModeMed, ModeFull:
	default:
		return req, fmt.Errorf("unknown vycheck mode %q", req.Mode)
	}

	req.Lang = strings.ToLower(strings.TrimSpace(req.Lang))
	if req.Lang == "" {
		req.Lang = "ru"
	}
	switch req.Lang {
	case "ru", "en":
	default:
		req.Lang = "ru"
	}

	req.Family = strings.ToLower(strings.TrimSpace(req.Family))
	if req.Family == "" {
		req.Family = FamilyBoth
	}
	switch req.Family {
	case FamilyBoth, FamilyV4, FamilyV6:
	default:
		return req, fmt.Errorf("unknown IP family %q", req.Family)
	}

	req.ExpectCountry = normalizeCountry(req.ExpectCountry)
	return req, nil
}

func normalizeCountry(cc string) string {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	if len(cc) != 2 {
		return ""
	}
	if cc[0] < 'A' || cc[0] > 'Z' || cc[1] < 'A' || cc[1] > 'Z' {
		return ""
	}
	return cc
}
