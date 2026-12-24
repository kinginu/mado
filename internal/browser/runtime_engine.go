package browser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// containerSpec is one instance's container; dockerRunArgs turns it into argv.
type containerSpec struct {
	Name     string
	Image    string
	User     string // uid:gid
	Memory   string
	CPUs     string
	ShmSize  string
	TmpSize  string
	Pids     int
	Seccomp  string // a profile file, "" = Docker's default
	Labels   map[string]string
	Env      []string
	Mounts   []mount
	Args     []string // appended to the entrypoint (Chromium flags)
	ReadOnly bool
}

type mount struct {
	Src, Dst string
	RO       bool
}

// engine runs containers; the Docker CLI in production, a fake in unit tests.
type engine interface {
	// Run starts the container detached.
	Run(ctx context.Context, s containerSpec) error
	// Wait blocks until the container exits and returns its exit code.
	Wait(ctx context.Context, name string) (int, error)
	// Stop sends SIGTERM and SIGKILL after timeout.
	Stop(ctx context.Context, name string, timeout time.Duration) error
	// Remove force-removes the container; a missing one is not an error.
	Remove(ctx context.Context, name string) error
	// Logs returns the last lines of the container's output.
	Logs(ctx context.Context, name string, lines int) string
	// List names the containers (running or not) with all of these labels.
	List(ctx context.Context, labels map[string]string) ([]string, error)
	// Rootless reports whether the daemon runs rootless (uid 0 maps to the user).
	Rootless(ctx context.Context) bool
}

// dockerRunArgs is the docker run argv of DESIGN §36.19 (without the binary).
func dockerRunArgs(s containerSpec) []string {
	a := []string{"run", "--detach", "--name", s.Name,
		"--network", "none",
		"--user", s.User,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", strconv.Itoa(s.Pids),
		"--memory", s.Memory, "--memory-swap", s.Memory,
		"--cpus", s.CPUs,
		"--shm-size", s.ShmSize,
		"--tmpfs", "/tmp:rw,nosuid,nodev,size=" + s.TmpSize + ",mode=1777",
		"--ipc", "private",
		"--hostname", "browser",
		"--stop-timeout", "10",
		// The container writes its own log: bounded, or a looping page fills the disk.
		"--log-driver", "local", "--log-opt", "max-size=1m", "--log-opt", "max-file=2",
	}
	if s.ReadOnly {
		a = append(a, "--read-only")
	}
	if s.Seccomp != "" {
		a = append(a, "--security-opt", "seccomp="+s.Seccomp)
	}
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a = append(a, "--label", k+"="+s.Labels[k])
	}
	for _, e := range s.Env {
		a = append(a, "--env", e)
	}
	for _, m := range s.Mounts {
		v := "type=bind,src=" + m.Src + ",dst=" + m.Dst
		if m.RO {
			v += ",readonly"
		}
		a = append(a, "--mount", v)
	}
	a = append(a, s.Image)
	return append(a, s.Args...)
}

// dockerCLI is the engine over the docker CLI (argv, no shell).
type dockerCLI struct{ bin string }

func (d dockerCLI) out(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, d.bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return "", fmt.Errorf("docker %s: %v: %s", args[0], err, msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (d dockerCLI) Run(ctx context.Context, s containerSpec) error {
	_, err := d.out(ctx, dockerRunArgs(s)...)
	return err
}

func (d dockerCLI) Wait(ctx context.Context, name string) (int, error) {
	o, err := d.out(ctx, "wait", name)
	if err != nil {
		return -1, err
	}
	return strconv.Atoi(o)
}

func (d dockerCLI) Stop(ctx context.Context, name string, timeout time.Duration) error {
	_, err := d.out(ctx, "stop", "--time", strconv.Itoa(int(timeout.Seconds())), name)
	return err
}

func (d dockerCLI) Remove(ctx context.Context, name string) error {
	_, err := d.out(ctx, "rm", "--force", name)
	if err != nil && strings.Contains(err.Error(), "No such container") {
		return nil
	}
	return err
}

func (d dockerCLI) Logs(ctx context.Context, name string, lines int) string {
	cmd := exec.CommandContext(ctx, d.bin, "logs", "--tail", strconv.Itoa(lines), name)
	var out capped // the container writes these lines: at most 64 KiB of them
	cmd.Stdout, cmd.Stderr = &out, &out
	_ = cmd.Run()
	return out.b.String()
}

// capped keeps the last 64 KiB written to it.
type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	const max = 64 << 10
	if len(p) >= max {
		c.b.Reset()
		c.b.Write(p[len(p)-max:])
		return len(p), nil
	}
	if over := c.b.Len() + len(p) - max; over > 0 {
		c.b.Next(over)
	}
	c.b.Write(p)
	return len(p), nil
}

func (d dockerCLI) List(ctx context.Context, labels map[string]string) ([]string, error) {
	args := []string{"ps", "--all", "--format", "{{.Names}}"}
	for k, v := range labels {
		args = append(args, "--filter", "label="+k+"="+v)
	}
	o, err := d.out(ctx, args...)
	if err != nil {
		return nil, err
	}
	if o == "" {
		return nil, nil
	}
	return strings.Fields(o), nil
}

func (d dockerCLI) Rootless(ctx context.Context) bool {
	o, err := d.out(ctx, "info", "--format", "{{json .SecurityOptions}}")
	return err == nil && strings.Contains(o, "rootless")
}

// ImageLabels returns an image's labels (nil and an error when it is missing).
func ImageLabels(ctx context.Context, docker, image string) (map[string]string, error) {
	o, err := dockerCLI{bin: docker}.out(ctx, "image", "inspect", "--format", "{{range $k, $v := .Config.Labels}}{{$k}}={{$v}}\n{{end}}", image)
	if err != nil {
		return nil, errors.New("image " + image + " not found (mado browser build-image)")
	}
	m := map[string]string{}
	for _, l := range strings.Split(o, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			m[k] = v
		}
	}
	return m, nil
}

// DockerVersion is the daemon's version, or an error saying Docker does not answer.
func DockerVersion(ctx context.Context, docker string) (string, error) {
	o, err := dockerCLI{bin: docker}.out(ctx, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return "", errors.New("docker does not answer (is the daemon running and may this user use it?): " + err.Error())
	}
	return o, nil
}
