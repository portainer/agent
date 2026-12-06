package kubernetes

import (
	"net/http"

	"github.com/gorilla/mux"
	"github.com/portainer/agent/exec"
	"github.com/portainer/agent/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
)

// Handler is the HTTP handler used to handle volume browsing operations.
type Handler struct {
	*mux.Router
	kubernetesDeployer *exec.KubernetesDeployer
	notaryService      *security.NotaryService
}

// NewHandler returns a pointer to an Handler
func NewHandler(notaryService *security.NotaryService, kubernetesDeployer *exec.KubernetesDeployer) *Handler {
	h := &Handler{
		Router:             mux.NewRouter(),
		kubernetesDeployer: kubernetesDeployer,
		notaryService:      notaryService,
	}

	h.Handle("/kubernetes/stack",
		notaryService.DigitalSignatureVerification(httperror.LoggerHandler(h.kubernetesDeploy))).Methods(http.MethodPost)

	return h
}
