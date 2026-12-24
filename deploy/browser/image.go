// Package browserimage embeds the browser image's build context (DESIGN §36.19), so
// `mado browser build-image` needs no checkout and the runtime its seccomp profile.
package browserimage

import "embed"

// Context is the docker build context: Dockerfile, entrypoint.sh, policies.json.
//
//go:embed Dockerfile entrypoint.sh policies.json
var Context embed.FS

// Seccomp is Docker's default seccomp profile plus chroot, clone and unshare without
// CAP_SYS_ADMIN, which Chromium's namespace sandbox needs (DESIGN §36.19).
//
//go:embed seccomp.json
var Seccomp []byte

// API is the entrypoint contract version; the image carries it as the label
// org.mado.browser.api and the worker refuses an image with another one.
const API = "2"

// DefaultImage is the local tag the worker runs unless [browser] image says otherwise.
const DefaultImage = "mado-browser:1"
