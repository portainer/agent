package kubernetes

import (
	"testing"
	"time"

	"github.com/portainer/portainer/pkg/libstack"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const backOffMessage = `ImagePullBackOff: Back-off pulling image "nginx:does-not-exist"`

func starting(message string) ResourceStatus {
	return ResourceStatus{Status: libstack.StatusStarting, Message: message}
}

func TestAggregateStatuses_Starting(t *testing.T) {
	t.Parallel()

	f := func(name string, statuses []ResourceStatus, expected ResourceStatus) {
		t.Helper()
		require.Equal(t, expected, AggregateStatuses(statuses), name)
	}

	f("replicas failing the same pull report the reason once",
		[]ResourceStatus{starting(backOffMessage), starting(backOffMessage), starting(backOffMessage)},
		starting(backOffMessage))

	f("distinct reasons are kept in order",
		[]ResourceStatus{starting(backOffMessage), starting("ContainerCreating"), starting(backOffMessage)},
		starting(backOffMessage+"; ContainerCreating"))

	f("more distinct reasons than the limit are counted",
		[]ResourceStatus{starting("a"), starting("b"), starting("c"), starting("d"), starting("e")},
		starting("a; b; c; and 2 more"))

	f("starting containers without a reason keep an empty message",
		[]ResourceStatus{starting(""), {Status: libstack.StatusRunning}},
		starting(""))

	f("an error takes precedence and keeps its own message",
		[]ResourceStatus{starting(backOffMessage), {Status: libstack.StatusError, Message: "Error exit 1"}},
		ResourceStatus{Status: libstack.StatusError, Message: "Error exit 1\n"})

	f("ready containers are unchanged",
		[]ResourceStatus{{Status: libstack.StatusRunning}, {Status: libstack.StatusRunning}},
		ResourceStatus{Status: libstack.StatusRunning})
}

func TestWaitingMessage(t *testing.T) {
	t.Parallel()

	require.Equal(t, backOffMessage, waitingMessage(&corev1.ContainerStateWaiting{
		Reason:  "ImagePullBackOff",
		Message: `Back-off pulling image "nginx:does-not-exist"`,
	}))

	require.Equal(t, "ContainerCreating", waitingMessage(&corev1.ContainerStateWaiting{Reason: "ContainerCreating"}))

	require.Equal(t, "Back-off pulling image", waitingMessage(&corev1.ContainerStateWaiting{Message: "Back-off pulling image"}))

	require.Empty(t, waitingMessage(&corev1.ContainerStateWaiting{}))
}

func TestPodsContainerStatuses_NewestPodsFirst(t *testing.T) {
	t.Parallel()

	pod := func(createdAt time.Time, image string) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(createdAt)},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
					Reason:  "ImagePullBackOff",
					Message: `Back-off pulling image "` + image + `"`,
				}},
			}}},
		}
	}

	redeployedAt := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	oldPod := pod(redeployedAt.Add(-time.Minute), "nginx:old-missing")
	newPod := pod(redeployedAt, "nginx:new-missing")

	status := AggregateStatuses(podsContainerStatuses([]corev1.Pod{oldPod, newPod}))

	require.Equal(t, starting(`ImagePullBackOff: Back-off pulling image "nginx:new-missing"; ImagePullBackOff: Back-off pulling image "nginx:old-missing"`), status)
}
