package stack

import (
	"context"
	"errors"
	"testing"

	"github.com/portainer/agent/edge/client"
	"github.com/portainer/agent/internals/updates"
	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

type fakeStatusSource struct {
	status *updates.UpdaterStatus
	err    error
	// refresh advances the status time on every read, like an updater that is still working
	refresh bool
}

func (f *fakeStatusSource) Read(_ context.Context, _ int) (*updates.UpdaterStatus, error) {
	if f.refresh && f.status != nil {
		f.status.UpdatedAt++
	}

	return f.status, f.err
}

type sentPhase struct {
	stackID int
	status  portainer.EdgeStackStatusType
	phase   portainer.UpdaterPhase
	err     string
}

type phaseRecordingClient struct {
	client.PortainerClient
	sent []sentPhase
}

func (c *phaseRecordingClient) SetEdgeStackUpdaterPhase(edgeStackID, _ int, edgeStackStatus portainer.EdgeStackStatusType, phase portainer.UpdaterPhase, errMessage string) error {
	c.sent = append(c.sent, sentPhase{stackID: edgeStackID, status: edgeStackStatus, phase: phase, err: errMessage})

	return nil
}

func TestStackManager_relayUpdaterProgress(t *testing.T) {
	t.Parallel()

	const stackID, updateID = 7, 3

	tests := []struct {
		name         string
		source       *fakeStatusSource
		edgeUpdateID int
		polls        int
		expected     []sentPhase
	}{
		{
			name:         "a refreshed progress phase is resent as a heartbeat",
			source:       &fakeStatusSource{status: &updates.UpdaterStatus{ScheduleID: "3", Phase: portainer.UpdaterPhasePulling}, refresh: true},
			edgeUpdateID: updateID,
			polls:        2,
			expected: []sentPhase{
				{stackID: stackID, status: portainer.EdgeStackStatusRunning, phase: portainer.UpdaterPhasePulling},
				{stackID: stackID, status: portainer.EdgeStackStatusRunning, phase: portainer.UpdaterPhasePulling},
			},
		},
		{
			name:         "a stale progress phase is not resent, so a stopped updater goes silent",
			source:       &fakeStatusSource{status: &updates.UpdaterStatus{ScheduleID: "3", Phase: portainer.UpdaterPhasePulling, UpdatedAt: 100}},
			edgeUpdateID: updateID,
			polls:        3,
			expected: []sentPhase{
				{stackID: stackID, status: portainer.EdgeStackStatusRunning, phase: portainer.UpdaterPhasePulling},
			},
		},
		{
			name:         "terminal phase is sent once",
			source:       &fakeStatusSource{status: &updates.UpdaterStatus{ScheduleID: "3", Phase: portainer.UpdaterPhaseFailed, Error: "pull failed"}},
			edgeUpdateID: updateID,
			polls:        3,
			expected: []sentPhase{
				{stackID: stackID, status: portainer.EdgeStackStatusError, phase: portainer.UpdaterPhaseFailed, err: "pull failed"},
			},
		},
		{
			name:         "missing status sends nothing",
			source:       &fakeStatusSource{err: updates.ErrUpdaterStatusNotFound},
			edgeUpdateID: updateID,
			polls:        1,
		},
		{
			name:         "unreadable status sends nothing",
			source:       &fakeStatusSource{err: errors.New("malformed")},
			edgeUpdateID: updateID,
			polls:        1,
		},
		{
			name:     "regular stack is not polled",
			source:   &fakeStatusSource{status: &updates.UpdaterStatus{ScheduleID: "3", Phase: portainer.UpdaterPhaseStarted}},
			polls:    1,
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cli := &phaseRecordingClient{}
			manager := NewStackManager(cli, nil, "edge_id", nil)
			manager.updaterStatus = tt.source
			manager.stacks[stackID] = &edgeStack{}
			manager.stacks[stackID].ID = stackID
			manager.stacks[stackID].EdgeUpdateID = tt.edgeUpdateID

			for range tt.polls {
				manager.relayUpdaterProgress(t.Context())
			}

			require.Equal(t, tt.expected, cli.sent)
		})
	}
}

func TestStackManager_relayUpdaterProgress_NoSource(t *testing.T) {
	t.Parallel()

	cli := &phaseRecordingClient{}
	manager := NewStackManager(cli, nil, "edge_id", nil)
	manager.stacks[1] = &edgeStack{}
	manager.stacks[1].EdgeUpdateID = 1

	manager.relayUpdaterProgress(t.Context())

	require.Empty(t, cli.sent)
}

