package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	browserimage "github.com/kinginu/mado/deploy/browser"
	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/worker"
)

const browserUsage = `usage:
  mado browser build-image [--config worker.toml] [--tag mado-browser:1] [--dir deploy/browser] [--pull]
  mado browser check [--config worker.toml] [--skip-public]
  mado browser status [--config worker.toml]
  mado browser stop [--config worker.toml] [--user u] [--clear]`

// runBrowser is `mado browser …` (DESIGN §36.19), run on the browser machine.
func runBrowser(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(browserUsage)
	}
	fs := flag.NewFlagSet("browser "+args[0], flag.ExitOnError)
	cfgPath := fs.String("config", "~/.config/mado/worker.toml", "worker config")
	tag := fs.String("tag", "", "build-image: the image tag (default [browser] image)")
	dir := fs.String("dir", "", "build-image: a build context on disk instead of the embedded one")
	pull := fs.Bool("pull", false, "build-image: pull a newer base image")
	user := fs.String("user", "", "stop: only this [browser] users entry")
	clear := fs.Bool("clear", false, "stop: also delete the profile")
	skipPublic := fs.Bool("skip-public", false, "check: do not load https://example.com/")
	prefix := fs.String("container-prefix", "mado-browser-check-", "check: the throw-away container name prefix")
	fs.Parse(args[1:])
	cfg, err := worker.LoadConfig(worker.ExpandHome(*cfgPath))
	if err != nil {
		return err
	}
	b := cfg.Browser
	switch args[0] {
	case "build-image":
		if *tag == "" {
			*tag = b.Image
		}
		v, err := browser.BuildImage(ctx, b.Docker, *tag, *dir, *pull, out)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "built %s with chromium %s\n", *tag, v)
		return nil
	case "check":
		return browserCheck(ctx, b, *skipPublic, *prefix, out)
	case "status":
		return browserStatus(ctx, b, out)
	case "stop":
		return browserStop(ctx, b, *user, *clear, out)
	}
	return errors.New(browserUsage)
}

// warn prints a condition the check does not fail on but the owner should change.
func warn(out io.Writer, what, detail string) {
	fmt.Fprintf(out, "WARN %s: %s\n", what, detail)
}

// hardeningChecks reports the conditions the browser's hardening assumes (DESIGN
// §36.2, §36.19) and what to change when one does not hold; false when one failed.
func hardeningChecks(ctx context.Context, b worker.BrowserConfig, container string, out io.Writer) bool {
	ok := true
	if b.AllowCodingSessions {
		warn(out, "dedicated role", "allow_coding_sessions = true: coding sessions on this machine run as the worker's uid "+
			"and can drive the browsers; remove it and run coding sessions elsewhere")
	} else {
		step(out, true, "dedicated role", "no coding sessions and no file access on this machine")
	}
	warn(out, "container uid", fmt.Sprintf("the container runs as uid %d, the worker's: any process of this uid (and anyone "+
		"who may use Docker) can reach the browsers; run only the browser worker on this machine, ideally a dedicated VM", os.Getuid()))
	if root, err := os.OpenRoot(os.TempDir()); err == nil {
		root.Close()
		step(out, true, "confined file access", "downloads and profile reached through os.Root; DevTools socket dialed by descriptor")
	} else {
		ok = false
		step(out, false, "confined file access", err.Error())
	}
	step(out, true, "DevTools transport", "a Unix socket with a new random name at every start; inside the container Chromium "+
		"listens on 127.0.0.1:9222, which its GPU and network processes can reach but sandboxed renderers cannot")
	step(out, b.ProfileMaxMB > 0 && b.DownloadsTotalMB > 0, "disk caps", fmt.Sprintf("profile %d MB, downloads %d MB in all, %d MB each",
		b.ProfileMaxMB, b.DownloadsTotalMB, b.DownloadMaxMB))
	if b.Sandbox == "userns" {
		bad := []string{}
		for cmd, allowed := range map[string]bool{"unshare -Urn true": true, "unshare -Urm true": false, "unshare -Ur --ipc true": false} {
			err := exec.CommandContext(ctx, b.Docker, "exec", container, "sh", "-c", cmd).Run()
			if (err == nil) != allowed {
				bad = append(bad, cmd)
			}
		}
		if len(bad) == 0 {
			step(out, true, "seccomp", "user, PID and network namespaces only")
		} else {
			ok = false
			step(out, false, "seccomp", "unexpected: "+strings.Join(bad, ", ")+" (is the profile of this mado in use?)")
		}
	}
	return ok
}

