package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	browserimage "github.com/kinginu/mado/deploy/browser"
)

// BuildImage builds the browser image as tag from dir, or from the build context
// embedded in the binary when dir is "" (DESIGN §36.19). The build's output goes to
// out. It returns the Chromium version the image installed.
func BuildImage(ctx context.Context, docker, tag, dir string, pull bool, out io.Writer) (string, error) {
	if tag == "" {
		tag = browserimage.DefaultImage
	}
	if dir == "" {
		tmp, err := os.MkdirTemp("", "mado-browser-build-")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(tmp)
		err = fs.WalkDir(browserimage.Context, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := browserimage.Context.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(tmp, p), b, 0o644)
		})
		if err != nil {
			return "", err
		}
		dir = tmp
	}
	args := []string{"build", "--tag", tag}
	if pull {
		args = append(args, "--pull")
	}
	cmd := exec.CommandContext(ctx, docker, append(args, dir)...)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker build: %w", err)
	}
	return ImageChromiumVersion(ctx, docker, tag)
}

// ImageChromiumVersion is the Debian version of the image's chromium package.
func ImageChromiumVersion(ctx context.Context, docker, image string) (string, error) {
	o, err := exec.CommandContext(ctx, docker, "run", "--rm", "--network", "none", "--entrypoint", "cat", image,
		"/etc/mado-browser/chromium-version").Output()
	if err != nil {
		return "", errors.New("reading the chromium version of " + image + " failed")
	}
	return strings.TrimSpace(string(o)), nil
}

// CheckImage says why image cannot run instances: missing, or built for another
// entrypoint contract, or without the socat bridges (nil = fine).
func CheckImage(ctx context.Context, docker, image string) error {
	labels, err := ImageLabels(ctx, docker, image)
	if err != nil {
		return err
	}
	if labels["org.mado.browser.api"] != browserimage.API {
		return fmt.Errorf("image %s was built for another mado (label org.mado.browser.api %q, want %q): run mado browser build-image",
			image, labels["org.mado.browser.api"], browserimage.API)
	}
	if labels["org.mado.browser.socat"] != "1" {
		return fmt.Errorf("image %s has no socat bridges: run mado browser build-image", image)
	}
	return nil
}
