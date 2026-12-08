package security

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/portainer/agent"
	agentcrypto "github.com/portainer/agent/crypto"
	"github.com/portainer/agent/kubernetes"
	cecrypto "github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/pkg/agentsign"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

const deployBody = `{"StackConfig":"apiVersion: v1\nkind: Namespace"}`

// newSigner returns the Portainer server's signer, and a request to path that
// carries the standard agent signature every request from Portainer carries.
func newSigner(t *testing.T) (*cecrypto.ECDSAService, func(path, body string) *http.Request) {
	t.Helper()

	signer := cecrypto.NewECDSAService("")
	_, _, err := signer.GenerateKeyPair()
	require.NoError(t, err)

	return signer, func(path, body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))

		signature, err := signer.CreateSignature(agent.PortainerAgentSignatureMessage)
		require.NoError(t, err)
		r.Header.Set(agent.HTTPPublicKeyHeaderName, signer.EncodedPublicKey())
		r.Header.Set(agent.HTTPSignatureHeaderName, signature)

		return r
	}
}

// trustSigner pins signer's key in notary, the way the agent trusts the first
// server whose standard signature verifies.
func trustSigner(t *testing.T, notary *NotaryService, signer *cecrypto.ECDSAService) {
	t.Helper()

	signature, err := signer.CreateSignature(agent.PortainerAgentSignatureMessage)
	require.NoError(t, err)

	valid, err := notary.signatureService.VerifySignature(signature, signer.EncodedPublicKey())
	require.NoError(t, err)
	require.True(t, valid)
}

func TestResolveKubernetesIdentity(t *testing.T) {
	t.Parallel()

	signer, newRequest := newSigner(t)
	otherSigner, otherRequest := newSigner(t)
	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, false)
	// The subtests run in parallel, so start strict rather than depend on
	// which of them switches the agent first.
	notary.strict.Store(true)

	trustSigner(t, notary, signer)

	tests := []struct {
		name    string
		request func(t *testing.T) *http.Request
		want    KubernetesIdentity
	}{
		{"user token", func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/api/v1/pods", "")
			r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")
			return r
		}, KubernetesIdentity{Token: "user-token"}},
		{"signed admin reason", func(t *testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			require.NoError(t, signer.SignRequest(r, []byte(deployBody), agentsign.ReasonAdmin))
			return r
		}, KubernetesIdentity{Reason: agentsign.ReasonAdmin}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, herr := notary.ResolveKubernetesIdentity(tt.request(t), []byte(deployBody))
			require.Nil(t, herr)
			assert.Equal(t, tt.want, got)
		})
	}

	refused := []struct {
		name    string
		request func(t *testing.T) *http.Request
		message string
	}{
		{"neither token nor reason", func(*testing.T) *http.Request {
			return newRequest("/kubernetes/api/v1/pods", "")
		}, noIdentityMessage},
		{"token and reason", func(t *testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			require.NoError(t, signer.SignRequest(r, []byte(deployBody), agentsign.ReasonAdmin))
			r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")
			return r
		}, noIdentityMessage},
		{"unsigned reason", func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonAdmin))
			return r
		}, "Invalid privileged request"},
		{"signature from another server's key", func(t *testing.T) *http.Request {
			r := otherRequest("/kubernetes/stack", deployBody)
			require.NoError(t, otherSigner.SignRequest(r, []byte(deployBody), agentsign.ReasonAdmin))
			return r
		}, "Invalid privileged request"},
		{"reason changed after signing", func(t *testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			require.NoError(t, signer.SignRequest(r, []byte(deployBody), agentsign.ReasonKubectlShell))
			r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonAdmin))
			return r
		}, "Invalid privileged request"},
		{"unknown reason", func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			r.Header.Set(agentsign.ReasonHeader, "filtered-read")
			return r
		}, "Invalid privileged request"},
	}

	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, herr := notary.ResolveKubernetesIdentity(tt.request(t), []byte(deployBody))
			require.NotNil(t, herr)
			assert.Equal(t, http.StatusForbidden, herr.StatusCode)
			assert.Contains(t, herr.Message, tt.message)
		})
	}
}

