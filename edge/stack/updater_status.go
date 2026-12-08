package stack

import (
	"context"
	"errors"
	"time"

	"github.com/portainer/agent/internals/updates"
	portainer "github.com/portainer/portainer/api"

	"github.com/rs/zerolog/log"
)

// updaterStoppedReason is reported when the updater stopped while it was still working, for example when it was killed
const updaterStoppedReason = "the updater stopped before it reported a result"

// updaterStatusPollInterval is how often the updater status is read and relayed,
// repeats of a non-terminal phase act as a heartbeat for the server
const updaterStatusPollInterval = 2 * queueSleepInterval

type updaterStackRef struct {
	stackID  int
	version  int
	updateID int
}

func (manager *StackManager) pollUpdaterStatus(stop <-chan struct{}) {
	ticker := time.NewTicker(updaterStatusPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			manager.relayUpdaterProgress(context.Background())
		}
	}
}

func (manager *StackManager) relayUpdaterProgress(ctx context.Context) {
	manager.mu.Lock()
	source := manager.updaterStatus
	refs := manager.updaterStacks()
	manager.mu.Unlock()

	if source == nil {
		return
	}

	for _, ref := range refs {
		status, err := source.Read(ctx, ref.updateID)
		if errors.Is(err, updates.ErrUpdaterStatusNotFound) {
			log.Debug().Int("update_id", ref.updateID).Msg("no updater status to relay")

			continue
		}
		if err != nil {
			log.Warn().Err(err).Int("update_id", ref.updateID).Msg("unable to read the updater status")

			continue
		}

		manager.sendUpdaterStatus(ref, status)
	}
}

// updaterStacks lists the agent update stacks whose updater may still report progress, the caller must hold the lock
func (manager *StackManager) updaterStacks() []updaterStackRef {
	var refs []updaterStackRef
	for _, s := range manager.stacks {
		if s.EdgeUpdateID == 0 {
			continue
		}

		refs = append(refs, updaterStackRef{stackID: s.ID, version: s.Version, updateID: s.EdgeUpdateID})
	}

	return refs
}

// RelayUpdaterStatus sends the status of the updater of updateID with its edge stack status, and reports whether it
// was delivered. It isn't before the first poll has loaded the update's edge stack.
func (manager *StackManager) RelayUpdaterStatus(updateID int, status *updates.UpdaterStatus) bool {
	manager.mu.Lock()
	refs := manager.updaterStacks()
	manager.mu.Unlock()

	for _, ref := range refs {
		if ref.updateID == updateID {
			return manager.sendUpdaterStatus(ref, status)
		}
	}

	log.Debug().Int("update_id", updateID).Msg("no edge stack to relay the updater status to yet")

	return false
}

// sendUpdaterStatus relays the updater phase. A terminal phase is sent once, and a progress phase only when the
// updater refreshed it, so an updater that stopped responding goes silent and the server can time it out. It
// reports whether the status has reached the server.
func (manager *StackManager) sendUpdaterStatus(ref updaterStackRef, status *updates.UpdaterStatus) bool {
	manager.mu.Lock()
	stack, ok := manager.stacks[edgeStackID(ref.stackID)]
	alreadySent := ok && stack.ReportedUpdaterPhase == status.Phase &&
		(status.Terminal() || stack.ReportedUpdaterUpdatedAt == status.UpdatedAt)
	manager.mu.Unlock()

	if !ok {
		return false
	}

	if alreadySent {
		return true
	}

	if err := manager.portainerClient.SetEdgeStackUpdaterPhase(ref.stackID, ref.version, status.EdgeStackStatus(), status.Phase, status.ErrorMessage()); err != nil {
		log.Warn().Err(err).Int("stack_identifier", ref.stackID).Str("phase", string(status.Phase)).Msg("unable to relay the updater phase")

		return false
	}

	manager.mu.Lock()
	stack.ReportedUpdaterPhase = status.Phase
	stack.ReportedUpdaterUpdatedAt = status.UpdatedAt
	newCleaner := manager.newUpdaterCleaner
	manager.mu.Unlock()

	// After a failure the old agent keeps running and no new agent starts to clean up, so remove the
	// updater here once its final status has been sent
	if status.Phase == portainer.UpdaterPhaseFailed && newCleaner != nil {
		if err := newCleaner(ref.updateID).Clean(context.Background()); err != nil {
			log.Warn().Err(err).Int("update_id", ref.updateID).Msg("unable to remove the failed updater")
		}
	}

	return true
}

// updaterReason returns why an update stack failed, from the updater's own status: the reason it reported, or that it
// stopped while still working, such as when it was killed. It returns an empty string when the updater wrote no
// status. The caller must hold manager.mu.
func (manager *StackManager) updaterReason(ctx context.Context, updateID int) string {
	source := manager.updaterStatus
	if source == nil {
		return ""
	}

	status, err := source.Read(ctx, updateID)
	if err != nil {
		return ""
	}

	if !status.Terminal() {
		return updaterStoppedReason
	}

	return status.ErrorMessage()
}

// removeExitedUpdater removes the exited updater of a failed update. The old agent keeps running after a failure and no
// new agent starts to clean up. The caller must hold manager.mu.
func (manager *StackManager) removeExitedUpdater(ctx context.Context, updateID int) {
	if manager.newUpdaterCleaner == nil {
		return
	}

	if err := manager.newUpdaterCleaner(updateID).Clean(ctx); err != nil {
		log.Warn().Err(err).Int("update_id", updateID).Msg("unable to remove the failed updater")
	}
}

func updaterCleanerFor(engine engineType) func(updateID int) updates.GhostUpdaterCleaner {
	if engine != EngineTypeDockerStandalone {
		return nil
	}

	return func(updateID int) updates.GhostUpdaterCleaner {
		return updates.NewDockerUpdaterCleaner(updateID)
	}
}

func updaterStatusSourceFor(engine engineType) updates.UpdaterStatusSource {
	if engine != EngineTypeDockerStandalone {
		return nil
	}

	return updates.NewDockerUpdaterStatusSource()
}
