package security

import (
	"errors"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/portainer/agent"
	"github.com/portainer/portainer/pkg/agentsign"
	"github.com/portainer/portainer/pkg/fips"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

var errNoTrustedKey = errors.New("request signatures need the standard signature check, which is off in FIPS mode")

type NotaryService struct {
	signatureService      agent.DigitalSignatureService
	signatureVerification bool
	fipsMode              bool

	// unverifiedReasonWarning logs, once per agent run, that FIPS mode
	// accepts privileged reasons unverified.
	unverifiedReasonWarning sync.Once

	// strict is set by the first privileged reason the agent accepts, which
	// only a server that sends an identity on every request can send. Until
	// then, a request without an identity comes from an older server and runs
	// as the agent's own service account. It is never unset.
	strict atomic.Bool

	// legacyServerWarning logs, once per agent run, that a request without an
	// identity ran as the agent's own service account.
	legacyServerWarning sync.Once
}

func NewNotaryService(signatureService agent.DigitalSignatureService, signatureVerification bool) *NotaryService {
	return newNotaryService(signatureService, signatureVerification, fips.FIPSMode())
}

func newNotaryService(signatureService agent.DigitalSignatureService, signatureVerification, fipsMode bool) *NotaryService {
	return &NotaryService{
		signatureVerification: signatureVerification && !fipsMode,
		signatureService:      signatureService,
		fipsMode:              fipsMode,
	}
}

func (service *NotaryService) DigitalSignatureVerification(next http.Handler) http.Handler {
	return httperror.LoggerHandler(func(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
		if service.signatureVerification {
			publicKeyHeaderValue := r.Header.Get(agent.HTTPPublicKeyHeaderName)
			signatureHeaderValue := r.Header.Get(agent.HTTPSignatureHeaderName)

			if publicKeyHeaderValue == "" || signatureHeaderValue == "" {
				return httperror.Forbidden("Missing request signature headers", errors.New("Unauthorized"))
			}

			valid, err := service.signatureService.VerifySignature(signatureHeaderValue, publicKeyHeaderValue)
			if err != nil {
				return httperror.Forbidden("Invalid request signature", err)
			} else if !valid {
				return httperror.Forbidden("Invalid request signature", errors.New("Unauthorized"))
			}
		}

		next.ServeHTTP(rw, r)

		return nil
	})
}

// VerifyRequestSignature checks r's per-request signature of body, made with
// the key DigitalSignatureVerification trusted for the same request, and
// returns the reason the signature names.
func (service *NotaryService) VerifyRequestSignature(r *http.Request, body []byte) (agentsign.Reason, error) {
	if !service.signatureVerification {
		return "", errNoTrustedKey
	}

	key, err := service.signatureService.PublicKey(r.Header.Get(agent.HTTPPublicKeyHeaderName))
	if err != nil {
		return "", err
	}

	return agentsign.Verify(r, body, key)
}
