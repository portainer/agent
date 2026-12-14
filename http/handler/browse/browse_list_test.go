package browse

import (
	"net/http"
	"testing"

	"github.com/portainer/agent/constants"
	apifilesystem "github.com/portainer/portainer/api/filesystem"
	"github.com/stretchr/testify/require"
)

// stubGetVolumeMountpoint stubs getVolumeMountpointFunc for the duration of
// the test and restores the original via t.Cleanup.
func stubGetVolumeMountpoint(t *testing.T, mountpoint string, err error) {
	t.Helper()
	orig := getVolumeMountpointFunc
	getVolumeMountpointFunc = func(string) (string, error) { return mountpoint, err }
	t.Cleanup(func() { getVolumeMountpointFunc = orig })
}

func TestResolveVolumeDir_RootlessDocker_FallsBackToDefaultPath(t *testing.T) {
	// Reproduces C9S-237: Docker reports a Mountpoint rooted at a non-default
	// data root (e.g. rootless Docker's per-user data dir), which is never
	// reachable inside the agent container, and no /host bind mount exists
	// either. The container does, however, have the volumes directory
	// bind-mounted at the legacy default SystemVolumePath, so resolution
	// must fall back to it instead of failing with "Volume path not mounted".
	stubGetVolumeMountpoint(t, "/home/docker/.local/share/docker/volumes/test_volume/_data", nil)

	got, err := resolveVolumeDir("test_volume")
	require.NoError(t, err)
	require.Equal(t, apifilesystem.JoinPaths(constants.SystemVolumePath, "test_volume", "_data"), got)
}

func TestResolveVolumeDir_MountpointLookupFails_FallsBackToDefaultPath(t *testing.T) {
	stubGetVolumeMountpoint(t, "", assertAnError)

	got, err := resolveVolumeDir("test_volume")
	require.NoError(t, err)
	require.Equal(t, apifilesystem.JoinPaths(constants.SystemVolumePath, "test_volume", "_data"), got)
}

func TestResolveVolumeDir_MountpointResolves_UsesResolvedPath(t *testing.T) {
	dir := t.TempDir()
	stubGetVolumeMountpoint(t, dir, nil)

	got, err := resolveVolumeDir("test_volume")
	require.NoError(t, err)
	require.Equal(t, dir, got)
}

var assertAnError = &browseError{"docker inspect failed"}

func TestBrowseListV1_PathTraversal_Returns400(t *testing.T) {
	h := newTestHandler(t, t.TempDir())
	rr := serveV1Route("/v1/browse/{id}/ls", "/v1/browse/my_vol/ls?path=../etc", http.MethodGet, nil, h.browseListV1)

	require.Equal(t, http.StatusBadRequest, rr.Code)
}
