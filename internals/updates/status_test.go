package updates

import (
	"archive/tar"
	"bytes"
	"testing"

	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func statusArchive(t *testing.T, content string) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "status.json", Mode: 0o600, Size: int64(len(content))}))
	_, err := tw.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, tw.Close())

	return &buf
}

func TestReadStatusArchive(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		expected *UpdaterStatus
		wantErr  bool
	}{
		{
			name:     "valid status",
			content:  `{"scheduleId":"12","phase":"failed","error":"boom","updatedAt":1700000000}`,
			expected: &UpdaterStatus{ScheduleID: "12", Phase: portainer.UpdaterPhaseFailed, Error: "boom", UpdatedAt: 1700000000},
		},
		{
			name:    "malformed status",
			content: `{"scheduleId":`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status, err := readStatusArchive(statusArchive(t, tt.content))
			if tt.wantErr {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expected, status)
		})
	}
}

func TestReadStatusArchive_EmptyArchive(t *testing.T) {
	t.Parallel()

	_, err := readStatusArchive(&bytes.Buffer{})
	require.Error(t, err)
}

func TestLatestStatus(t *testing.T) {
	t.Parallel()

	started := &UpdaterStatus{ScheduleID: "5", Phase: portainer.UpdaterPhaseStarted, UpdatedAt: 10}
	pulling := &UpdaterStatus{ScheduleID: "5", Phase: portainer.UpdaterPhasePulling, UpdatedAt: 20}
	inProgress := &UpdaterStatus{ScheduleID: "5", Phase: portainer.UpdaterPhaseAlreadyInProgress, UpdatedAt: 30}
	otherUpdate := &UpdaterStatus{ScheduleID: "6", Phase: portainer.UpdaterPhaseSucceeded, UpdatedAt: 40}

	tests := []struct {
		name     string
		statuses []*UpdaterStatus
		expected *UpdaterStatus
	}{
		{name: "no statuses", expected: nil},
		{name: "other update only", statuses: []*UpdaterStatus{otherUpdate}, expected: nil},
		{name: "most recent wins", statuses: []*UpdaterStatus{pulling, started}, expected: pulling},
		{name: "working updater beats one that stepped aside", statuses: []*UpdaterStatus{inProgress, started}, expected: started},
		{name: "stepped aside updater is used when alone", statuses: []*UpdaterStatus{inProgress, otherUpdate}, expected: inProgress},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.expected, latestStatus(tt.statuses, 5))
		})
	}
}

func TestUpdaterStatus_Terminal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		phase    portainer.UpdaterPhase
		expected bool
	}{
		{portainer.UpdaterPhaseStarted, false},
		{portainer.UpdaterPhasePulling, false},
		{portainer.UpdaterPhaseSucceeded, true},
		{portainer.UpdaterPhaseFailed, true},
		{portainer.UpdaterPhaseAlreadyInProgress, true},
	}

	for _, tt := range tests {
		t.Run(string(tt.phase), func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tt.expected, (&UpdaterStatus{Phase: tt.phase}).Terminal())
		})
	}
}

func TestUpdaterStatus_ErrorMessage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		status   UpdaterStatus
		expected string
	}{
		{name: "a failure keeps its reason", status: UpdaterStatus{Phase: portainer.UpdaterPhaseFailed, Error: "pull failed"}, expected: "pull failed"},
		{name: "a failure without a reason gets a default", status: UpdaterStatus{Phase: portainer.UpdaterPhaseFailed}, expected: unknownFailureMessage},
		{name: "progress has no error", status: UpdaterStatus{Phase: portainer.UpdaterPhasePulling}, expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.expected, tt.status.ErrorMessage())
		})
	}
}
