package browse

import (
	"net/http"

	"github.com/portainer/agent/filesystem"
	"github.com/portainer/portainer/api/logs"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
)

// GET request on /browse/get?volumeID=:id&path=:path
func (handler *Handler) browseGet(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID, _ := request.RetrieveQueryParameter(r, "volumeID", true)
	path, err := request.RetrieveQueryParameter(r, "path", false)
	if err != nil {
		return httperror.BadRequest("Invalid query parameter: path", err)
	}

	if volumeID != "" {
		return serveVolumeFile(rw, r, volumeID, path)
	}

	fileDetails, err := filesystem.OpenFile(path)
	if err != nil {
		return httperror.InternalServerError("Unable to open file", err)
	}
	serveFile(rw, r, fileDetails)

	return nil
}

// GET request on /v1/browse/:id/get?path=:path
func (handler *Handler) browseGetV1(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID, err := request.RetrieveRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid volume identifier route variable", err)
	}

	path, err := request.RetrieveQueryParameter(r, "path", false)
	if err != nil {
		return httperror.BadRequest("Invalid query parameter: path", err)
	}

	return serveVolumeFile(rw, r, volumeID, path)
}

func serveVolumeFile(rw http.ResponseWriter, r *http.Request, volumeID, browsePath string) *httperror.HandlerError {
	root, name, herr := openVolume(volumeID, browsePath)
	if herr != nil {
		return herr
	}
	defer logs.CloseAndLogErr(root)

	fileDetails, err := filesystem.OpenFileInRoot(root, name)
	if err != nil {
		return httperror.InternalServerError("Unable to open file", err)
	}
	serveFile(rw, r, fileDetails)

	return nil
}

func serveFile(rw http.ResponseWriter, r *http.Request, fileDetails *filesystem.FileDetails) {
	defer logs.CloseAndLogErr(fileDetails.File)

	rw.Header().Set("Content-Disposition", "attachment; filename=\""+fileDetails.BasePath+"\"")
	http.ServeContent(rw, r, fileDetails.BasePath, fileDetails.ModTime, fileDetails.File)
}
