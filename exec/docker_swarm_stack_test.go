package exec

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/portainer/agent/deployer"
	"github.com/portainer/portainer/api/filesystem"
	libstack "github.com/portainer/portainer/pkg/libstack"
	libswarm "github.com/portainer/portainer/pkg/libstack/swarm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ensureIntegrationTest(t *testing.T) {
	if _, ok := os.LookupEnv("INTEGRATION_TEST"); !ok {
		t.Skip("skip an integration test")
	}
}

/*

1. starting = docker compose file that runs several services, one of them should be with status starting
2. running = docker compose file that runs successfully and returns status running
3. removing = run docker compose config, remove the stack, and return removing status
4. failed = run a valid docker compose file, but one of the services should fail to start (so "docker compose up" should run successfully, but one of the services should do something like `CMD ["exit", "1"]
5. removed = remove a compose stack and return status removed

*/

func TestComposeProjectStatus(t *testing.T) {
	t.Parallel()
	ensureIntegrationTest(t)

	testCases := []struct {
		TestName              string
		FileContent           string
		ExpectedStatus        libstack.Status
		ExpectedStatusMessage bool
	}{
		{
			TestName: "running",
			FileContent: `version: '3'
services:
  web:
    image: nginx:latest`,
			ExpectedStatus: libstack.StatusRunning,
		},
	}

	w := NewDockerSwarmStackService()
	dir := t.TempDir()

	for _, testCase := range testCases {
		t.Run(testCase.TestName, func(t *testing.T) {
			projectName := testCase.TestName

			composeFileName := fmt.Sprintf("docker-compose-%s.yml", projectName)
			composeFilePath := filesystem.JoinPaths(dir, composeFileName)
			f, _ := os.Create(composeFilePath)
			_, err := f.WriteString(testCase.FileContent)
			if err != nil {
				t.Fatalf("[test: %s] Failed to write compose file: %v", testCase.TestName, err)
			}

			err = w.Deploy(t.Context(), projectName, []string{composeFilePath}, deployer.DeployOptions{})
			if err != nil {
				t.Fatalf("[test: %s] [path: %s] Failed to deploy compose file: %v", testCase.TestName, composeFilePath, err)
			}

			status, statusMessage, err := waitForStatus(w, t.Context(), projectName, libstack.StatusRunning)
			if err != nil {
				t.Fatalf("[test: %s] Failed to get compose project status: %v", testCase.TestName, err)
			}

			if status != testCase.ExpectedStatus {
				t.Fatalf("[test: %s] Expected status: %s, got: %s", testCase.TestName, testCase.ExpectedStatus, status)
			}

			if testCase.ExpectedStatusMessage && statusMessage == "" {
				t.Fatalf("[test: %s] Expected status message but got empty", testCase.TestName)
			}

			err = w.Remove(t.Context(), projectName, nil, deployer.RemoveOptions{})
			if err != nil {
				t.Fatalf("[test: %s] Failed to remove compose project: %v", testCase.TestName, err)
			}

			status, statusMessage, err = waitForStatus(w, t.Context(), projectName, libstack.StatusRemoved)
			if err != nil {
				t.Fatalf("[test: %s] Failed to get compose project status: %v", testCase.TestName, err)
			}

			if status != libstack.StatusRemoved {
				t.Fatalf("[test: %s] Expected stack to be removed, got %s", testCase.TestName, status)
			}

			if statusMessage != "" {
				t.Fatalf("[test: %s] Expected empty status message: %s, got: %s", "", testCase.TestName, statusMessage)
			}
		})
	}
}

func waitForStatus(service *DockerSwarmStackService, ctx context.Context, stackName string, requiredStatus libstack.Status) (libstack.Status, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 1*time.Minute)
	defer cancel()

	result := service.WaitForStatus(ctx, stackName, requiredStatus, deployer.CheckStatusOptions{})
	if result.ErrorMsg == "" {
		return requiredStatus, "", nil
	}

	return libstack.StatusError, result.ErrorMsg, nil
}

const (
	callFailedTaskIDs = "FailedTaskIDs"
	callDeploy        = "Deploy"
	callWaitForStatus = "WaitForStatus"
)

// recordingSwarmDeployer records the order of its calls and the failed tasks the wait receives.
type recordingSwarmDeployer struct {
	libswarm.Deployer
	failedTaskIDs    map[string]struct{}
	calls            []string
	waitFailedBefore map[string]struct{}
}

func (r *recordingSwarmDeployer) FailedTaskIDs(context.Context, string, libswarm.Options) (map[string]struct{}, error) {
	r.calls = append(r.calls, callFailedTaskIDs)

	return r.failedTaskIDs, nil
}

func (r *recordingSwarmDeployer) Deploy(context.Context, []string, libswarm.DeployOptions) error {
	r.calls = append(r.calls, callDeploy)

	return nil
}

func (r *recordingSwarmDeployer) WaitForStatus(_ context.Context, _ string, _ libswarm.Options, status libstack.Status, failedBefore map[string]struct{}) libstack.WaitResult {
	r.calls = append(r.calls, callWaitForStatus)
	r.waitFailedBefore = failedBefore

	return libstack.WaitResult{Status: status}
}

func TestDockerSwarmStackService_Deploy_PassesFailedTasksReadBeforeDeployToWait(t *testing.T) {
	t.Parallel()

	const stackName = "my-stack"

	failedBefore := map[string]struct{}{"old-task": {}}
	swarmDeployer := &recordingSwarmDeployer{failedTaskIDs: failedBefore}
	service := NewDockerSwarmStackService()
	service.swarmDeployer = swarmDeployer

	require.NoError(t, service.Deploy(t.Context(), stackName, nil, deployer.DeployOptions{}))
	service.WaitForStatus(t.Context(), stackName, libstack.StatusRunning, deployer.CheckStatusOptions{})

	assert.Equal(t, []string{callFailedTaskIDs, callDeploy, callWaitForStatus}, swarmDeployer.calls)
	assert.Equal(t, failedBefore, swarmDeployer.waitFailedBefore)
}
