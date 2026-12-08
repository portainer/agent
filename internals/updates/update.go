package updates

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

const (
	// updaterStatusPollInterval is how often the updater status is read while waiting for it to finish
	updaterStatusPollInterval = 10 * time.Second
	// updaterSilenceLimit is how long the updater may go without writing its status before it is given up on
	updaterSilenceLimit  = 30 * time.Minute
	cleanupRetryInterval = 10 * time.Second
	// finishedCleanupAttempts gives a finished updater time to exit before cleaning it
	finishedCleanupAttempts = 3
	// legacyCleanupAttempts bounds the wait for updaters that write no status, at about five minutes
	legacyCleanupAttempts = 30
	// relayAttempts bounds the wait for the edge stack the final status is relayed with, at about five minutes
	relayAttempts = 30
)

type GhostUpdaterCleaner interface {
	Clean(ctx context.Context) error
	UpdateID() int
}

// UpdaterStatusRelay forwards the final status of an updater to the server
type UpdaterStatusRelay interface {
	// RelayUpdaterStatus reports whether the status was delivered
	RelayUpdaterStatus(updateID int, status *UpdaterStatus) bool
}

// Remove waits for the updater to finish, relays its final status and removes its container.
// The updater must exit on its own: removing it early may stop it from removing the previous
// agent container, which results in a container name conflict during the next update.
func Remove(ctx context.Context, cleaner GhostUpdaterCleaner, source UpdaterStatusSource, relay UpdaterStatusRelay) error {
	log.Debug().Msg("start to clean updater")

	cleanupAttempts := finishedCleanupAttempts

	status, err := waitForUpdater(ctx, source, cleaner.UpdateID())
	switch {
	case errors.Is(err, ErrUpdaterStatusNotFound):
		cleanupAttempts = legacyCleanupAttempts
	case err != nil:
		return err
	case status != nil && status.Terminal() && relay != nil:
		relayFinalStatus(ctx, relay, cleaner.UpdateID(), status)
	}

	if err := retry(ctx, cleanupAttempts, cleanupRetryInterval, cleaner.Clean); err != nil {
		log.Warn().Int("Update ID", cleaner.UpdateID()).Err(err).Msg("unable to clean up ghost updater stack")

		return err
	}

	log.Debug().Msg("finish to clean updater")

	return nil
}

// relayFinalStatus delivers the updater's final status before its container, which holds the status, is removed.
// The new agent loads the update's edge stack on its first poll, so delivery is retried until it has.
func relayFinalStatus(ctx context.Context, relay UpdaterStatusRelay, updateID int, status *UpdaterStatus) {
	for range relayAttempts {
		if relay.RelayUpdaterStatus(updateID, status) {
			return
		}

		if err := sleep(ctx, updaterStatusPollInterval); err != nil {
			return
		}
	}

	log.Warn().Int("update_id", updateID).Str("phase", string(status.Phase)).Msg("unable to relay the final updater status")
}

// waitForUpdater polls the updater status until it is terminal, goes silent for too long or disappears.
// It returns ErrUpdaterStatusNotFound when the updater never wrote a status.
func waitForUpdater(ctx context.Context, source UpdaterStatusSource, updateID int) (*UpdaterStatus, error) {
	lastProgress := time.Now()
	loggedReadErr := false

	var last *UpdaterStatus
	for {
		status, err := source.Read(ctx, updateID)
		switch {
		case errors.Is(err, ErrUpdaterStatusNotFound):
			if last == nil {
				log.Debug().Int("update_id", updateID).Msg("the updater writes no status")

				return nil, err
			}

			return last, nil
		case err != nil:
			if !loggedReadErr {
				log.Warn().Err(err).Int("update_id", updateID).Msg("unable to read the updater status")
				loggedReadErr = true
			}
		case status.Terminal():
			return status, nil
		default:
			last = status
			if updatedAt := status.LastUpdate(); updatedAt.After(lastProgress) {
				lastProgress = updatedAt
			}
		}

		if time.Since(lastProgress) > updaterSilenceLimit {
			log.Warn().Int("update_id", updateID).Msg("the updater stopped reporting its status")

			return last, nil
		}

		if err := sleep(ctx, updaterStatusPollInterval); err != nil {
			return nil, err
		}
	}
}

// retry executes the given function f up to maxRetries times with a delay of delayBetweenRetries
func retry(ctx context.Context, maxRetries int, delayBetweenRetries time.Duration, f func(ctx context.Context) error) error {
	var err error

	for range maxRetries {
		err = f(ctx)
		if err == nil {
			return nil
		}

		if sleepErr := sleep(ctx, delayBetweenRetries); sleepErr != nil {
			return sleepErr
		}
	}

	return err
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