func step(out io.Writer, ok bool, what, detail string) {
	mark := "ok  "
	if !ok {
		mark = "FAIL"
	}
	fmt.Fprintf(out, "%s %s", mark, what)
	if detail != "" {
		fmt.Fprintf(out, ": %s", detail)
	}
	fmt.Fprintln(out)
}

// browserCheck runs a throw-away instance in a temporary state directory, so the
// worker's own instances are never touched.
func browserCheck(ctx context.Context, b worker.BrowserConfig, skipPublic bool, prefix string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if !b.Enabled {
		fmt.Fprintln(out, "note: [browser] enabled is false; the worker will not offer the browser")
	}
	if c := b; true {
		c.Enabled = true
		if err := c.Validate(); err != nil {
			step(out, false, "[browser] section", err.Error())
			return errors.New("the worker would turn the browser off; fix worker.toml first")
		}
	}
	v, err := browser.DockerVersion(ctx, b.Docker)
	step(out, err == nil, "docker", v)
	if err != nil {
		return errors.New("install Docker and add this user to the docker group (or use rootless Docker)")
	}
	if err := browser.CheckImage(ctx, b.Docker, b.Image); err != nil {
		step(out, false, "image "+b.Image, err.Error())
		return errors.New("build the image with: mado browser build-image")
	}
	cv, _ := browser.ImageChromiumVersion(ctx, b.Docker, b.Image)
	step(out, true, "image "+b.Image, "chromium "+cv)
	if b.AgentBrowser != "" {
		_, err := os.Stat(b.AgentBrowser)
		step(out, err == nil, "agent-browser", b.AgentBrowser)
	}

	tmp, err := os.MkdirTemp("", "mado-bc-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	trap, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer trap.Close()
	reached := make(chan struct{}, 1)
	go func() {
		for {
			c, err := trap.Accept()
			if err != nil {
				return
			}
			c.Close()
			select {
			case reached <- struct{}{}:
			default:
			}
		}
	}()
	trapPort := trap.Addr().(*net.TCPAddr).Port

	rc := b.RuntimeConfig()
	rc.StateDir, rc.ContainerPrefix, rc.IdleTimeout = filepath.Join(tmp, "s"), prefix, time.Hour
	rt, err := browser.NewDockerRuntime(rc)
	if err != nil {
		return err
	}
	defer rt.Close()
	key := worker.UserKeyOf("mado-browser-check")
	rules := egress.Rules{Config: rc.Proxy}
	rules.Config.Ports = append(append([]int(nil), rules.Config.WithDefaults().Ports...), trapPort)
	rules.Config.TestAllow = nil
	t0 := time.Now()
	ep, err := rt.Start(ctx, key, rules)
	step(out, err == nil, "start", fmt.Sprintf("%v", time.Since(t0).Round(10*time.Millisecond)))
	if err != nil {
		if strings.Contains(err.Error(), "sandbox") {
			fmt.Fprintln(out, "  Chromium's sandbox needs unprivileged user namespaces (kernel.unprivileged_userns_clone=1;")
			fmt.Fprintln(out, "  on Ubuntu the docker-default AppArmor profile allows them). Last resort: [browser] sandbox = \"off\".")
		}
		return err
	}
	failed := false
	fail := func(what, detail string) { failed = true; step(out, false, what, detail) }

	d, err := browser.DialRawDevTools(ctx, ep.Dial, ep.WSPath)
	if err != nil {
		fail("devtools socket", err.Error())
		return errors.New("the DevTools bridge does not answer")
	}
	defer d.Close()
	var ver struct{ Product, UserAgent string }
	if err := d.Call(ctx, "", "Browser.getVersion", nil, &ver); err != nil {
		fail("Browser.getVersion", err.Error())
	} else {
		step(out, true, "Browser.getVersion", ver.Product)
	}
	pg, err := attachPage(ctx, d)
	if err != nil {
		fail("page", err.Error())
		return errors.New("no page to check with")
	}
	if txt, _ := pg.load(ctx, "chrome://sandbox"); strings.Contains(txt, "adequately sandboxed") {
		step(out, true, "sandbox", "Chromium reports itself adequately sandboxed")
	} else if b.Sandbox == "off" {
		warn(out, "sandbox", `OFF by [browser] sandbox = "off": a renderer exploit controls the whole browser, its profile, `+
			"its downloads and its DevTools endpoint; set sandbox = \"userns\" on a host with unprivileged user namespaces")
	} else {
		fail("sandbox", "chrome://sandbox does not report a working sandbox")
	}
	txt, _ := pg.load(ctx, "chrome://policy")
	var pol map[string]any
	raw, _ := browserimage.Context.ReadFile("policies.json")
	_ = json.Unmarshal(raw, &pol)
	var bad []string
	for name := range pol {
		i := strings.Index(txt, " "+name+" ")
		if i < 0 || !strings.Contains(txt[i:min(len(txt), i+400)], "Mandatory OK") && !strings.Contains(txt[i:min(len(txt), i+400)], "Mandatory Deprecated") {
			bad = append(bad, name)
		}
	}
	if len(bad) == 0 {
		step(out, true, "managed policies", fmt.Sprintf("%d active", len(pol)))
	} else {
		fail("managed policies", "not active: "+strings.Join(bad, ", "))
	}
	body, _ := pg.load(ctx, fmt.Sprintf("http://127.0.0.1:%d/", trapPort))
	select {
	case <-reached:
		fail("proxy refuses a private address", "the browser reached 127.0.0.1 on this machine")
	default:
		if strings.Contains(body, "refused") {
			step(out, true, "proxy refuses a private address", "127.0.0.1")
		} else {
			fail("proxy refuses a private address", "no refusal page")
		}
	}
	if !skipPublic {
		if _, err := pg.load(ctx, "https://example.com/"); err == nil && pg.eval(ctx, "document.title") == "Example Domain" {
			step(out, true, "proxy allows a public site", "https://example.com/")
		} else {
			fail("proxy allows a public site", "https://example.com/ did not load (is this machine online, is DNS working?)")
		}
	}
	if !hardeningChecks(ctx, b, rc.ContainerPrefix+string(key), out) {
		failed = true
	}
	if err := rt.Stop(ctx, key, true); err != nil {
		fail("stop", err.Error())
	} else {
		step(out, true, "stop and clean up", "")
	}
	if failed {
		return errors.New("the browser check failed")
	}
	fmt.Fprintln(out, "the browser is ready")
	return nil
}

// checkPage is one page target for the check (the worker's real client is cdp.Conn).
type checkPage struct {
	d   *browser.RawDevTools
	sid string
}

func attachPage(ctx context.Context, d *browser.RawDevTools) (*checkPage, error) {
	var r struct{ TargetID string }
	if err := d.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &r); err != nil {
		return nil, err
	}
	var a struct{ SessionID string }
	if err := d.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": r.TargetID, "flatten": true}, &a); err != nil {
		return nil, err
	}
	return &checkPage{d: d, sid: a.SessionID}, nil
}

