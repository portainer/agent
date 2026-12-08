package updates

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	portainer "github.com/portainer/portainer/api"

	"github.com/stretchr/testify/require"
)

func TestRetry_SucceedsOnFirstAttempt(t *testing.T) {
	t.Parallel()

	calls := 0
	err := retry(t.Context(), 3, 0, func(_ context.Context) error {
		calls++
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}

func TestRetry_SucceedsAfterRetries(t *testing.T) {
	t.Parallel()

	calls := 0
	err := retry(t.Context(), 3, 0, func(_ context.Context) error {
		calls++
		if calls < 3 {
			return errors.New("temporary error")
		}

		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 3, calls)
}

func TestRetry_ExhaustsAllAttempts(t *testing.T) {
	t.Parallel()

	calls := 0
	sentinel := errors.New("always fails")
	err := retry(t.Context(), 3, 0, func(_ context.Context) error {
		calls++
		return sentinel
	})
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, 3, calls)
}

func TestUpdateID_DefaultIsZero(t *testing.T) {
	t.Parallel()

	atomicUpdateID.Store(0)
	require.Equal(t, 0, UpdateID())
}

func TestSetUpdateID_RoundTrip(t *testing.T) {
	t.Parallel()

	original := int(atomicUpdateID.Load())
	t.Cleanup(func() { atomicUpdateID.Store(int32(original)) })

	SetUpdateID(1234)
	require.Equal(t, 1234, UpdateID())
}

func TestAgentUpdateCleanup_ZeroUpdateID(t *testing.T) {
	t.Parallel()

	err := AgentUpdateCleanup(t.Context(), 0)
	require.NoError(t, err)
}

func TestRetry_ZeroMaxRetries(t *testing.T) {
	t.Parallel()

	calls := 0
	err := retry(t.Context(), 0, 0, func(_ context.Context) error {
		calls++
		return errors.New("should not be called")
	})
	require.NoError(t, err)
	require.Equal(t, 0, calls)
}

// fakeUpdater stands in for the updater container: it reports each phase for a
// while and can only be cleaned once it has finished
type fakeUpdater struct {
	mu       sync.Mutex
	phases   []portainer.UpdaterPhase
	phaseFor time.Duration
	start    time.Time
	noStatus bool
	readErr  error
	cleaned  bool
}

func (f *fakeUpdater) current() portainer.UpdaterPhase {
	index := min(int(time.Since(f.start)/f.phaseFor), len(f.phases)-1)

	return f.phases[index]
}

func (f *fakeUpdater) Read(_ context.Context, _ int) (*UpdaterStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.noStatus {
		return nil, ErrUpdaterStatusNotFound
	}

	if f.readErr != nil {
		return nil, f.readErr
	}

	return &UpdaterStatus{ScheduleID: "1", Phase: f.current(), UpdatedAt: time.Now().Unix()}, nil
}

func (f *fakeUpdater) Clean(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.noStatus || f.readErr != nil {
		f.cleaned = true

		return nil
	}

	if !(&UpdaterStatus{Phase: f.current()}).Terminal() {
		return errors.New("updater still running")
	}

	f.cleaned = true

	return nil
}

func (f *fakeUpdater) UpdateID() int {
	return 1
}

type recordingRelay struct {
	statuses []*UpdaterStatus
	// undelivered is how many relays fail before one is delivered, as before the edge stack is loaded
	undelivered int
}

func (r *recordingRelay) RelayUpdaterStatus(_ int, status *UpdaterStatus) bool {
	if r.undelivered > 0 {
		r.undelivered--

		return false
	}

	r.statuses = append(r.statuses, status)

	return true
}

func TestRemove_RetriesTheRelayBeforeCleaning(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		updater := &fakeUpdater{phases: []portainer.UpdaterPhase{portainer.UpdaterPhaseSucceeded}, phaseFor: time.Second, start: time.Now()}
		relay := &recordingRelay{undelivered: 2}

		require.NoError(t, Remove(t.Context(), updater, updater, relay))

		require.Len(t, relay.statuses, 1, "the final status must be delivered once the edge stack is loaded")
		require.True(t, updater.cleaned)
	})
}

func TestRemove(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		updater       *fakeUpdater
		expectedPhase portainer.UpdaterPhase
		minWait       time.Duration
	}{
		{
			name: "slow updater is cleaned after it succeeds",
			updater: &fakeUpdater{
				phases:   []portainer.UpdaterPhase{portainer.UpdaterPhaseStarted, portainer.UpdaterPhasePulling, portainer.UpdaterPhaseSucceeded},
				phaseFor: 10 * time.Minute,
			},
			expectedPhase: portainer.UpdaterPhaseSucceeded,
			minWait:       20 * time.Minute,
		},
		{
			name: "failed updater is still cleaned",
			updater: &fakeUpdater{
				phases:   []portainer.UpdaterPhase{portainer.UpdaterPhasePulling, portainer.UpdaterPhaseFailed},
				phaseFor: time.Minute,
			},
			expectedPhase: portainer.UpdaterPhaseFailed,
			minWait:       time.Minute,
		},
		{
			name:    "updater without a status falls back to cleaning",
			updater: &fakeUpdater{noStatus: true},
		},
		{
			name:    "unreadable status is cleaned after the silence limit",
			updater: &fakeUpdater{readErr: errors.New("malformed")},
			minWait: updaterSilenceLimit,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				tt.updater.start = time.Now()
				relay := &recordingRelay{}

				err := Remove(t.Context(), tt.updater, tt.updater, relay)
				require.NoError(t, err)
				require.True(t, tt.updater.cleaned)
				require.GreaterOrEqual(t, time.Since(tt.updater.start), tt.minWait)

				if tt.expectedPhase == "" {
					require.Empty(t, relay.statuses)

					return
				}

				require.Len(t, relay.statuses, 1)
				require.Equal(t, tt.expectedPhase, relay.statuses[0].Phase)
			})
		})
	}
}

func TestRemove_ContextCancelStopsWaiting(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		updater := &fakeUpdater{
			phases:   []portainer.UpdaterPhase{portainer.UpdaterPhasePulling},
			phaseFor: time.Hour,
			start:    time.Now(),
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		err := Remove(ctx, updater, updater, nil)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, updater.cleaned)
	})
}

func TestRetry_ContextCancelStopsRetrying(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	calls := 0
	err := retry(ctx, 3, time.Hour, func(_ context.Context) error {
		calls++
		return errors.New("not ready yet")
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
}
