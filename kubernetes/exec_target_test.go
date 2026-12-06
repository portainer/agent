package kubernetes

import (
	"testing"

	"github.com/portainer/portainer/pkg/agentsign"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func kubectlShellPod(name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "portainer",
			Name:        name,
			Annotations: map[string]string{"kubernetes.io/pod.type": "kubectl-shell"},
		},
		Spec: corev1.PodSpec{ServiceAccountName: "portainer-sa-user-abc-2"},
	}
}

func nodeShellPod(name string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "portainer",
		Name:      name,
		Labels:    map[string]string{"app.kubernetes.io/name": "portainer-node-shell"},
	}}
}

func TestCheckExecTarget(t *testing.T) {
	t.Parallel()

	shellAsAgent := kubectlShellPod("kubectl-shell-as-agent")
	shellAsAgent.Spec.ServiceAccountName = "portainer-sa-clusteradmin"

	unannotatedShell := kubectlShellPod("kubectl-shell-unannotated")
	unannotatedShell.Annotations = nil

	shellOutsidePortainer := kubectlShellPod("kubectl-shell-elsewhere")
	shellOutsidePortainer.Namespace = "default"

	unlabelledNodeShell := nodeShellPod("portainer-node-shell-unlabelled")
	unlabelledNodeShell.Labels = nil

	pods := fake.NewClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "coredns"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "portainer", Name: "portainer-agent"}},
		kubectlShellPod("kubectl-shell-admin-1"),
		shellAsAgent,
		unannotatedShell,
		shellOutsidePortainer,
		nodeShellPod("portainer-node-shell-node1"),
		nodeShellPod("node-shell-misnamed"),
		unlabelledNodeShell,
	).CoreV1()

	tests := []struct {
		name      string
		reason    agentsign.Reason
		namespace string
		pod       string
		allowed   bool
	}{
		{"kubectl-shell into the user's shell pod", agentsign.ReasonKubectlShell, "portainer", "kubectl-shell-admin-1", true},
		{"kubectl-shell into kube-system", agentsign.ReasonKubectlShell, "kube-system", "coredns", false},
		{"kubectl-shell into a pod that is not a shell", agentsign.ReasonKubectlShell, "portainer", "portainer-agent", false},
		{"kubectl-shell into a pod without the shell annotation", agentsign.ReasonKubectlShell, "portainer", "kubectl-shell-unannotated", false},
		{"kubectl-shell into a shell running as a non-user account", agentsign.ReasonKubectlShell, "portainer", "kubectl-shell-as-agent", false},
		{"kubectl-shell into a shell outside portainer", agentsign.ReasonKubectlShell, "default", "kubectl-shell-elsewhere", false},
		{"kubectl-shell into a node shell", agentsign.ReasonKubectlShell, "portainer", "portainer-node-shell-node1", false},
		{"node-shell into a node shell pod", agentsign.ReasonNodeShell, "portainer", "portainer-node-shell-node1", true},
		{"node-shell into a misnamed pod", agentsign.ReasonNodeShell, "portainer", "node-shell-misnamed", false},
		{"node-shell into an unlabelled pod", agentsign.ReasonNodeShell, "portainer", "portainer-node-shell-unlabelled", false},
		{"node-shell into a kubectl shell", agentsign.ReasonNodeShell, "portainer", "kubectl-shell-admin-1", false},
		{"node-shell into kube-system", agentsign.ReasonNodeShell, "kube-system", "coredns", false},
		{"admin into kube-system", agentsign.ReasonAdmin, "kube-system", "coredns", true},
		{"portainer into kube-system", agentsign.ReasonPortainer, "kube-system", "coredns", true},
		{"admin into a pod that does not exist", agentsign.ReasonAdmin, "kube-system", "gone", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := CheckExecTargetWith(t.Context(), pods, tt.reason, tt.namespace, tt.pod)
			if tt.allowed {
				require.NoError(t, err)
				return
			}

			require.ErrorIs(t, err, ErrExecTargetRefused)
		})
	}

	t.Run("kubectl-shell into a pod that does not exist", func(t *testing.T) {
		t.Parallel()

		err := CheckExecTargetWith(t.Context(), pods, agentsign.ReasonKubectlShell, "portainer", "gone")
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrExecTargetRefused)
	})
}