// load navigates and returns the page's text (open shadow roots included).
func (p *checkPage) load(ctx context.Context, url string) (string, error) {
	var r struct{ ErrorText string }
	if err := p.d.Call(ctx, p.sid, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		return "", err
	}
	if r.ErrorText != "" {
		return "", errors.New(r.ErrorText)
	}
	for i := 0; i < 100 && p.eval(ctx, "document.readyState") != "complete"; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	return p.eval(ctx, `(() => { const out = []; const walk = (n) => { if (n.shadowRoot) walk(n.shadowRoot);
	  for (const c of n.childNodes) { if (c.nodeType === 3) out.push(c.textContent); else walk(c); } };
	  walk(document.documentElement); return out.join(" ").replace(/\s+/g, " "); })()`), nil
}

func (p *checkPage) eval(ctx context.Context, expr string) string {
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	if p.d.Call(ctx, p.sid, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &r) != nil {
		return ""
	}
	s, _ := r.Result.Value.(string)
	return s
}

// browserStatus lists the containers of this worker's state directory.
func browserStatus(ctx context.Context, b worker.BrowserConfig, out io.Writer) error {
	ukeys, err := worker.BrowserKeys(b.StateDir, b.Users, false)
	if err != nil {
		return err
	}
	o, err := exec.CommandContext(ctx, b.Docker, "ps", "--all", "--filter", "label="+browser.LabelState+"="+browser.StateLabel(b.StateDir),
		"--format", `{{.Label "`+browser.LabelInstance+`"}}	{{.Names}}	{{.Status}}`).Output()
	if err != nil {
		return fmt.Errorf("docker does not answer: %v", err)
	}
	running := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(o)), "\n") {
		if f := strings.SplitN(l, "\t", 3); len(f) == 3 {
			mem, _ := exec.CommandContext(ctx, b.Docker, "stats", "--no-stream", "--format", "{{.MemUsage}}", f[1]).Output()
			running[f[0]] = f[1] + "  " + f[2] + "  " + strings.TrimSpace(string(mem))
		}
	}
	fmt.Fprintf(out, "image %s, state %s\n", b.Image, b.StateDir)
	for _, u := range b.Users {
		k := string(ukeys[u])
		st := running[k]
		if st == "" {
			st = "stopped"
		}
		fmt.Fprintf(out, "%-32s %s  %s\n", u, k, st)
		delete(running, k)
	}
	for k, st := range running {
		fmt.Fprintf(out, "%-32s %s  %s\n", "(not in [browser] users)", k, st)
	}
	return nil
}

