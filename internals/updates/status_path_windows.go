//go:build windows

package updates

// updaterStatusPath is where the updater writes its status in its container
const updaterStatusPath = `C:\updater-status\status.json`
