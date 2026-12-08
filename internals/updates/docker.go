package updates

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/portainer/agent/docker"
	"github.com/portainer/portainer/api/logs"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/swarm"
	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/client"
	"github.com/rs/zerolog/log"
)

const (
	updaterLabelFilter = "io.portainer.updater=true"
	// swarmStackNamespaceLabel is the label Docker sets on the services of a Swarm stack
	swarmStackNamespaceLabel = "com.docker.stack.namespace"
	// updateStackNamespace is the Swarm stack name of an agent update, from its update ID
	updateStackNamespace = "edge_edge-update-schedule-%d"
)

var atomicUpdateID atomic.Int32

// predefinedNetworks are Docker's own networks, which can't be removed
var predefinedNetworks = []string{"none", "bridge", "host"}

type DockerUpdaterCleaner struct {
	updateID int
}

func NewDockerUpdaterCleaner(updateID int) *DockerUpdaterCleaner {
	return &DockerUpdaterCleaner{
		updateID: updateID,
	}
}

func (du *DockerUpdaterCleaner) Clean(ctx context.Context) error {
	cli, err := docker.NewClient()
	if err != nil {
		return err
	}
	defer logs.CloseAndLogErr(cli)

	foundRunningContainer := false

	containers, err := cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", updaterLabelFilter)),
	})
	if err != nil {
		return fmt.Errorf("failed to list containers: %s", err.Error())
	}

	for _, c := range containers {
		if c.State == "exited" {
			err = cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true})
			if err != nil {
				return fmt.Errorf("failed to remove container: %s", err.Error())
			}

			if c.NetworkSettings != nil {
				for name, networkSetting := range c.NetworkSettings.Networks {
					// The updater runs with network_mode: none, and Docker's own networks can't be removed
					if slices.Contains(predefinedNetworks, name) {
						continue
					}

					err = cli.NetworkRemove(ctx, networkSetting.NetworkID)
					if err != nil {
						return fmt.Errorf("failed to remove network: %s", err.Error())
					}
				}
			}

			log.Debug().Strs("container_name", c.Names).
				Str("state", c.State).
				Str("id", c.ID).
				Msg("Agent removes the updater container successfully")

		} else if c.State == "running" {
			foundRunningContainer = true
		}
	}

	serviceRunning, err := removeSwarmUpdater(ctx, cli, du.updateID)
	if err != nil {
		return err
	}

	if foundRunningContainer || serviceRunning {
		return errors.New("found running updater container. Retry after 30 seconds")
	}

	return nil
}

// swarmClient is the part of the Docker API used to remove the updater service of an agent update on Swarm
type swarmClient interface {
	Info(ctx context.Context) (system.Info, error)
	ServiceList(ctx context.Context, options types.ServiceListOptions) ([]swarm.Service, error)
	TaskList(ctx context.Context, options types.TaskListOptions) ([]swarm.Task, error)
	ServiceRemove(ctx context.Context, serviceID string) error
}

// removeSwarmUpdater removes the services of an agent update's stack on a Swarm manager once its updater has
// finished: on Swarm the updater is a service, which removing its exited container leaves behind. It reports whether
// the updater is still running.
func removeSwarmUpdater(ctx context.Context, cli swarmClient, updateID int) (bool, error) {
	info, err := cli.Info(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to get the Docker info: %w", err)
	}

	if info.Swarm.LocalNodeState != swarm.LocalNodeStateActive || !info.Swarm.ControlAvailable {
		return false, nil
	}

	services, err := cli.ServiceList(ctx, types.ServiceListOptions{
		Filters: filters.NewArgs(filters.Arg("label", swarmStackNamespaceLabel+"="+fmt.Sprintf(updateStackNamespace, updateID))),
	})
	if err != nil {
		return false, fmt.Errorf("failed to list the updater services: %w", err)
	}

	running := false
	for _, service := range services {
		tasks, err := cli.TaskList(ctx, types.TaskListOptions{Filters: filters.NewArgs(filters.Arg("service", service.ID))})
		if err != nil {
			return false, fmt.Errorf("failed to list the updater tasks: %w", err)
		}

		if slices.ContainsFunc(tasks, func(t swarm.Task) bool { return !isFinished(t.Status.State) }) {
			running = true

			continue
		}

		if err := cli.ServiceRemove(ctx, service.ID); err != nil {
			return false, fmt.Errorf("failed to remove the updater service: %w", err)
		}

		log.Debug().Str("service_name", service.Spec.Name).Msg("Agent removes the updater service successfully")
	}

	return running, nil
}

