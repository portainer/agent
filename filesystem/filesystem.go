package filesystem

import (
	"errors"
	"io"
	"io/fs"
	"mime/multipart"
	"os"
	"path"
	"strings"
	"time"

	"github.com/portainer/agent/constants"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/logs"
)

// FileInfo represents information about a file on the filesystem
type FileInfo struct {
	Name    string `json:"Name"`
	Size    int64  `json:"Size"`
	Dir     bool   `json:"Dir"`
	ModTime int64  `json:"ModTime"`
}

// FileDetails is a wrapper around a *os.File and contains extra information on the file
type FileDetails struct {
	File     *os.File
	ModTime  time.Time
	BasePath string
}

// ReadFromFile returns the content of a file.
func ReadFromFile(filePath string) ([]byte, error) {
	return os.ReadFile(filePath)
}

// FileExists will verify that a file exists under the specified file path.
func FileExists(filePath string) (bool, error) {
	if _, err := os.Stat(filePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

// OpenFile will open a file and return a FileDetails pointer
// with information about this file.
// The returned FileDetails contains a pointer to the File that must be closed manually
func OpenFile(filePath string) (*FileDetails, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}

	return newFileDetails(file, filePath)
}

// OpenFileInRoot is OpenFile for a name relative to root.
func OpenFileInRoot(root *os.Root, name string) (*FileDetails, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}

	return newFileDetails(file, name)
}

func newFileDetails(file *os.File, name string) (*FileDetails, error) {
	fileInfo, err := file.Stat()
	if err != nil {
		return nil, err
	}

	return &FileDetails{
		File:     file,
		ModTime:  fileInfo.ModTime(),
		BasePath: path.Base(name),
	}, nil
}

// RemoveFile will remove a file
func RemoveFile(filePath string) error {
	return os.Remove(filePath)
}

// ListFilesInsideDirectory returns a slice of FileInfo for each file in the specified directory
func ListFilesInsideDirectory(directoryPath string) ([]FileInfo, error) {
	files, err := os.ReadDir(directoryPath)
	if err != nil {
		return nil, err
	}

	return toFileInfos(files)
}

// ListFilesInRootDirectory is ListFilesInsideDirectory for a name relative to root.
func ListFilesInRootDirectory(root *os.Root, name string) ([]FileInfo, error) {
	files, err := fs.ReadDir(root.FS(), name)
	if err != nil {
		return nil, err
	}

	return toFileInfos(files)
}

func toFileInfos(files []os.DirEntry) ([]FileInfo, error) {
	fileList := make([]FileInfo, 0, len(files))

	for _, f := range files {
		fi, err := f.Info()
		if err != nil {
			return nil, err
		}

		file := FileInfo{
			Name:    f.Name(),
			Size:    fi.Size(),
			Dir:     f.IsDir(),
			ModTime: fi.ModTime().Unix(),
		}

		fileList = append(fileList, file)
	}

	return fileList, nil
}

// RenameFile will rename a file
func RenameFile(oldPath, newPath string) error {
	return os.Rename(oldPath, newPath)
}

// WriteFile takes a path, filename, a file and the mode that should be associated
// to the file and writes it to disk
func WriteFile(folder, filename string, file []byte, mode uint32) error {
	if err := os.MkdirAll(folder, 0755); err != nil {
		return err
	}

	filePath := filesystem.JoinPaths(folder, filename)

	return os.WriteFile(filePath, file, os.FileMode(mode))
}

// WriteFileInRoot is WriteFile for a folder relative to root.
func WriteFileInRoot(root *os.Root, folder, filename string, file []byte, mode uint32) error {
	if err := root.MkdirAll(folder, 0755); err != nil {
		return err
	}

	return root.WriteFile(filesystem.JoinPaths(folder, filename), file, os.FileMode(mode))
}

// WriteBigFile takes a path, filename and a multipart file, and streams the file to disk
func WriteBigFile(folder, filename string, srcfile multipart.File, mode uint32) error {
	if err := os.MkdirAll(folder, 0755); err != nil {
		return err
	}

	dstfile, err := os.OpenFile(filesystem.JoinPaths(folder, filename), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.ModePerm)
	if err != nil {
		return err
	}

	return copyInChunks(dstfile, srcfile)
}

// WriteBigFileInRoot is WriteBigFile for a folder relative to root.
func WriteBigFileInRoot(root *os.Root, folder, filename string, srcfile multipart.File) error {
	if err := root.MkdirAll(folder, 0755); err != nil {
		return err
	}

	dstfile, err := root.OpenFile(filesystem.JoinPaths(folder, filename), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.ModePerm)
	if err != nil {
		return err
	}

	return copyInChunks(dstfile, srcfile)
}

func copyInChunks(dstfile *os.File, srcfile multipart.File) error {
	defer logs.CloseAndLogErr(dstfile)

	const chunkSize int64 = 32 << 20 // 32 MB
	buf := make([]byte, chunkSize)

	_, err := io.CopyBuffer(dstfile, srcfile, buf)

	return err
}

// ErrSystemVolumePathNotMounted is returned when the volume mountpoint cannot
// be accessed via /host, indicating the Docker data root has been changed and
// the agent needs to be reinstalled with the correct -v mapping.
var ErrSystemVolumePathNotMounted = errors.New("volume path not mounted")

var errInvalidPath = errors.New("invalid path. Ensure that the path does not contain '..' elements that leave the volume")

// VolumeRelativePath turns a browse path such as "/dir/file" into a name
// relative to the volume root, rejecting paths that leave it.
func VolumeRelativePath(browsePath string) (string, error) {
	name := path.Clean(strings.TrimLeft(browsePath, "/"))
	if !fs.ValidPath(name) {
		return "", errInvalidPath
	}

	return name, nil
}

// DefaultVolumeDir returns the host path of a volume's data directory under the default Docker data root.
func DefaultVolumeDir(volumeID string) string {
	return filesystem.JoinPaths(constants.SystemVolumePath, volumeID, "_data")
}

// VolumeDirFromMountpoint returns the host-accessible path of a volume's data
// directory from the Mountpoint reported by the Docker daemon.
//
// It tries two locations in order:
//  1. <mountpoint> directly — when the volumes directory is bind-mounted at the
//     same path (e.g. -v /var/lib/docker/volumes:/var/lib/docker/volumes)
//  2. /host/<mountpoint> — when the host root is bind-mounted at /host
//     (e.g. -v /:/host), needed for non-standard Docker data roots
//
// Returns ErrSystemVolumePathNotMounted if neither path exists.
func VolumeDirFromMountpoint(mountpoint string) (string, error) {
	return volumeDirFromMountpoint(mountpoint, "/host")
}

// volumeDirFromMountpoint is the testable core of VolumeDirFromMountpoint.
// hostPrefix is injected so tests can substitute a temp directory for "/host" without needing real host mounts.
func volumeDirFromMountpoint(mountpoint, hostPrefix string) (string, error) {
	exists, err := FileExists(mountpoint)
	if err != nil {
		return "", err
	}
	if exists {
		return mountpoint, nil
	}

	hostMountpoint := filesystem.JoinPaths(hostPrefix, mountpoint)

	exists, err = FileExists(hostMountpoint)
	if err != nil {
		return "", err
	}
	if exists {
		return hostMountpoint, nil
	}

	return "", ErrSystemVolumePathNotMounted
}
