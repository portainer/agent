package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/portainer/agent/deployer"
	"github.com/portainer/agent/kubernetes"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/pkg/libstack"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestKubernetesDeployer_getStatusForYAML_EmptyWorkloads(t *testing.T) {
	t.Parallel()

	manifestPath := filesystem.JoinPaths(t.TempDir(), "stack.yaml")
	manifest := `apiVersion: v1
kind: Namespace
metadata:
  name: test-namespace
`
	err := os.WriteFile(manifestPath, []byte(manifest), 0644)
	require.NoError(t, err)

	service := &KubernetesDeployer{}
	options := deployer.CheckStatusOptions{
		DeployerBaseOptions: deployer.DeployerBaseOptions{Namespace: "default"},
		StackFileLocation:   manifestPath,
	}

	f := func(requiredStatus, expectedStatus libstack.Status) {
		t.Helper()

		status, message, err := service.getStatusForYAML(requiredStatus, options)
		require.NoError(t, err)

		require.Equal(t, expectedStatus, status)
		require.Empty(t, message)
	}

	// While waiting for removal, no matching workloads means the manifest is already removed
	f(libstack.StatusRemoved, libstack.StatusRemoved)

	// The deployment path is unaffected. An empty list still aggregates to Completed
	f(libstack.StatusRunning, libstack.StatusCompleted)
}

func writeYAMLFile(t *testing.T, dir, name, content string) string {
	t.Helper()

	path := dir + "/" + name
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

const podYAML = `
apiVersion: v1
kind: Pod
metadata:
  name: web
  labels:
    app: web
`

// newFakeKubeDeployer serves the web pod with the given container status from a fake API server
func newFakeKubeDeployer(t *testing.T, containerStatus corev1.ContainerStatus) *KubernetesDeployer {
	t.Helper()

	pod := corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Labels: map[string]string{"app": "web"}},
		Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{containerStatus}},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		var body any = pod
		if strings.HasSuffix(r.URL.Path, "/pods") {
			body = corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{pod}}
		}

		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)

	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: fake
  cluster:
    server: %s
contexts:
- name: fake
  context:
    cluster: fake
current-context: fake
`, server.URL)
	t.Setenv("DEV_KUBECONFIG_PATH", writeYAMLFile(t, t.TempDir(), "kubeconfig", kubeconfig))

	kubeClient, err := kubernetes.NewKubeClient()
	require.NoError(t, err)

	return &KubernetesDeployer{kubeClient: kubeClient}
}

func TestKubernetesDeployer_WaitForStatus(t *testing.T) {
	options := deployer.CheckStatusOptions{
		DeployerBaseOptions: deployer.DeployerBaseOptions{Namespace: "default"},
		StackFileLocation:   writeYAMLFile(t, t.TempDir(), "pod.yaml", podYAML),
	}

	// A container still pulling its image keeps waiting, and the pull error is reported on timeout
	service := newFakeKubeDeployer(t, corev1.ContainerStatus{
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull", Message: "pull access denied"}},
	})

	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()

	result := service.WaitForStatus(ctx, "web", libstack.StatusRunning, options)
	require.Equal(t, libstack.WaitResult{
		Status:   libstack.StatusRunning,
		ErrorMsg: "failed to wait for status: context deadline exceeded: ErrImagePull: pull access denied",
	}, result)

	// A failed container stops the wait straight away with its error
	service = newFakeKubeDeployer(t, corev1.ContainerStatus{
		RestartCount: 1,
		State:        corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", Message: "exit code 1"}},
	})

	ctx, cancel = context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	result = service.WaitForStatus(ctx, "web", libstack.StatusRunning, options)
	require.Equal(t, libstack.WaitResult{Status: libstack.StatusRunning, ErrorMsg: "Error exit code 1\n\n"}, result)
	require.NoError(t, ctx.Err())
}

func TestWaitTimeoutMessage(t *testing.T) {
	t.Parallel()

	// No waiting container, e.g. pods not scheduled yet: the message is unchanged
	require.Equal(t, "failed to wait for status: context deadline exceeded", waitTimeoutMessage(context.DeadlineExceeded, ""))

	require.Equal(t,
		`failed to wait for status: context deadline exceeded: ImagePullBackOff: Back-off pulling image "nginx:does-not-exist"`,
		waitTimeoutMessage(context.DeadlineExceeded, `ImagePullBackOff: Back-off pulling image "nginx:does-not-exist"`),
	)
}
