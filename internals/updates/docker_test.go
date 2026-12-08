package updates

import (
	"context"
	"errors"
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/system"
	"github.com/stretchr/testify/require"
)

type fakeSwarmClient struct {
	node     swarm.Info
	services []swarm.Service
	tasks    map[string][]swarm.Task
	listErr  error
	removed  []string
	filters  []string
}

func (f *fakeSwarmClient) Info(context.Context) (system.Info, error) {
	return system.Info{Swarm: f.node}, nil
}

func (f *fakeSwarmClient) ServiceList(_ context.Context, options types.ServiceListOptions) ([]swarm.Service, error) {
	f.filters = append(f.filters, options.Filters.Get("label")...)

	return f.services, f.listErr
}

func (f *fakeSwarmClient) TaskList(_ context.Context, options types.TaskListOptions) ([]swarm.Task, error) {
	return f.tasks[options.Filters.Get("service")[0]], nil
}

func (f *fakeSwarmClient) ServiceRemove(_ context.Context, serviceID string) error {
	f.removed = append(f.removed, serviceID)

	return nil
}

func task(state swarm.TaskState) swarm.Task {
	return swarm.Task{Status: swarm.TaskStatus{State: state}}
}

func TestRemoveSwarmUpdater(t *testing.T) {
	t.Parallel()

	manager := swarm.Info{LocalNodeState: swarm.LocalNodeStateActive, ControlAvailable: true}
	updater := []swarm.Service{{ID: "updater"}}

	tests := []struct {
		name          string
		client        *fakeSwarmClient
		expectRemoved []string
		expectRunning bool
		wantErr       bool
	}{
		{
			name:   "a standalone engine has no updater service",
			client: &fakeSwarmClient{services: updater},
		},
		{
			name:   "a worker can't remove services",
			client: &fakeSwarmClient{node: swarm.Info{LocalNodeState: swarm.LocalNodeStateActive}, services: updater},
		},
		{
			name:          "a finished updater service is removed",
			client:        &fakeSwarmClient{node: manager, services: updater, tasks: map[string][]swarm.Task{"updater": {task(swarm.TaskStateComplete)}}},
			expectRemoved: []string{"updater"},
		},
		{
			name:          "a failed updater service is removed",
			client:        &fakeSwarmClient{node: manager, services: updater, tasks: map[string][]swarm.Task{"updater": {task(swarm.TaskStateFailed)}}},
			expectRemoved: []string{"updater"},
		},
		{
			name:          "a running updater service is left to finish",
			client:        &fakeSwarmClient{node: manager, services: updater, tasks: map[string][]swarm.Task{"updater": {task(swarm.TaskStateComplete), task(swarm.TaskStateRunning)}}},
			expectRunning: true,
		},
		{
			name:    "listing the services fails",
			client:  &fakeSwarmClient{node: manager, listErr: errors.New("daemon unavailable")},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			running, err := removeSwarmUpdater(t.Context(), tt.client, 28)
			if tt.wantErr {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expectRunning, running)
			require.Equal(t, tt.expectRemoved, tt.client.removed)
		})
	}
}

func TestRemoveSwarmUpdater_OnlyTouchesThisUpdate(t *testing.T) {
	t.Parallel()

	client := &fakeSwarmClient{node: swarm.Info{LocalNodeState: swarm.LocalNodeStateActive, ControlAvailable: true}}

	_, err := removeSwarmUpdater(t.Context(), client, 28)
	require.NoError(t, err)
	require.Equal(t, []string{"com.docker.stack.namespace=edge_edge-update-schedule-28"}, client.filters)
}
