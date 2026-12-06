package websocket

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/portainer/agent"
	agentcrypto "github.com/portainer/agent/crypto"
	"github.com/portainer/agent/http/security"
	"github.com/portainer/agent/kubernetes"
	cecrypto "github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/pkg/agentsign"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
)

// fakePodExecClient applies the real exec target rule to its pods and
// records the exec processes it starts.
type fakePodExecClient struct {
	pods corev1client.PodsGetter

	mu      sync.Mutex
	started []kubernetes.ExecProcessParams
}

func newFakePodExecClient() *fakePodExecClient {
	return &fakePodExecClient{pods: fake.NewClientset(
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "coredns"}},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   "portainer",
				Name:        "kubectl-shell-admin-1",
				Annotations: map[string]string{"kubernetes.io/pod.type": "kubectl-shell"},
			},
			Spec: corev1.PodSpec{ServiceAccountName: "portainer-sa-user-abc-1"},
		},
	).CoreV1()}
}

func (c *fakePodExecClient) CheckExecTarget(ctx context.Context, reason agentsign.Reason, namespace, podName string) error {
	return kubernetes.CheckExecTargetWith(ctx, c.pods, reason, namespace, podName)
}

func (c *fakePodExecClient) StartExecProcess(params kubernetes.ExecProcessParams) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.started = append(c.started, kubernetes.ExecProcessParams{Token: params.Token, Namespace: params.Namespace, PodName: params.PodName})

	return nil
}

func (c *fakePodExecClient) startedExecs() []kubernetes.ExecProcessParams {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.started
}

// portainerServer signs requests the way the Portainer server does.
type portainerServer struct {
	signer *cecrypto.ECDSAService
}

func newPortainerServer(t *testing.T) portainerServer {
	t.Helper()

	signer := cecrypto.NewECDSAService("")
	_, _, err := signer.GenerateKeyPair()
	require.NoError(t, err)

	return portainerServer{signer: signer}
}

// header returns the headers of a request to target signed with reason, or
// only the standard agent signature when reason is empty.
func (s portainerServer) header(t *testing.T, target string, reason agentsign.Reason) http.Header {
	t.Helper()

	r := httptest.NewRequest(http.MethodGet, target, nil)
	signature, err := s.signer.CreateSignature(agent.PortainerAgentSignatureMessage)
	require.NoError(t, err)
	r.Header.Set(agent.HTTPPublicKeyHeaderName, s.signer.EncodedPublicKey())
	r.Header.Set(agent.HTTPSignatureHeaderName, signature)

	if reason != "" {
		require.NoError(t, s.signer.SignRequest(r, nil, reason))
	}

	return r.Header
}

func newPodExecHandler(t *testing.T, kubeClient *fakePodExecClient) *Handler {
	t.Helper()
	fips.InitFIPS(false)

	return &Handler{
		connectionUpgrader: websocket.Upgrader{},
		kubeClient:         kubeClient,
		notaryService:      security.NewNotaryService(agentcrypto.NewECDSAService(""), true),
	}
}

// dialPodExec opens a pod exec session and waits for the clean close frame
// the handler writes once the exec process exits.
func dialPodExec(t *testing.T, handler *Handler, target string, header http.Header) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = handler.websocketPodExec(w, r)
	}))
	t.Cleanup(srv.Close)

	client, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+target, header)
	require.NoError(t, err)
	t.Cleanup(func() { logs.CloseAndLogErr(resp.Body) })
	t.Cleanup(func() { _ = client.Close() })

	_, _, err = client.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.CloseNormalClosure), "expected a clean close frame, got %v", err)
}

// TestWebsocketPodExec_sendsCloseFrameOnCleanExit asserts that once the exec process reports a
// clean exit, the handler writes the close frame under the same mutex that guards the stdout
// streaming goroutine's writes, rather than racing it on the shared websocket connection.
func TestWebsocketPodExec_sendsCloseFrameOnCleanExit(t *testing.T) {
	t.Parallel()

	kubeClient := newFakePodExecClient()
	header := http.Header{}
	header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")

	dialPodExec(t, newPodExecHandler(t, kubeClient), "/websocket/pod?namespace=default&podName=p&containerName=c&command=sh", header)

	assert.Equal(t, []kubernetes.ExecProcessParams{{Token: "user-token", Namespace: "default", PodName: "p"}}, kubeClient.startedExecs())
}

