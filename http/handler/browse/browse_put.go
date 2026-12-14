package browse

import (
	"errors"
	"net/http"

	"github.com/portainer/agent/filesystem"
	"github.com/portainer/portainer/api/logs"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

type browsePutPayload struct {
	Path     string
	Filename string
	File     []byte
}

func (payload *browsePutPayload) Validate(r *http.Request) error {
	path, err := request.RetrieveMultiPartFormValue(r, "Path", false)
	if err != nil {
		return errors.New("invalid file path")
	}
	payload.Path = path

	file, filename, err := request.RetrieveMultiPartFormFile(r, "file")
	if err != nil {
		return errors.New("invalid uploaded file")
	}
	payload.File = file
	payload.Filename = filename

	return nil
}

// POST request on /browse/put?volumeID=:id
func (handler *Handler) browsePut(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID := r.URL.Query().Get("volumeID")

	file, fileheader, err := r.FormFile("file")
	if err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}
	defer logs.CloseAndLogErr(file)

	paths := r.Form["Path"]
	if len(paths) == 0 {
		return httperror.BadRequest("Invalid request payload", errors.New("invalid file path"))
	}
	dir := paths[0]

	if volumeID == "" {
		if err := filesystem.WriteBigFile(dir, fileheader.Filename, file, 0755); err != nil {
			return httperror.InternalServerError("Error saving file to disk", err)
		}

		return response.Empty(rw)
	}

	root, name, herr := openVolume(volumeID, dir)
	if herr != nil {
		return herr
	}
	defer logs.CloseAndLogErr(root)

	if err := filesystem.WriteBigFileInRoot(root, name, fileheader.Filename, file); err != nil {
		return httperror.InternalServerError("Error saving file to disk", err)
	}

	return response.Empty(rw)
}

// POST request on /v1/browse/:id/put
func (handler *Handler) browsePutV1(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID, err := request.RetrieveRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid volume identifier route variable", err)
	}

	var payload browsePutPayload
	err = payload.Validate(r)
	if err != nil {
		return httperror.BadRequest("Invalid request payload", err)
	}

	root, dir, herr := openVolume(volumeID, payload.Path)
	if herr != nil {
		return herr
	}
	defer logs.CloseAndLogErr(root)

	if err := filesystem.WriteFileInRoot(root, dir, payload.Filename, payload.File, 0755); err != nil {
		return httperror.InternalServerError("Error saving file to disk", err)
	}

	return response.Empty(rw)
}
