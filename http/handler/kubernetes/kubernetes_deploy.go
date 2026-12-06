package kubernetes

import (
	"errors"
	"net/http"

	"github.com/portainer/agent/http/security"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

type (
	deployPayload struct {
		StackConfig string
		Namespace   string
	}

	deployResponse struct {
		Output string
	}
)

func (payload *deployPayload) Validate(r *http.Request) error {
	if payload.StackConfig == "" {
		return errors.New("Missing deployment config")
	}

	return nil
}

func (handler *Handler) kubernetesDeploy(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	body, err := security.ReadPrivilegedBody(rw, r)
	if err != nil {
		return httperror.BadRequest("Unable to read the request body", err)
	}

	identity, herr := handler.notaryService.ResolveKubernetesAPIIdentity(r, body)
	if herr != nil {
		return herr
	}

	var payload deployPayload
	if err := request.DecodeAndValidateJSONPayload(r, &payload); err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	output, err := handler.deploy(identity, payload)
	if err != nil {
		return httperror.InternalServerError("Failed deploying", err)
	}

	return response.JSON(rw, &deployResponse{Output: string(output)})
}

func (handler *Handler) deploy(identity security.KubernetesIdentity, payload deployPayload) ([]byte, error) {
	if identity.Privileged() {
		return handler.kubernetesDeployer.DeployRawConfigAsAgent(payload.StackConfig, payload.Namespace)
	}

	return handler.kubernetesDeployer.DeployRawConfig(identity.Token, payload.StackConfig, payload.Namespace)
}
