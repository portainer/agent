package updates

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	portainer "github.com/portainer/portainer/api"
)

// ErrUpdaterStatusNotFound means no updater status could be found for the update,
// either because there is no updater container or because it does not write one
var ErrUpdaterStatusNotFound = errors.New("updater status not found")

// UpdaterStatus is the progress the updater writes to a file inside its own container
type UpdaterStatus struct {
	ScheduleID string                 `json:"scheduleId"`
	Phase      portainer.UpdaterPhase `json:"phase"`
	Error      string                 `json:"error,omitempty"`
	UpdatedAt  int64                  `json:"updatedAt"`
}

// UpdaterStatusSource reads the status written by the updater of an update
type UpdaterStatusSource interface {
	// Read returns ErrUpdaterStatusNotFound when there is no status for updateID
	Read(ctx context.Context, updateID int) (*UpdaterStatus, error)
}

// Terminal reports whether the updater has stopped working on the update
func (s *UpdaterStatus) Terminal() bool {
	switch s.Phase {
	case portainer.UpdaterPhaseSucceeded, portainer.UpdaterPhaseFailed, portainer.UpdaterPhaseAlreadyInProgress:
		return true
	}

	return false
}

// LastUpdate returns when the updater last wrote its status
func (s *UpdaterStatus) LastUpdate() time.Time {
	return time.Unix(s.UpdatedAt, 0)
}

// EdgeStackStatus returns the edge stack status type to report alongside the phase
func (s *UpdaterStatus) EdgeStackStatus() portainer.EdgeStackStatusType {
	if s.Phase == portainer.UpdaterPhaseFailed {
		return portainer.EdgeStackStatusError
	}

	return portainer.EdgeStackStatusRunning
}

// unknownFailureMessage is sent when the updater reports a failure without a reason, because the server rejects
// an error status with an empty message
const unknownFailureMessage = "the updater failed without reporting a reason"

// ErrorMessage returns the error to send with the status, never empty for a failure
func (s *UpdaterStatus) ErrorMessage() string {
	if s.Phase == portainer.UpdaterPhaseFailed && s.Error == "" {
		return unknownFailureMessage
	}

	return s.Error
}

func (s *UpdaterStatus) belongsTo(updateID int) bool {
	return s.ScheduleID == strconv.Itoa(updateID)
}

// readStatusArchive parses the status file out of the tar stream returned by a container copy
func readStatusArchive(r io.Reader) (*UpdaterStatus, error) {
	tr := tar.NewReader(r)
	if _, err := tr.Next(); err != nil {
		return nil, fmt.Errorf("failed to read the updater status archive: %w", err)
	}

	var status UpdaterStatus
	if err := json.NewDecoder(tr).Decode(&status); err != nil {
		return nil, fmt.Errorf("failed to parse the updater status: %w", err)
	}

	return &status, nil
}

// latestStatus picks the status for updateID, preferring the updater doing the work
// over one that stepped aside because the update was already in progress
func latestStatus(statuses []*UpdaterStatus, updateID int) *UpdaterStatus {
	var latest *UpdaterStatus
	for _, s := range statuses {
		if !s.belongsTo(updateID) {
			continue
		}

		if latest == nil || rank(s) > rank(latest) || (rank(s) == rank(latest) && s.UpdatedAt > latest.UpdatedAt) {
			latest = s
		}
	}

	return latest
}

func rank(s *UpdaterStatus) int {
	if s.Phase == portainer.UpdaterPhaseAlreadyInProgress {
		return 0
	}

	return 1
}