// browserStop stops instances from outside the worker: a marker tells a running
// worker that the exit is a stop, then the browser closes, then docker removes it.
func browserStop(ctx context.Context, b worker.BrowserConfig, user string, clear bool, out io.Writer) error {
	ukeys, err := worker.BrowserKeys(b.StateDir, b.Users, false)
	if err != nil {
		return err
	}
	var keys []string
	for _, u := range b.Users {
		if user == "" || u == user {
			keys = append(keys, string(ukeys[u]))
		}
	}
	if len(keys) == 0 {
		return fmt.Errorf("%q is not in [browser] users", user)
	}
	for _, k := range keys {
		control := filepath.Join(b.StateDir, "control", k) // the worker's own directory, not the container's
		prefix := b.ContainerPrefix
		if prefix == "" {
			prefix = "mado-browser-"
		}
		name := prefix + k
		if exec.CommandContext(ctx, b.Docker, "inspect", name).Run() == nil {
			_ = os.MkdirAll(control, 0o700)
			_ = os.WriteFile(filepath.Join(control, browser.StopMarker), nil, 0o600)
			_ = exec.CommandContext(ctx, b.Docker, "stop", "--time", "10", name).Run()
			_ = exec.CommandContext(ctx, b.Docker, "rm", "--force", name).Run()
			fmt.Fprintf(out, "stopped %s\n", name)
		}
		if clear {
			for _, d := range []string{"profiles", "downloads", "quarantine"} {
				p := filepath.Join(b.StateDir, d, k)
				if err := os.RemoveAll(p); err != nil {
					return err
				}
				_ = os.MkdirAll(p, 0o700)
			}
			fmt.Fprintf(out, "cleared the profile of %s\n", k)
		}
	}
	return nil
}
