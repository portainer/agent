package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/portainer/portainer/pkg/agentsign"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	portainerNamespace = "portainer"

	podTypeAnnotation       = "kubernetes.io/pod.type"
	kubectlShellPodType     = "kubectl-shell"
	userServiceAccountStart = "portainer-sa-user-"

	nodeShellPodNameStart = "portainer-node-shell-"
	appNameLabel          = "app.kubernetes.io/name"
	nodeShellAppName      = "portainer-node-shell"
)

// ErrExecTargetRefused means a privileged reason does not cover the pod an exec targets.
var ErrExecTargetRefused = errors.New("the privileged reason does not allow an exec into this pod")

// CheckExecTarget reads the target pod with the agent's own account and
// refuses an exec as that account into a pod reason does not cover. A
// kubectl-shell reason covers only a user's kubectl shell pod, and a node-shell
// reason only a node shell pod. The admin and portainer reasons cover any pod.
func (kcl *KubeClient) CheckExecTarget(ctx context.Context, reason agentsign.Reason, namespace, podName string) error {
	return CheckExecTargetWith(ctx, kcl.cli.CoreV1(), reason, namespace, podName)
}

// CheckExecTargetWith is KubeClient.CheckExecTarget with the pod read from pods.
func CheckExecTargetWith(ctx context.Context, pods corev1client.PodsGetter, reason agentsign.Reason, namespace, podName string) error {
	if reason == agentsign.ReasonAdmin || reason == agentsign.ReasonPortainer {
		return nil
	}

	pod, err := pods.Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("unable to read the exec target pod: %w", err)
	}

	if !reasonCoversPod(reason, pod) {
		return fmt.Errorf("%w: reason %q, pod %s/%s", ErrExecTargetRefused, reason, namespace, podName)
	}

	return nil
}

func reasonCoversPod(reason agentsign.Reason, pod *corev1.Pod) bool {
	if pod.Namespace != portainerNamespace {
		return false
	}

	switch reason {
	case agentsign.ReasonKubectlShell:
		return pod.Annotations[podTypeAnnotation] == kubectlShellPodType &&
			strings.HasPrefix(pod.Spec.ServiceAccountName, userServiceAccountStart)
	case agentsign.ReasonNodeShell:
		return strings.HasPrefix(pod.Name, nodeShellPodNameStart) &&
			pod.Labels[appNameLabel] == nodeShellAppName
	}

	return false
}
