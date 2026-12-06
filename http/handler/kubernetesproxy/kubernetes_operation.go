package kubernetesproxy

import (
	"errors"
	"net/http"
	"os"

	"github.com/portainer/agent/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// serviceAccountTokenFile holds the agent's own service account token. Tests
// point it elsewhere.
var serviceAccountTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

var errEmptyAgentToken = errors.New("the agent's service account token file is empty")

func (handler *Handler) kubernetesOperation(rw http.ResponseWriter, request *http.Request) *httperror.HandlerError {
	// If DEV_KUBECONFIG_PATH is set, use kubeconfig for authentication (development mode)
	if os.Getenv("DEV_KUBECONFIG_PATH") != "" {
		http.StripPrefix("/kubernetes", handler.kubernetesProxy).ServeHTTP(rw, request)

		return nil
	}

	body, err := security.ReadPrivilegedBody(rw, request)
	if err != nil {
		return httperror.BadRequest("Unable to read the request body", err)
	}

	identity, herr := handler.notaryService.ResolveKubernetesAPIIdentity(request, body)
	if herr != nil {
		return herr
	}

	token := identity.Token
	if identity.Privileged() {
		agentToken, err := os.ReadFile(serviceAccountTokenFile)
		if err != nil {
			return httperror.InternalServerError("Unable to read service account token file", err)
		}

		// An empty bearer token would reach the API server as the anonymous user.
		if len(agentToken) == 0 {
			return httperror.InternalServerError("Unable to read service account token file", errEmptyAgentToken)
		}

		token = string(agentToken)
	}

	request.Header.Set("Authorization", "Bearer "+token)
	http.StripPrefix("/kubernetes", handler.kubernetesProxy).ServeHTTP(rw, request)

	return nil
}
