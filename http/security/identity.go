package security

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/portainer/agent"
	"github.com/portainer/portainer/pkg/agentsign"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"

	"github.com/rs/zerolog/log"
)

// maxPrivilegedBodyBytes caps the body the agent holds in memory to check a
// privileged request's signature.
const maxPrivilegedBodyBytes = 32 << 20

var errNoIdentity = errors.New("the request carries neither a Kubernetes service account token nor a privileged reason, or carries both")

var errShellReasonOutsideExec = errors.New("a shell reason only allows an exec into its shell pod")

const noIdentityMessage = "The request must carry either a user token or a privileged reason"

// KubernetesIdentity is who the agent acts as in Kubernetes for a request.
// Exactly one field is set: Token for the user the server sent the service
// account token of, or Reason for the agent's own service account.
type KubernetesIdentity struct {
	Token  string
	Reason agentsign.Reason
}

// Privileged reports whether the agent acts as its own service account.
func (id KubernetesIdentity) Privileged() bool {
	return id.Reason != ""
}

// ResolveKubernetesAPIIdentity is ResolveKubernetesIdentity for routes that
// act on the Kubernetes API in general. Only the admin and portainer reasons
// act as the agent there: a shell reason only covers an exec into its own
// shell pod.
func (service *NotaryService) ResolveKubernetesAPIIdentity(r *http.Request, body []byte) (KubernetesIdentity, *httperror.HandlerError) {
	identity, herr := service.ResolveKubernetesIdentity(r, body)
	if herr != nil {
		return KubernetesIdentity{}, herr
	}

	if identity.Privileged() && identity.Reason != agentsign.ReasonAdmin && identity.Reason != agentsign.ReasonPortainer {
		return KubernetesIdentity{}, httperror.Forbidden("Invalid privileged request", fmt.Errorf("%w: %q", errShellReasonOutsideExec, identity.Reason))
	}

	return identity, nil
}

// ResolveKubernetesIdentity returns the identity r asks the agent to act as.
// A privileged reason must carry a request signature of body, except in FIPS
// mode, where the agent has no key it trusts and accepts a known reason
// unsigned. A request with both a token and a reason is refused.
//
// A request with neither comes from a server too old to send an identity, and
// runs as the agent's own service account, until the agent accepts its first
// privileged reason. From then on the agent is strict and refuses it.
func (service *NotaryService) ResolveKubernetesIdentity(r *http.Request, body []byte) (KubernetesIdentity, *httperror.HandlerError) {
	token := r.Header.Get(agent.HTTPKubernetesSATokenHeaderName)
	reasonHeader := r.Header.Get(agentsign.ReasonHeader)

	if token == "" && reasonHeader == "" && !service.strict.Load() {
		return service.legacyServerIdentity(r), nil
	}

	if (token == "") == (reasonHeader == "") {
		return KubernetesIdentity{}, httperror.Forbidden(noIdentityMessage, errNoIdentity)
	}

	if token != "" {
		return KubernetesIdentity{Token: token}, nil
	}

	reason, err := service.privilegedReason(r, body)
	if err != nil {
		return KubernetesIdentity{}, httperror.Forbidden("Invalid privileged request", err)
	}

	if service.strict.CompareAndSwap(false, true) {
		log.Info().Msg("the Portainer server sends an identity on every request, refusing requests without one from now on")
	}

	log.Debug().Str("reason", string(reason)).Str("method", r.Method).Str("route", r.URL.Path).Msg("acting as the agent's own service account")

	return KubernetesIdentity{Reason: reason}, nil
}

// legacyServerIdentity is the identity of a request without one from a server
// that predates identities: the agent's own service account, as before.
func (service *NotaryService) legacyServerIdentity(r *http.Request) KubernetesIdentity {
	service.legacyServerWarning.Do(func() {
		log.Warn().Msg("acting as the agent's own service account for requests without an identity, because the Portainer server is too old to send one; upgrade Portainer")
	})

	log.Debug().Str("method", r.Method).Str("route", r.URL.Path).Msg("acting as the agent's own service account for a request without an identity")

	return KubernetesIdentity{Reason: agentsign.ReasonAdmin}
}

func (service *NotaryService) privilegedReason(r *http.Request, body []byte) (agentsign.Reason, error) {
	if !service.fipsMode {
		return service.VerifyRequestSignature(r, body)
	}

	reason, err := agentsign.ParseReason(r.Header.Get(agentsign.ReasonHeader))
	if err != nil {
		return "", err
	}

	service.unverifiedReasonWarning.Do(func() {
		log.Warn().Msg("accepting privileged reasons unverified, because FIPS mode leaves the agent no key it trusts")
	})

	return reason, nil
}

// ReadPrivilegedBody returns r's body, which a privileged request's signature
// covers, and puts it back on r for the handler. It reads nothing and returns
// nil for a request without a privileged reason.
func ReadPrivilegedBody(rw http.ResponseWriter, r *http.Request) ([]byte, error) {
	if r.Header.Get(agentsign.ReasonHeader) == "" {
		return nil, nil
	}

	body, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, maxPrivilegedBodyBytes))
	if err != nil {
		return nil, err
	}

	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil

	return body, nil
}
