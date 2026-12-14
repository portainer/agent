package browse

import (
	"errors"
	"net/http"
	"os"

	"github.com/portainer/agent/docker"
	"github.com/portainer/agent/filesystem"
	"github.com/portainer/portainer/api/logs"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/portainer/portainer/pkg/libhttp/request"
	"github.com/portainer/portainer/pkg/libhttp/response"
)

// GET request on /browse/ls?volumeID=:id&path=:path
func (handler *Handler) browseList(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID, _ := request.RetrieveQueryParameter(r, "volumeID", true)
	filePath, err := request.RetrieveQueryParameter(r, "path", false)
	if err != nil {
		return httperror.BadRequest("Invalid query parameter: path", err)
	}

	if volumeID != "" {
		return listVolumeDirectory(rw, volumeID, filePath)
	}

	files, err := filesystem.ListFilesInsideDirectory(filePath)
	if err != nil {
		return httperror.InternalServerError("Unable to list files inside specified directory", err)
	}

	return response.JSON(rw, files)
}

// GET request on /v1/browse/:id/ls?path=:path
func (handler *Handler) browseListV1(rw http.ResponseWriter, r *http.Request) *httperror.HandlerError {
	volumeID, err := request.RetrieveRouteVariableValue(r, "id")
	if err != nil {
		return httperror.BadRequest("Invalid volume identifier route variable", err)
	}

	filePath, err := request.RetrieveQueryParameter(r, "path", false)
	if err != nil {
		return httperror.BadRequest("Invalid query parameter: path", err)
	}

	return listVolumeDirectory(rw, volumeID, filePath)
}

func listVolumeDirectory(rw http.ResponseWriter, volumeID, browsePath string) *httperror.HandlerError {
	root, name, herr := openVolume(volumeID, browsePath)
	if herr != nil {
		return herr
	}
	defer logs.CloseAndLogErr(root)

	files, err := filesystem.ListFilesInRootDirectory(root, name)
	if err != nil {
		return httperror.InternalServerError("Unable to list files inside specified directory", err)
	}

	return response.JSON(rw, files)
}

// getVolumeMountpointFunc is a package-level indirection to allow tests to stub
// the Docker volume mountpoint lookup without a live Docker daemon.
var getVolumeMountpointFunc = docker.GetVolumeMountpoint

// resolveVolumeDir returns the host-accessible path of a volume's data directory,
// falling back to the legacy default path if the Docker-reported mountpoint isn't reachable.
func resolveVolumeDir(volumeID string) (string, error) {
	mountpoint, err := getVolumeMountpointFunc(volumeID)
	if err != nil || mountpoint == "" {
		return filesystem.DefaultVolumeDir(volumeID), nil
	}

	dir, err := filesystem.VolumeDirFromMountpoint(mountpoint)
	if errors.Is(err, filesystem.ErrSystemVolumePathNotMounted) {
		return filesystem.DefaultVolumeDir(volumeID), nil
	}

	return dir, err
}

// openVolume opens the volume directory as a root that confines every
// operation to it, and returns browsePath relative to that root.
func openVolume(volumeID, browsePath string) (*os.Root, string, *httperror.HandlerError) {
	name, err := filesystem.VolumeRelativePath(browsePath)
	if err != nil {
		return nil, "", httperror.BadRequest("Invalid path", err)
	}

	dir, err := resolveVolumeDirFunc(volumeID)
	if err != nil {
		if errors.Is(err, filesystem.ErrSystemVolumePathNotMounted) {
			return nil, "", httperror.InternalServerError("Volume path not mounted", err)
		}
		return nil, "", httperror.BadRequest("Invalid volume", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", httperror.InternalServerError("Unable to open volume", err)
	}

	return root, name, nil
}
