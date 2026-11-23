package stack

import (
	"testing"

	"github.com/portainer/agent"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/edge"
	"github.com/portainer/portainer/api/filesystem"

	"github.com/stretchr/testify/assert"
)

func Test_getStackFileFolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		stack    *edgeStack
		expected string
	}{
		{
			name: "Default",
			stack: &edgeStack{
				StackPayload: edge.StackPayload{
					ID: 42,
				},
			},
			expected: filesystem.JoinPaths(agent.EdgeStackFilesPath, "42"),
		},
		{
			name: "RelativePath",
			stack: &edgeStack{
				StackPayload: edge.StackPayload{
					ID:                  7,
					FilesystemPath:      "/tmp/edge",
					SupportRelativePath: true,
				},
			},
			expected: filesystem.JoinPaths("/tmp/edge", agent.ComposePathPrefix, "7"),
		},
		{
			name: "EdgeUpdateID",
			stack: &edgeStack{
				StackPayload: edge.StackPayload{
					ID:           99,
					EdgeUpdateID: 123,
				},
			},
			expected: filesystem.JoinPaths(agent.UpdateEdgeStackFilesPath, "99"),
		},
		{
			name: "RelativePath+EdgeUpdateID",
			stack: &edgeStack{
				StackPayload: edge.StackPayload{
					ID:                  55,
					FilesystemPath:      "/data/stack",
					SupportRelativePath: true,
					EdgeUpdateID:        1,
				},
			},
			expected: filesystem.JoinPaths(agent.UpdateEdgeStackFilesPath, "55"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getStackFileFolder(tt.stack)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func Test_helmConfigForDeployer(t *testing.T) {
	t.Parallel()

	t.Run("a manifest stack has no Helm config, even with HELM_* env vars", func(t *testing.T) {
		t.Parallel()

		stack := &edgeStack{}
		stack.EnvVars = []portainer.Pair{{Name: "HELM_CHART_PATH", Value: "charts/app"}}

		assert.Nil(t, helmConfigForDeployer(stack))
	})

	t.Run("a Helm stack gets a copy of its Helm config", func(t *testing.T) {
		t.Parallel()

		stack := &edgeStack{}
		stack.HelmConfig = portainer.HelmConfig{ChartPath: "charts/app", Atomic: true}

		helmConfig := helmConfigForDeployer(stack)
		assert.Equal(t, stack.HelmConfig, *helmConfig)

		stack.HelmConfig.ChartPath = "charts/updated"
		assert.Equal(t, "charts/app", helmConfig.ChartPath)
	})
}
