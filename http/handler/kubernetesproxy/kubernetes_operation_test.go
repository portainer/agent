package kubernetesproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/portainer/agent"
	agentcrypto "github.com/portainer/agent/crypto"
	"github.com/portainer/agent/http/security"
	cecrypto "github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/pkg/agentsign"
	"github.com/portainer/portainer/pkg/fips"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const patchBody = `{"metadata":{"labels":{"team":"a"}}}`

type forwarded struct {
	authorization string
	body          string
}

// TestKubernetesOperation is not parallel: it points serviceAccountTokenFile
// at a test file.
func TestKubernetesOperation(t *testing.T) {
	fips.InitFIPS(false)

	tokenFile := filesystem.JoinPaths(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("agent-token"), 0o600))
	original := serviceAccountTokenFile
	t.Cleanup(func() { serviceAccountTokenFile = original })
	serviceAccountTokenFile = tokenFile

	signer := cecrypto.NewECDSAService("")
	_, _, err := signer.GenerateKeyPair()
	require.NoError(t, err)

	newRequest := func(t *testing.T) *http.Request {
		r := httptest.NewRequest(http.MethodPatch, "/kubernetes/api/v1/namespaces/default", strings.NewReader(patchBody))
		signature, err := signer.CreateSignature(agent.PortainerAgentSignatureMessage)
		require.NoError(t, err)
		r.Header.Set(agent.HTTPPublicKeyHeaderName, signer.EncodedPublicKey())
		r.Header.Set(agent.HTTPSignatureHeaderName, signature)

		return r
	}

	tests := []struct {
		name     string
		request  func(t *testing.T) *http.Request
		wantCode int
		want     *forwarded
	}{
		{"user token", func(t *testing.T) *http.Request {
			r := newRequest(t)
			r.Header.Set(agent.HTTPKubernetesSATokenHeaderName, "user-token")
			return r
		}, http.StatusOK, &forwarded{authorization: "Bearer user-token", body: patchBody}},
		{"signed admin reason", func(t *testing.T) *http.Request {
			r := newRequest(t)
			require.NoError(t, signer.SignRequest(r, []byte(patchBody), agentsign.ReasonAdmin))
			return r
		}, http.StatusOK, &forwarded{authorization: "Bearer agent-token", body: patchBody}},
		{"signed kubectl-shell reason", func(t *testing.T) *http.Request {
			r := newRequest(t)
			require.NoError(t, signer.SignRequest(r, []byte(patchBody), agentsign.ReasonKubectlShell))
			return r
		}, http.StatusForbidden, nil},
		{"neither token nor reason, from a server too old to send one", newRequest, http.StatusOK, &forwarded{authorization: "Bearer agent-token", body: patchBody}},
		{"admin reason signed for another body", func(t *testing.T) *http.Request {
			r := newRequest(t)
			require.NoError(t, signer.SignRequest(r, []byte(`{}`), agentsign.ReasonAdmin))
			return r
		}, http.StatusForbidden, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got *forwarded
			h := NewHandler(security.NewNotaryService(agentcrypto.NewECDSAService(""), true))
			h.kubernetesProxy = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				got = &forwarded{authorization: r.Header.Get("Authorization"), body: string(body)}
			})

			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, tt.request(t))

			assert.Equal(t, tt.wantCode, rr.Code)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Once a signed reason shows the server sends identities, the agent refuses a
// request without one. Not parallel: it points serviceAccountTokenFile at a
// test file.
func TestKubernetesOperation_NoIdentityAfterSignedReasonRefused(t *testing.T) {
	fips.InitFIPS(false)

	tokenFile := filesystem.JoinPaths(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("agent-token"), 0o600))
	original := serviceAccountTokenFile
	t.Cleanup(func() { serviceAccountTokenFile = original })
	serviceAccountTokenFile = tokenFile

	signer := cecrypto.NewECDSAService("")
	_, _, err := signer.GenerateKeyPair()
	require.NoError(t, err)

	newRequest := func(t *testing.T) *http.Request {
		r := httptest.NewRequest(http.MethodPatch, "/kubernetes/api/v1/namespaces/default", strings.NewReader(patchBody))
		signature, err := signer.CreateSignature(agent.PortainerAgentSignatureMessage)
		require.NoError(t, err)
		r.Header.Set(agent.HTTPPublicKeyHeaderName, signer.EncodedPublicKey())
		r.Header.Set(agent.HTTPSignatureHeaderName, signature)

		return r
	}

	forwardedCount := 0
	h := NewHandler(security.NewNotaryService(agentcrypto.NewECDSAService(""), true))
	h.kubernetesProxy = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwardedCount++ })

	signed := newRequest(t)
	require.NoError(t, signer.SignRequest(signed, []byte(patchBody), agentsign.ReasonAdmin))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, signed)
	require.Equal(t, http.StatusOK, rr.Code)

	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, newRequest(t))

	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.Equal(t, 1, forwardedCount, "only the signed request may reach the API server")
}

// An empty token file must not become an empty bearer token, which the API
// server would take as the anonymous user. Not parallel: it points
// serviceAccountTokenFile at a test file.
func TestKubernetesOperation_EmptyAgentTokenRefused(t *testing.T) {
	fips.InitFIPS(false)

	tokenFile := filesystem.JoinPaths(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, nil, 0o600))
	original := serviceAccountTokenFile
	t.Cleanup(func() { serviceAccountTokenFile = original })
	serviceAccountTokenFile = tokenFile

	signer := cecrypto.NewECDSAService("")
	_, _, err := signer.GenerateKeyPair()
	require.NoError(t, err)

	r := httptest.NewRequest(http.MethodPatch, "/kubernetes/api/v1/namespaces/default", strings.NewReader(patchBody))
	signature, err := signer.CreateSignature(agent.PortainerAgentSignatureMessage)
	require.NoError(t, err)
	r.Header.Set(agent.HTTPPublicKeyHeaderName, signer.EncodedPublicKey())
	r.Header.Set(agent.HTTPSignatureHeaderName, signature)
	require.NoError(t, signer.SignRequest(r, []byte(patchBody), agentsign.ReasonAdmin))

	forwarded := false
	h := NewHandler(security.NewNotaryService(agentcrypto.NewECDSAService(""), true))
	h.kubernetesProxy = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded = true })

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)

	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.False(t, forwarded, "the request must not reach the API server")
}
