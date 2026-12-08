//go:build !windows

package updates

// updaterStatusPath is where the updater writes its status in its container. Not under /portainer-updater, which is
// the updater binary in its image.
const updaterStatusPath = "/updater-status/status.json"