// FIPS mode leaves the agent no key it trusts, so it takes a known reason
// unsigned, and still needs exactly one of token or reason.
func TestResolveKubernetesIdentity_FIPS(t *testing.T) {
	t.Parallel()

	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, true)
	notary.strict.Store(true)

	tests := []struct {
		name       string
		token      string
		reason     string
		want       KubernetesIdentity
		wantStatus int
	}{
		{"unsigned admin reason", "", string(agentsign.ReasonAdmin), KubernetesIdentity{Reason: agentsign.ReasonAdmin}, 0},
		{"user token", "user-token", "", KubernetesIdentity{Token: "user-token"}, 0},
		{"unknown reason", "", "filtered-read", KubernetesIdentity{}, http.StatusForbidden},
		{"neither token nor reason", "", "", KubernetesIdentity{}, http.StatusForbidden},
		{"token and reason", "user-token", string(agentsign.ReasonAdmin), KubernetesIdentity{}, http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequest(http.MethodGet, "/kubernetes/api/v1/pods", nil)
			if tt.token != "" {
				r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, tt.token)
			}
			if tt.reason != "" {
				r.Header.Set(agentsign.ReasonHeader, tt.reason)
			}

			got, herr := notary.ResolveKubernetesIdentity(r, nil)
			if tt.wantStatus != 0 {
				require.NotNil(t, herr)
				assert.Equal(t, tt.wantStatus, herr.StatusCode)
				return
			}

			require.Nil(t, herr)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A shell reason only covers an exec into its own shell pod, so routes that act
// on the Kubernetes API in general refuse it, signed or not.
func TestResolveKubernetesAPIIdentity(t *testing.T) {
	t.Parallel()

	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, true)

	tests := []struct {
		reason string
		token  string
		want   KubernetesIdentity
	}{
		{reason: string(agentsign.ReasonAdmin), want: KubernetesIdentity{Reason: agentsign.ReasonAdmin}},
		{reason: string(agentsign.ReasonPortainer), want: KubernetesIdentity{Reason: agentsign.ReasonPortainer}},
		{token: "user-token", want: KubernetesIdentity{Token: "user-token"}},
		{reason: string(agentsign.ReasonKubectlShell)},
		{reason: string(agentsign.ReasonNodeShell)},
	}

	for _, tt := range tests {
		t.Run(tt.reason+tt.token, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequest(http.MethodGet, "/kubernetes/api/v1/secrets", nil)
			if tt.token != "" {
				r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, tt.token)
			}
			if tt.reason != "" {
				r.Header.Set(agentsign.ReasonHeader, tt.reason)
			}

			got, herr := notary.ResolveKubernetesAPIIdentity(r, nil)
			if tt.want == (KubernetesIdentity{}) {
				require.NotNil(t, herr)
				assert.Equal(t, http.StatusForbidden, herr.StatusCode)
				require.ErrorIs(t, herr.Err, errShellReasonOutsideExec)
				return
			}

			require.Nil(t, herr)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A server older than identities sends none, so the agent serves such a
// request as its own service account until it accepts a privileged reason,
// which only a newer server sends. From then on it refuses the request.
func TestResolveKubernetesIdentity_LegacyServer(t *testing.T) {
	t.Parallel()

	signer, newRequest := newSigner(t)
	noIdentity := func() *http.Request { return newRequest("/kubernetes/api/v1/pods", "") }

	signedAdmin := func(t *testing.T) *http.Request {
		r := newRequest("/kubernetes/stack", deployBody)
		require.NoError(t, signer.SignRequest(r, []byte(deployBody), agentsign.ReasonAdmin))
		return r
	}

	tests := []struct {
		name        string
		fipsMode    bool
		first       func(t *testing.T) *http.Request
		firstServed bool
		wantStrict  bool
	}{
		{"fresh agent", false, nil, false, false},
		{"after a user token", false, func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/api/v1/pods", "")
			r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")
			return r
		}, true, false},
		{"after a reason signed for another body", false, func(t *testing.T) *http.Request {
			r := newRequest("/kubernetes/stack", deployBody)
			require.NoError(t, signer.SignRequest(r, []byte(`{}`), agentsign.ReasonAdmin))
			return r
		}, false, false},
		{"after a token and a reason together", false, func(t *testing.T) *http.Request {
			r := signedAdmin(t)
			r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")
			return r
		}, false, false},
		{"after a signed reason", false, signedAdmin, true, true},
		{"FIPS after an unknown reason", true, func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/api/v1/pods", "")
			r.Header.Set(agentsign.ReasonHeader, "filtered-read")
			return r
		}, false, false},
		{"FIPS after a known reason", true, func(*testing.T) *http.Request {
			r := newRequest("/kubernetes/api/v1/pods", "")
			r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonPortainer))
			return r
		}, true, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			notary := newNotaryService(agentcrypto.NewECDSAService(""), true, tt.fipsMode)
			trustSigner(t, notary, signer)

			if tt.first != nil {
				_, herr := notary.ResolveKubernetesIdentity(tt.first(t), []byte(deployBody))
				assert.Equal(t, tt.firstServed, herr == nil)
			}

			// Twice, to show a legacy request does not switch the agent itself.
			for range 2 {
				got, herr := notary.ResolveKubernetesIdentity(noIdentity(), nil)
				if tt.wantStrict {
					require.NotNil(t, herr)
					assert.Equal(t, http.StatusForbidden, herr.StatusCode)
					require.ErrorIs(t, herr.Err, errNoIdentity)
					continue
				}

				require.Nil(t, herr)
				assert.Equal(t, KubernetesIdentity{Reason: agentsign.ReasonAdmin}, got)
			}
		})
	}
}

