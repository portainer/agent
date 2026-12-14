package browse

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gorilla/mux"
	cefilesystem "github.com/portainer/portainer/api/filesystem"
	httperror "github.com/portainer/portainer/pkg/libhttp/error"
	"github.com/stretchr/testify/require"
)

const outsideSecret = "secret outside the volume"

// newVolumeWithEscapingSymlinks creates a volume directory holding two symlinks
// to a directory outside it: "link" points at the outside directory and
// "secret" points at a file inside it. It returns the volume and outside directories.
func newVolumeWithEscapingSymlinks(t *testing.T) (string, string) {
	t.Helper()

	volumeDir := t.TempDir()
	outsideDir := t.TempDir()

	outsideFile := cefilesystem.JoinPaths(outsideDir, "secret.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte(outsideSecret), 0o600))
	require.NoError(t, os.Symlink(outsideDir, cefilesystem.JoinPaths(volumeDir, "link")))
	require.NoError(t, os.Symlink(outsideFile, cefilesystem.JoinPaths(volumeDir, "secret")))

	stubVolumeDir(t, volumeDir)

	return volumeDir, outsideDir
}

func newSymlinkTestRouter() *mux.Router {
	h := &Handler{Router: mux.NewRouter()}
	r := mux.NewRouter()
	r.Handle("/v1/browse/{id}/ls", httperror.LoggerHandler(h.browseListV1)).Methods(http.MethodGet)
	r.Handle("/v1/browse/{id}/get", httperror.LoggerHandler(h.browseGetV1)).Methods(http.MethodGet)
	r.Handle("/v1/browse/{id}/delete", httperror.LoggerHandler(h.browseDeleteV1)).Methods(http.MethodDelete)
	r.Handle("/v1/browse/{id}/rename", httperror.LoggerHandler(h.browseRenameV1)).Methods(http.MethodPut)
	r.Handle("/v1/browse/{id}/put", httperror.LoggerHandler(h.browsePutV1)).Methods(http.MethodPost)
	r.Handle("/browse/get", httperror.LoggerHandler(h.browseGet)).Methods(http.MethodGet)
	r.Handle("/browse/put", httperror.LoggerHandler(h.browsePut)).Methods(http.MethodPost)
	return r
}

func serveSymlinkRequest(req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	newSymlinkTestRouter().ServeHTTP(rr, req)
	return rr
}

func uploadRequest(t *testing.T, url, dir, filename, content string) *http.Request {
	t.Helper()

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	require.NoError(t, w.WriteField("Path", dir))
	fw, err := w.CreateFormFile("file", filename)
	require.NoError(t, err)
	_, err = fw.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func TestVolumeBrowser_GetDoesNotFollowEscapingSymlink(t *testing.T) {
	for _, url := range []string{
		"/v1/browse/vol/get?path=secret",
		"/v1/browse/vol/get?path=/link/secret.txt",
		"/browse/get?volumeID=vol&path=secret",
		"/browse/get?volumeID=vol&path=link/secret.txt",
	} {
		t.Run(url, func(t *testing.T) {
			newVolumeWithEscapingSymlinks(t)

			rr := serveSymlinkRequest(httptest.NewRequest(http.MethodGet, url, nil))

			require.NotEqual(t, http.StatusOK, rr.Code)
			require.NotContains(t, rr.Body.String(), outsideSecret)
		})
	}
}

func TestVolumeBrowser_ListDoesNotFollowEscapingSymlink(t *testing.T) {
	newVolumeWithEscapingSymlinks(t)

	rr := serveSymlinkRequest(httptest.NewRequest(http.MethodGet, "/v1/browse/vol/ls?path=link", nil))

	require.NotEqual(t, http.StatusOK, rr.Code)
	require.NotContains(t, rr.Body.String(), "secret.txt")
}

func TestVolumeBrowser_PutDoesNotWriteThroughEscapingSymlink(t *testing.T) {
	for _, tc := range []struct{ url, dir, filename string }{
		{"/v1/browse/vol/put", "link", "planted.txt"},
		{"/v1/browse/vol/put", "/", "secret"},
		{"/browse/put?volumeID=vol", "link", "planted.txt"},
		{"/browse/put?volumeID=vol", "/", "secret"},
	} {
		t.Run(tc.url+" "+tc.dir+" "+tc.filename, func(t *testing.T) {
			_, outsideDir := newVolumeWithEscapingSymlinks(t)

			rr := serveSymlinkRequest(uploadRequest(t, tc.url, tc.dir, tc.filename, "overwritten"))

			require.NotEqual(t, http.StatusNoContent, rr.Code)
			require.NoFileExists(t, cefilesystem.JoinPaths(outsideDir, "planted.txt"))
			got, err := os.ReadFile(cefilesystem.JoinPaths(outsideDir, "secret.txt"))
			require.NoError(t, err)
			require.Equal(t, outsideSecret, string(got))
		})
	}
}

func TestVolumeBrowser_RenameDoesNotMoveThroughEscapingSymlink(t *testing.T) {
	volumeDir, outsideDir := newVolumeWithEscapingSymlinks(t)

	payload, err := json.Marshal(browseRenamePayload{CurrentFilePath: "link/secret.txt", NewFilePath: "stolen.txt"})
	require.NoError(t, err)

	rr := serveSymlinkRequest(httptest.NewRequest(http.MethodPut, "/v1/browse/vol/rename", bytes.NewReader(payload)))

	require.NotEqual(t, http.StatusNoContent, rr.Code)
	require.FileExists(t, cefilesystem.JoinPaths(outsideDir, "secret.txt"))
	require.NoFileExists(t, cefilesystem.JoinPaths(volumeDir, "stolen.txt"))
}

func TestVolumeBrowser_DeleteDoesNotRemoveThroughEscapingSymlink(t *testing.T) {
	_, outsideDir := newVolumeWithEscapingSymlinks(t)

	rr := serveSymlinkRequest(httptest.NewRequest(http.MethodDelete, "/v1/browse/vol/delete?path=link/secret.txt", nil))

	require.NotEqual(t, http.StatusNoContent, rr.Code)
	require.FileExists(t, cefilesystem.JoinPaths(outsideDir, "secret.txt"))
}

func TestVolumeBrowser_FollowsSymlinkThatStaysInsideVolume(t *testing.T) {
	volumeDir, _ := newVolumeWithEscapingSymlinks(t)
	require.NoError(t, os.WriteFile(cefilesystem.JoinPaths(volumeDir, "real.txt"), []byte("inside"), 0o600))
	require.NoError(t, os.Symlink("real.txt", cefilesystem.JoinPaths(volumeDir, "alias")))

	rr := serveSymlinkRequest(httptest.NewRequest(http.MethodGet, "/v1/browse/vol/get?path=/alias", nil))

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "inside", rr.Body.String())
}

func stubVolumeDir(t *testing.T, volumeDir string) {
	t.Helper()
	orig := resolveVolumeDirFunc
	resolveVolumeDirFunc = func(string) (string, error) { return volumeDir, nil }
	t.Cleanup(func() { resolveVolumeDirFunc = orig })
}
