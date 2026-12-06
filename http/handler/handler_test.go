package handler

import (
	"context"
	"crypto/ecdsa"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/portainer/agent"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/pkg/fips"
	"github.com/portainer/portainer/pkg/libhttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsLocalRequestAllowsLoopback(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	r.RemoteAddr = "127.0.0.1:43210"

	assert.True(t, libhttp.IsLocalRequest(r))
}

func TestIsLocalRequestAllowsSelfDialToBoundAddress(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	r.RemoteAddr = "10.0.0.5:43210"
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 9001}))

	assert.True(t, libhttp.IsLocalRequest(r))
}

func TestIsLocalRequestRejectsRemotePeer(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/metrics", nil)
	r.RemoteAddr = "10.0.0.6:43210"
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 9001}))

	assert.False(t, libhttp.IsLocalRequest(r))
}

type acceptAllSignatures struct{}

func (acceptAllSignatures) IsAssociated() bool { return true }

func (acceptAllSignatures) VerifySignature(_, _ string) (bool, error) { return true, nil }

func (acceptAllSignatures) PublicKey(_ string) (*ecdsa.PublicKey, error) { return nil, nil }

func TestBrowseRoutesAreServedOnlyOnDocker(t *testing.T) {
	fips.InitFIPS(false)

	file := filesystem.JoinPaths(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("agent-token"), 0o600))

	tests := []struct {
		name       string
		platform   agent.ContainerPlatform
		path       string
		wantStatus int
	}{
		{name: "Kubernetes agent does not serve the file browser", platform: agent.PlatformKubernetes, path: "/browse/get", wantStatus: http.StatusNotFound},
		{name: "Kubernetes agent does not serve the v2 file browser", platform: agent.PlatformKubernetes, path: "/v2/browse/get", wantStatus: http.StatusNotFound},
		{name: "Kubernetes agent does not serve the v1 file browser", platform: agent.PlatformKubernetes, path: "/v1/browse/volume/get", wantStatus: http.StatusNotFound},
		{name: "Docker agent serves the v2 file browser", platform: agent.PlatformDocker, path: "/v2/browse/get", wantStatus: http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := NewHandler(&Config{
				SignatureService:  acceptAllSignatures{},
				ContainerPlatform: test.platform,
			})

			r := httptest.NewRequest(http.MethodGet, test.path+"?path="+url.QueryEscape(file), nil)
			r.Header.Set(agent.HTTPPublicKeyHeaderName, "key")
			r.Header.Set(agent.HTTPSignatureHeaderName, "signature")
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, r)

			assert.Equal(t, test.wantStatus, rr.Code)
		})
	}
}