func TestStackManager_RelayUpdaterStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		updateID  int
		expected  []sentPhase
		delivered bool
	}{
		{
			name:      "matching update stack receives the status",
			updateID:  3,
			expected:  []sentPhase{{stackID: 7, status: portainer.EdgeStackStatusRunning, phase: portainer.UpdaterPhaseSucceeded}},
			delivered: true,
		},
		{
			name:     "an update whose stack isn't loaded yet isn't delivered",
			updateID: 4,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cli := &phaseRecordingClient{}
			manager := NewStackManager(cli, nil, "edge_id", nil)
			manager.stacks[7] = &edgeStack{}
			manager.stacks[7].ID = 7
			manager.stacks[7].EdgeUpdateID = 3

			delivered := manager.RelayUpdaterStatus(tt.updateID, &updates.UpdaterStatus{ScheduleID: "3", Phase: portainer.UpdaterPhaseSucceeded})

			require.Equal(t, tt.expected, cli.sent)
			require.Equal(t, tt.delivered, delivered)
		})
	}
}

type countingCleaner struct {
	updateID int
	calls    *int
}

func (c countingCleaner) Clean(context.Context) error {
	*c.calls++

	return nil
}

func (c countingCleaner) UpdateID() int { return c.updateID }

func TestStackManager_relayUpdaterProgress_RemovesFailedUpdater(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		phase         portainer.UpdaterPhase
		polls         int
		expectCleaned int
	}{
		{name: "a relayed failure removes the updater once", phase: portainer.UpdaterPhaseFailed, polls: 3, expectCleaned: 1},
		{name: "progress leaves the updater running", phase: portainer.UpdaterPhasePulling, polls: 2},
		{name: "success is left to the new agent", phase: portainer.UpdaterPhaseSucceeded, polls: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cleaned := 0
			manager := NewStackManager(&phaseRecordingClient{}, nil, "edge_id", nil)
			manager.updaterStatus = &fakeStatusSource{status: &updates.UpdaterStatus{ScheduleID: "3", Phase: tt.phase, UpdatedAt: 1}}
			manager.newUpdaterCleaner = func(updateID int) updates.GhostUpdaterCleaner {
				return countingCleaner{updateID: updateID, calls: &cleaned}
			}
			manager.stacks[7] = &edgeStack{}
			manager.stacks[7].ID = 7
			manager.stacks[7].EdgeUpdateID = 3

			for range tt.polls {
				manager.relayUpdaterProgress(t.Context())
			}

			require.Equal(t, tt.expectCleaned, cleaned)
		})
	}
}

func TestStackManager_updaterReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		source   *fakeStatusSource
		expected string
	}{
		{name: "a failure gives its reason", source: &fakeStatusSource{status: &updates.UpdaterStatus{Phase: portainer.UpdaterPhaseFailed, Error: "pull failed"}}, expected: "pull failed"},
		{name: "an updater stopped mid-pull says so", source: &fakeStatusSource{status: &updates.UpdaterStatus{Phase: portainer.UpdaterPhasePulling}}, expected: updaterStoppedReason},
		{name: "a finished updater gives no reason", source: &fakeStatusSource{status: &updates.UpdaterStatus{Phase: portainer.UpdaterPhaseSucceeded}}},
		{name: "a missing status gives no reason", source: &fakeStatusSource{err: updates.ErrUpdaterStatusNotFound}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			manager := NewStackManager(&phaseRecordingClient{}, nil, "edge_id", nil)
			manager.updaterStatus = tt.source

			require.Equal(t, tt.expected, manager.updaterReason(t.Context(), 3))
		})
	}
}

func TestStackManager_removeExitedUpdater(t *testing.T) {
	t.Parallel()

	cleaned := 0
	manager := NewStackManager(&phaseRecordingClient{}, nil, "edge_id", nil)
	manager.newUpdaterCleaner = func(updateID int) updates.GhostUpdaterCleaner {
		return countingCleaner{updateID: updateID, calls: &cleaned}
	}

	manager.removeExitedUpdater(t.Context(), 3)
	require.Equal(t, 1, cleaned)

	manager.newUpdaterCleaner = nil
	manager.removeExitedUpdater(t.Context(), 3)
	require.Equal(t, 1, cleaned, "nothing to clean without a Docker engine")
}
