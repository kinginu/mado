// Package agentbrowser pins, installs and runs the agent-browser CLI
// (github.com/vercel-labs/agent-browser) for one browser session: a private state
// directory per user, argv only, every page-controlled value after "--" or refused,
// a deadline on every command with the daemon killed on a hang, and capped output.
// The shipped Snapshotter and Actor do not use it (DESIGN §36.21 says why); it stays
// for evaluation and for features the AX-tree provider lacks.
package agentbrowser

import (
	"fmt"
	"runtime"
)

// Version is the pinned release.
const Version = "0.45.0"

// ReleaseURL is where Install downloads an asset from.
const ReleaseURL = "https://github.com/vercel-labs/agent-browser/releases/download/v" + Version + "/"

// Checksums are the SHA-256 sums of the pinned release's assets, as GitHub's
// release API reports them (asset digest) and as checked on download.
var Checksums = map[string]string{
	"agent-browser-darwin-arm64":     "bdd665cddefcc61488e0ffe383d7aee33d47b7a6b5b36dc75ae10d1e827826f7",
	"agent-browser-darwin-x64":       "4696167af4c90394c1cd1da78d461f39bd074d3e0d686ac57cf67b29e28b2171",
	"agent-browser-linux-arm64":      "dcdab91ae7ce8ee3bd6a189e3e5ce41b8f713e4b07c25cb18506b984960cd224",
	"agent-browser-linux-musl-arm64": "d219949cf44801cc9146fd346849970d858458eec8f49bcfe53c475f7c392fb3",
	"agent-browser-linux-musl-x64":   "2f546d64dcf5faca94b8b98effa78233ffe25de1d7b78c8392ac444e6e9858b3",
	"agent-browser-linux-x64":        "5eff2baaabb337ec728e4571ccfb228ad1fb6babce529fcaf7a6062fcdec6087",
	"agent-browser-win32-x64.exe":    "191a4a04bed6fbecc0260eb0fe73f1ab3779a9595bb74e414606b4f57a0ff120",
}

// AssetFor names the release asset for a platform (musl: a musl libc Linux).
func AssetFor(goos, goarch string, musl bool) (string, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[goarch]
	if arch == "" {
		return "", fmt.Errorf("agentbrowser: no release for %s/%s", goos, goarch)
	}
	var name string
	switch goos {
	case "linux":
		name = "agent-browser-linux-" + arch
		if musl {
			name = "agent-browser-linux-musl-" + arch
		}
	case "darwin":
		name = "agent-browser-darwin-" + arch
	case "windows":
		if arch != "x64" {
			return "", fmt.Errorf("agentbrowser: no release for %s/%s", goos, goarch)
		}
		name = "agent-browser-win32-x64.exe"
	default:
		return "", fmt.Errorf("agentbrowser: no release for %s/%s", goos, goarch)
	}
	if _, ok := Checksums[name]; !ok {
		return "", fmt.Errorf("agentbrowser: no checksum for %s", name)
	}
	return name, nil
}

// HostAsset is the asset for the running platform (glibc on Linux).
func HostAsset() (string, error) { return AssetFor(runtime.GOOS, runtime.GOARCH, false) }