func isFinished(state swarm.TaskState) bool {
	switch state {
	case swarm.TaskStateComplete, swarm.TaskStateFailed, swarm.TaskStateShutdown, swarm.TaskStateRejected, swarm.TaskStateOrphaned, swarm.TaskStateRemove:
		return true
	}

	return false
}

func (du *DockerUpdaterCleaner) UpdateID() int {
	return du.updateID
}

// DockerUpdaterStatusSource reads the updater status out of the updater containers
type DockerUpdaterStatusSource struct{}

func NewDockerUpdaterStatusSource() *DockerUpdaterStatusSource {
	return &DockerUpdaterStatusSource{}
}

func (DockerUpdaterStatusSource) Read(ctx context.Context, updateID int) (*UpdaterStatus, error) {
	cli, err := docker.NewClient()
	if err != nil {
		return nil, err
	}
	defer logs.CloseAndLogErr(cli)

	containers, err := cli.ContainerList(ctx, container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", updaterLabelFilter)),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list updater containers: %w", err)
	}

	var statuses []*UpdaterStatus
	for _, c := range containers {
		status, err := readContainerStatus(ctx, cli, c.ID)
		if errors.Is(err, ErrUpdaterStatusNotFound) {
			log.Debug().Str("container_id", c.ID).Msg("updater container has no status file")

			continue
		}
		if err != nil {
			return nil, err
		}

		statuses = append(statuses, status)
	}

	status := latestStatus(statuses, updateID)
	if status == nil {
		return nil, ErrUpdaterStatusNotFound
	}

	return status, nil
}

func readContainerStatus(ctx context.Context, cli *client.Client, containerID string) (*UpdaterStatus, error) {
	archive, _, err := cli.CopyFromContainer(ctx, containerID, updaterStatusPath)
	if client.IsErrNotFound(err) {
		return nil, ErrUpdaterStatusNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to copy the updater status from container %s: %w", containerID, err)
	}
	defer logs.CloseAndLogErr(archive)

	return readStatusArchive(archive)
}

func UpdateID() int {
	return int(atomicUpdateID.Load())
}

func SetUpdateID(id int) {
	atomicUpdateID.Store(int32(id))
}

var agentUpdateCleanupOnce sync.Once

func AgentUpdateCleanupOnce(ctx context.Context) {
	agentUpdateCleanupOnce.Do(func() {
		updateID := UpdateID()
		if err := AgentUpdateCleanup(ctx, updateID); err != nil {
			log.Warn().Err(err).
				Int("updateID", updateID).
				Msg("Failed to update agent info")
		} else {
			log.Info().
				Int("updateID", updateID).
				Msg("Agent info updated successfully")
		}
	})
}