// Not parallel: it swaps the global logger.
func TestResolveKubernetesIdentity_LegacyServerWarnsOnce(t *testing.T) {
	var logs bytes.Buffer
	original := log.Logger
	t.Cleanup(func() { log.Logger = original })
	log.Logger = zerolog.New(&logs).Level(zerolog.WarnLevel)

	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, false)

	for range 3 {
		_, herr := notary.ResolveKubernetesIdentity(httptest.NewRequest(http.MethodGet, "/kubernetes/api/v1/pods", nil), nil)
		require.Nil(t, herr)
	}

	assert.Equal(t, 1, strings.Count(logs.String(), "too old to send one"))
}

// The FIPS warning would otherwise repeat on every request of a kubectl shell
// session, so the agent logs it once. Not parallel: it swaps the global logger.
func TestResolveKubernetesIdentity_FIPSWarnsOnce(t *testing.T) {
	var logs bytes.Buffer
	original := log.Logger
	t.Cleanup(func() { log.Logger = original })
	log.Logger = zerolog.New(&logs).Level(zerolog.WarnLevel)

	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, true)

	for range 3 {
		r := httptest.NewRequest(http.MethodGet, "/kubernetes/api/v1/pods", nil)
		r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonAdmin))

		_, herr := notary.ResolveKubernetesIdentity(r, nil)
		require.Nil(t, herr)
	}

	assert.Equal(t, 1, strings.Count(logs.String(), "unverified"))
}

// The shell target rule is the only control on an unsigned kubectl-shell
// reason in FIPS mode, so it must refuse a pod outside the user's shell.
func TestResolveKubernetesIdentity_FIPSKubectlShellOutsideTheShellRefused(t *testing.T) {
	t.Parallel()

	notary := newNotaryService(agentcrypto.NewECDSAService(""), true, true)
	pods := fake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "coredns"}}).CoreV1()

	r := httptest.NewRequest(http.MethodGet, "/websocket/pod?namespace=kube-system&podName=coredns&containerName=coredns&command=sh", nil)
	r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonKubectlShell))

	identity, herr := notary.ResolveKubernetesIdentity(r, nil)
	require.Nil(t, herr)

	err := kubernetes.CheckExecTargetWith(t.Context(), pods, identity.Reason, "kube-system", "coredns")
	require.ErrorIs(t, err, kubernetes.ErrExecTargetRefused)
}

func TestReadPrivilegedBody(t *testing.T) {
	t.Parallel()

	t.Run("privileged request", func(t *testing.T) {
		t.Parallel()

		r := httptest.NewRequest(http.MethodPost, "/kubernetes/stack", strings.NewReader(deployBody))
		r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonAdmin))

		body, err := ReadPrivilegedBody(httptest.NewRecorder(), r)
		require.NoError(t, err)
		assert.JSONEq(t, deployBody, string(body))

		restored, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.JSONEq(t, deployBody, string(restored))
		assert.Equal(t, int64(len(deployBody)), r.ContentLength)
	})

	t.Run("user request", func(t *testing.T) {
		t.Parallel()

		r := httptest.NewRequest(http.MethodPost, "/kubernetes/stack", strings.NewReader(deployBody))
		r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")

		body, err := ReadPrivilegedBody(httptest.NewRecorder(), r)
		require.NoError(t, err)
		assert.Nil(t, body)

		unread, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.JSONEq(t, deployBody, string(unread))
	})

	t.Run("body over the cap", func(t *testing.T) {
		t.Parallel()

		r := httptest.NewRequest(http.MethodPost, "/kubernetes/stack", strings.NewReader(strings.Repeat("a", maxPrivilegedBodyBytes+1)))
		r.Header.Set(agentsign.ReasonHeader, string(agentsign.ReasonAdmin))

		_, err := ReadPrivilegedBody(httptest.NewRecorder(), r)
		require.Error(t, err)
	})
}
