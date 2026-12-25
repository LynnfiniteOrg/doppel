package engine

import (
	"errors"
	"fmt"
)

type ErrorCode string

const (
	ErrUsage                  ErrorCode = "usage"
	ErrConfigNotFound         ErrorCode = "config_not_found"
	ErrConfigInvalid          ErrorCode = "config_invalid"
	ErrInvalidName            ErrorCode = "invalid_name"
	ErrSnapshotExists         ErrorCode = "snapshot_exists"
	ErrSnapshotNotFound       ErrorCode = "snapshot_not_found"
	ErrSnapshotBusy           ErrorCode = "snapshot_busy"
	ErrSnapshotChanged        ErrorCode = "snapshot_changed"
	ErrSnapshotRecoveryFailed ErrorCode = "snapshot_recovery_failed"
	ErrSnapshotStale          ErrorCode = "snapshot_stale"
	ErrConcurrencyBusy        ErrorCode = "concurrency_busy"
	ErrForkExists             ErrorCode = "fork_exists"
	ErrForkNotFound           ErrorCode = "fork_not_found"
	ErrForkBusy               ErrorCode = "fork_busy"
	ErrForkFilesLeft          ErrorCode = "fork_files_left"
	ErrForkNotRun             ErrorCode = "fork_not_run"
	ErrRunUnreadable          ErrorCode = "run_unreadable"
	ErrStateMismatch          ErrorCode = "state_mismatch"
	ErrStateMissing           ErrorCode = "state_missing"
	ErrScenarioRequired       ErrorCode = "scenario_required"
	ErrScenarioNotFound       ErrorCode = "scenario_not_found"
	ErrScenarioInvalid        ErrorCode = "scenario_invalid"
	ErrScenarioTimeout        ErrorCode = "scenario_timeout"
	ErrScenarioFailed         ErrorCode = "scenario_failed"
	ErrControlFailed          ErrorCode = "control_failed"
	ErrScenarioExportFailed   ErrorCode = "scenario_export_failed"
	ErrSetupFailed            ErrorCode = "setup_failed"
	ErrSeedFailed             ErrorCode = "seed_failed"
	ErrOutsideLink            ErrorCode = "outside_link"
	ErrRunSetupFailed         ErrorCode = "run_setup_failed"
	ErrAppExited              ErrorCode = "app_exited"
	ErrAppNotReady            ErrorCode = "app_not_ready"
	ErrAppPortTaken           ErrorCode = "app_port_taken"
	ErrAppRequiresIsolation   ErrorCode = "app_requires_isolation"
	ErrRuntimeUnavailable     ErrorCode = "runtime_unavailable"
	ErrExpectNotFound         ErrorCode = "expect_not_found"
	ErrExpectInvalid          ErrorCode = "expect_invalid"
	ErrInitExists             ErrorCode = "init_exists"
	ErrUnknown                ErrorCode = "error"
)

type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
}

func (e *Error) Error() string { return e.Message }

func errorf(code ErrorCode, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func hasCode(err error, code ErrorCode) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