func AgentUpdateCleanup(ctx context.Context, updateID int) error {
	if updateID == 0 {
		return nil
	}

	cli, err := docker.NewClient()
	if err != nil {
		return err
	}
	defer logs.CloseAndLogErr(cli)

	containers, err := getAgentContainerCandidates(ctx, cli)
	if err != nil {
		return fmt.Errorf("unable to list containers. Error: %w", err)
	}

	var (
		oldAgentContainer *types.Container
		newAgentContainer *types.Container
		oldContainerName  string
	)
	for i, cont := range containers {
		if cont.Labels != nil && cont.Labels["io.portainer.update.scheduleId"] == strconv.Itoa(updateID) {
			newAgentContainer = containers[i]
			continue
		}

		oldAgentContainer = containers[i]
		if len(oldAgentContainer.Names) > 0 {
			oldContainerName = strings.TrimPrefix(oldAgentContainer.Names[0], "/")
		}
	}

	// Check if the old agent exists
	if oldAgentContainer != nil {
		if err := tryRemoveOldContainer(ctx, cli, oldAgentContainer.ID); err != nil {
			log.Warn().Err(err).
				Str("old_agent_container_id", oldAgentContainer.ID).
				Str("old_agent_container_status", oldAgentContainer.Status).
				Str("old_agent_container_state", oldAgentContainer.State).
				Str("context", "NewAgentRemovesOldAgent").
				Msg("UpdatedAgent fails to remove old agent container")
		} else {
			log.Info().
				Str("old_agent_container_id", oldAgentContainer.ID).
				Str("old_agent_name", oldContainerName).
				Str("context", "NewAgentRemovesOldAgent").
				Msg("UpdatedAgent removed old agent container successfully")
		}
	}

	// Check if the new agent name is formal
	if newAgentContainer != nil {
		shouldRename := false
		for _, name := range newAgentContainer.Names {
			log.Debug().
				Str("name", name).
				Msg("new agent name")
			if strings.HasSuffix(name, "-update") {
				shouldRename = true
				break
			}
		}

		if shouldRename {
			// rename new container to old container name
			if err := cli.ContainerRename(ctx, newAgentContainer.ID, oldContainerName); err != nil {
				log.Warn().Err(err).
					Str("updated_agent_container_id", newAgentContainer.ID).
					Strs("updated_agent_container_name", newAgentContainer.Names).
					Str("old_agent_container_name", oldContainerName).
					Str("context", "RenameNewAgentContainer").
					Msg("Unable to rename container")
			} else {
				log.Info().
					Str("updated_agent_container_id", newAgentContainer.ID).
					Str("updated_agent_container_name", oldContainerName).
					Str("context", "RenameNewAgentContainer").
					Msg("UpdatedAgent is renamed successfully")
			}
		}
	}

	return nil
}

func tryRemoveOldContainer(ctx context.Context, dockerCli *client.Client, oldContainerId string) error {
	log.Debug().
		Str("containerId", oldContainerId).
		Msg("Removing old container")

	// remove old container
	return dockerCli.ContainerRemove(ctx, oldContainerId, container.RemoveOptions{Force: true})
}

func getAgentContainerCandidates(ctx context.Context, cli *client.Client) ([]*types.Container, error) {
	containers, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("unable to list containers. Error: %w", err)
	}

	uniqueContainers := map[string]*types.Container{}
	// Filter by label
	possibleLabel := "io.portainer.agent"
	for i, cont := range containers {
		if cont.Labels != nil && cont.Labels[possibleLabel] == "true" {
			uniqueContainers[cont.ID] = &containers[i]
		}
	}

	// If filtering by label failed (the old version agent might not be added label), filter by possible image name.
	possibleImagePrefixes := []string{"portainer/agent", "portainerci/agent"}
	for i, container := range containers {
		for _, possibleImage := range possibleImagePrefixes {
			if strings.HasPrefix(container.Image, possibleImage) {
				uniqueContainers[container.ID] = &containers[i]
			}
		}
	}

	// If filter by label and image failed, filter by logs
	possibleLog := "Starting Agent API server"
	for i, cont := range containers {
		logs, err := cli.ContainerLogs(ctx, cont.ID, container.LogsOptions{
			ShowStdout: true,
			ShowStderr: false,
		})
		if err != nil {
			return nil, fmt.Errorf("unable to get container logs. Error: %w", err)
		}

		scanner := bufio.NewScanner(logs)
		for scanner.Scan() {
			if strings.Contains(scanner.Text(), possibleLog) {
				uniqueContainers[cont.ID] = &containers[i]
			}
		}

		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("unable to read container logs. Error: %w", err)
		}
	}

	containerCandidates := []*types.Container{}
	for _, cont := range uniqueContainers {
		containerCandidates = append(containerCandidates, cont)
	}
	return containerCandidates, nil
}
