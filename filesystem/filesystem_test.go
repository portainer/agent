package filesystem

import (
	"bytes"
	"mime/multipart"
	"os"
	"testing"

	"github.com/portainer/agent/constants"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/stretchr/testify/require"
)

func TestDefaultVolumeDir(t *testing.T) {
	t.Parallel()

	require.Equal(t, "/var/lib/docker/volumes/my_volume/_data", DefaultVolumeDir("my_volume"))
}

func TestVolumeRelativePath(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		browsePath string
		expected   string
		expectErr  bool
	}{
		{browsePath: "/", expected: "."},
		{browsePath: "", expected: "."},
		{browsePath: "/a/b", expected: "a/b"},
		{browsePath: "a", expected: "a"},
		{browsePath: "/a/../b", expected: "b"},
		{browsePath: "../x", expectErr: true},
		{browsePath: "/a/../../x", expectErr: true},
	}

	for _, tc := range testCases {
		t.Run(tc.browsePath, func(t *testing.T) {
			t.Parallel()

			got, err := VolumeRelativePath(tc.browsePath)

			if tc.expectErr {
				require.ErrorIs(t, err, errInvalidPath)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tc.expected, got)
		})
	}
}

func TestVolumeDirFromMountpoint(t *testing.T) {
	t.Parallel()

	t.Run("direct mountpoint exists (-v /var/lib/docker/volumes:/var/lib/docker/volumes)", func(t *testing.T) {
		t.Parallel()

		// Simulate the volumes-only mount: the mountpoint path exists directly
		// inside the container at the same path as on the host.
		root := t.TempDir()
		mountpoint := filesystem.JoinPaths(root, constants.SystemVolumePath, "test_volume", "_data")
		require.NoError(t, os.MkdirAll(mountpoint, 0o755))

		got, err := VolumeDirFromMountpoint(mountpoint)
		require.NoError(t, err)
		require.Equal(t, mountpoint, got)
	})

	t.Run("neither direct nor /host mountpoint exists — returns ErrSystemVolumePathNotMounted", func(t *testing.T) {
		t.Parallel()

		_, err := VolumeDirFromMountpoint("/nonexistent/mountpoint/that/cannot/exist")
		require.ErrorIs(t, err, ErrSystemVolumePathNotMounted)
	})

	t.Run("FileExists error on direct mountpoint — error propagated", func(t *testing.T) {
		t.Parallel()

		// Use a file as a path component so os.Stat returns a real error (not IsNotExist).
		dir := t.TempDir()
		file := filesystem.JoinPaths(dir, "notadir")
		require.NoError(t, os.WriteFile(file, []byte{}, 0o600))

		_, err := volumeDirFromMountpoint(filesystem.JoinPaths(file, "child"), dir)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrSystemVolumePathNotMounted)
	})

	t.Run("FileExists error on host mountpoint — error propagated", func(t *testing.T) {
		t.Parallel()

		// Direct mountpoint does not exist (nonexistent dir), but the host-prefixed
		// path hits a file used as a directory component, triggering a real error.
		dir := t.TempDir()
		file := filesystem.JoinPaths(dir, "notadir")
		require.NoError(t, os.WriteFile(file, []byte{}, 0o600))

		// hostPrefix = file (a regular file), so filesystem.JoinPaths(file, mountpoint) will
		// cause os.Stat to fail with a non-IsNotExist error.
		_, err := volumeDirFromMountpoint("/nonexistent/mountpoint", file)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrSystemVolumePathNotMounted)
	})

	t.Run("/host mountpoint exists — correct path returned", func(t *testing.T) {
		t.Parallel()

		// Direct mountpoint does not exist; host-prefixed mountpoint does.
		// Use a mountpoint path rooted inside a temp dir so the direct stat
		// returns "not found" (not a permission error), then place the actual
		// directory under hostPrefix so the /host lookup succeeds.
		base := t.TempDir()
		mountpoint := filesystem.JoinPaths(base, "volumes", "test_volume", "_data")
		hostPrefix := t.TempDir()
		hostMountpoint := filesystem.JoinPaths(hostPrefix, mountpoint)
		require.NoError(t, os.MkdirAll(hostMountpoint, 0o755))

		got, err := volumeDirFromMountpoint(mountpoint, hostPrefix)
		require.NoError(t, err)
		require.Equal(t, hostMountpoint, got)
	})
}

func TestFileExists(t *testing.T) {
	t.Parallel()

	t.Run("existing file returns true", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		f := filesystem.JoinPaths(dir, "test.txt")
		require.NoError(t, os.WriteFile(f, []byte("data"), 0o600))

		exists, err := FileExists(f)
		require.NoError(t, err)
		require.True(t, exists)
	})

	t.Run("existing directory returns true", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		exists, err := FileExists(dir)
		require.NoError(t, err)
		require.True(t, exists)
	})

	t.Run("non-existing path returns false", func(t *testing.T) {
		t.Parallel()

		exists, err := FileExists("/this/path/does/not/exist/anywhere")
		require.NoError(t, err)
		require.False(t, exists)
	})
}

type memFile struct{ *bytes.Reader }

func (memFile) Close() error { return nil }

func TestWriteBigFile_ShorterContentReplacesExistingFile(t *testing.T) {
	t.Parallel()

	writers := map[string]func(t *testing.T, dir string, file multipart.File) error{
		"WriteBigFile": func(t *testing.T, dir string, file multipart.File) error {
			return WriteBigFile(dir, "f.txt", file, 0o755)
		},
		"WriteBigFileInRoot": func(t *testing.T, dir string, file multipart.File) error {
			root, err := os.OpenRoot(dir)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, root.Close()) })

			return WriteBigFileInRoot(root, ".", "f.txt", file)
		},
	}

	for name, write := range writers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			for _, content := range []string{"BBBB", "A", ""} {
				require.NoError(t, write(t, dir, memFile{bytes.NewReader([]byte(content))}))

				got, err := os.ReadFile(filesystem.JoinPaths(dir, "f.txt"))
				require.NoError(t, err)
				require.Equal(t, content, string(got))
			}
		})
	}
}