func TestWebsocketPodExec_KubectlShellRunsAsTheAgent(t *testing.T) {
	t.Parallel()

	const target = "/websocket/pod?namespace=portainer&podName=kubectl-shell-admin-1&containerName=kubectl-shell&command=sh"

	kubeClient := newFakePodExecClient()
	dialPodExec(t, newPodExecHandler(t, kubeClient), target, newPortainerServer(t).header(t, target, agentsign.ReasonKubectlShell))

	assert.Equal(t, []kubernetes.ExecProcessParams{{Namespace: "portainer", PodName: "kubectl-shell-admin-1"}}, kubeClient.startedExecs())
}

// A server too old to send an identity gets the exec as the agent, as before.
// Once the agent accepts a signed reason, it refuses an exec without one.
func TestWebsocketPodExec_NoIdentity(t *testing.T) {
	t.Parallel()

	const kubeSystemTarget = "/websocket/pod?namespace=kube-system&podName=coredns&containerName=coredns&command=sh"

	server := newPortainerServer(t)

	t.Run("from a server too old to send one", func(t *testing.T) {
		t.Parallel()

		kubeClient := newFakePodExecClient()
		dialPodExec(t, newPodExecHandler(t, kubeClient), kubeSystemTarget, server.header(t, kubeSystemTarget, ""))

		assert.Equal(t, []kubernetes.ExecProcessParams{{Namespace: "kube-system", PodName: "coredns"}}, kubeClient.startedExecs())
	})

	t.Run("after a signed reason", func(t *testing.T) {
		t.Parallel()

		kubeClient := newFakePodExecClient()
		handler := newPodExecHandler(t, kubeClient)

		// The target rule refuses this exec, but the agent has accepted the reason.
		signed := httptest.NewRequest(http.MethodGet, kubeSystemTarget, nil)
		signed.Header = server.header(t, kubeSystemTarget, agentsign.ReasonKubectlShell)
		require.NotNil(t, handler.websocketPodExec(httptest.NewRecorder(), signed))

		r := httptest.NewRequest(http.MethodGet, kubeSystemTarget, nil)
		r.Header = server.header(t, kubeSystemTarget, "")
		herr := handler.websocketPodExec(httptest.NewRecorder(), r)

		require.NotNil(t, herr)
		assert.Equal(t, http.StatusForbidden, herr.StatusCode)
		assert.Empty(t, kubeClient.startedExecs())
	})
}

func TestWebsocketPodExec_Refused(t *testing.T) {
	t.Parallel()

	const (
		kubeSystemTarget = "/websocket/pod?namespace=kube-system&podName=coredns&containerName=coredns&command=sh"
		shellTarget      = "/websocket/pod?namespace=portainer&podName=kubectl-shell-admin-1&containerName=kubectl-shell&command=sh"
	)

	server := newPortainerServer(t)

	tests := []struct {
		name   string
		target string
		header http.Header
	}{
		{"kubectl-shell aimed at kube-system", kubeSystemTarget, server.header(t, kubeSystemTarget, agentsign.ReasonKubectlShell)},
		// A signed shell handshake replayed against another pod.
		{"kubectl-shell signature for another pod", kubeSystemTarget, server.header(t, shellTarget, agentsign.ReasonKubectlShell)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			kubeClient := newFakePodExecClient()
			r := httptest.NewRequest(http.MethodGet, tt.target, nil)
			r.Header = tt.header

			herr := newPodExecHandler(t, kubeClient).websocketPodExec(httptest.NewRecorder(), r)

			require.NotNil(t, herr)
			assert.Equal(t, http.StatusForbidden, herr.StatusCode)
			assert.Empty(t, kubeClient.startedExecs())
		})
	}
}
