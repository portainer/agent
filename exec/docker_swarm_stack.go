package exec

import (
	"context"
	"sync"

	"github.com/portainer/agent"
	"github.com/portainer/agent/deployer"
	libstack "github.com/portainer/portainer/pkg/libstack"
	libswarm "github.com/portainer/portainer/pkg/libstack/swarm"

	"github.com/rs/zerolog/log"
)

var _ deployer.Deployer = &DockerSwarmStackService{}

// DockerSwarmStackService manages Docker Swarm stacks via the SwarmDeployer.
type DockerSwarmStackService struct {
	swarmDeployer libswarm.Deployer

	mu sync.Mutex
	// failedBeforeDeploy holds each stack's failed task IDs from before its last deploy.
	failedBeforeDeploy map[string]map[string]struct{}
}

// NewDockerSwarmStackService initializes a new DockerSwarmStackService.
func NewDockerSwarmStackService() *DockerSwarmStackService {
	return &DockerSwarmStackService{
		swarmDeployer:      libswarm.NewSwarmDeployer(),
		failedBeforeDeploy: make(map[string]map[string]struct{}),
	}
}

// Deploy creates or updates a Docker Swarm stack from the given compose files.
func (service *DockerSwarmStackService) Deploy(
	ctx context.Context,
	name string,
	filePaths []string,
	options deployer.DeployOptions,
) error {
	service.recordFailedBeforeDeploy(ctx, name)

	return service.swarmDeployer.Deploy(ctx, filePaths, libswarm.DeployOptions{
		Options: libswarm.Options{
			ProjectName: name,
			WorkingDir:  options.WorkingDir,
			Env:         options.Env,
			Registries:  registryCredsToAuthConfigs(options.Registries),
		},
		RemoveOrphans: options.Prune,
		PullImage:     true,
	})
}

// recordFailedBeforeDeploy saves the stack's failed task IDs. If they cannot be read, it
// drops any saved list, so WaitForStatus reads its own.
func (service *DockerSwarmStackService) recordFailedBeforeDeploy(ctx context.Context, name string) {
	failedBefore, err := service.swarmDeployer.FailedTaskIDs(ctx, name, libswarm.Options{})

	service.mu.Lock()
	defer service.mu.Unlock()

	if err != nil {
		log.Warn().Err(err).Str("stack", name).Msg("failed to list failed tasks before deploy")
		delete(service.failedBeforeDeploy, name)

		return
	}

	service.failedBeforeDeploy[name] = failedBefore
}

// Pull is a no-op for Swarm; images are pulled on deploy.
func (service *DockerSwarmStackService) Pull(_ context.Context, _ string, _ []string, _ deployer.PullOptions) error {
	return nil
}

// Validate checks that the compose file(s) are valid for swarm deployment.
func (service *DockerSwarmStackService) Validate(ctx context.Context, name string, filePaths []string, options deployer.ValidateOptions) error {
	return service.swarmDeployer.Validate(ctx, filePaths, libswarm.Options{
		ProjectName: name,
		WorkingDir:  options.WorkingDir,
		Env:         options.Env,
		Registries:  registryCredsToAuthConfigs(options.Registries),
	})
}

// Remove deletes all resources belonging to a Swarm stack.
func (service *DockerSwarmStackService) Remove(ctx context.Context, name string, _ []string, options deployer.RemoveOptions) error {
	service.mu.Lock()
	delete(service.failedBeforeDeploy, name)
	service.mu.Unlock()

	return service.swarmDeployer.Remove(ctx, name, libswarm.RemoveOptions{
		Options: libswarm.Options{
			ProjectName: name,
			Env:         options.Env,
		},
	})
}

func (service *DockerSwarmStackService) WaitForStatus(ctx context.Context, name string, status libstack.Status, _ deployer.CheckStatusOptions) libstack.WaitResult {
	service.mu.Lock()
	failedBefore := service.failedBeforeDeploy[name]
	service.mu.Unlock()

	return service.swarmDeployer.WaitForStatus(ctx, name, libswarm.Options{}, status, failedBefore)
}

func (service *DockerSwarmStackService) GetEdgeStacks(_ context.Context) ([]agent.EdgeStack, error) {
	return nil, nil
}
